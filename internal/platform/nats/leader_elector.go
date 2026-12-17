package nats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	DefaultLeaderBucket        = "fleet_leaders"
	DefaultLeaderKey           = "sweeper"
	defaultLeaderTTL           = 20 * time.Second
	defaultLeaderRenewInterval = 8 * time.Second
	defaultLeaderOpTimeout     = 3 * time.Second
)

type leaderKV interface {
	Create(ctx context.Context, key string, value []byte) (uint64, error)
	Update(ctx context.Context, key string, value []byte, rev uint64) (uint64, error)
	Delete(ctx context.Context, key string, lastRev uint64) error
}

type jsKVAdapter struct {
	kv jetstream.KeyValue
}

func (a jsKVAdapter) Create(ctx context.Context, key string, value []byte) (uint64, error) {
	return a.kv.Create(ctx, key, value)
}

func (a jsKVAdapter) Update(ctx context.Context, key string, value []byte, rev uint64) (uint64, error) {
	return a.kv.Update(ctx, key, value, rev)
}

func (a jsKVAdapter) Delete(ctx context.Context, key string, lastRev uint64) error {
	return a.kv.Delete(ctx, key, jetstream.LastRevision(lastRev))
}

// LeaderElectorOptions configures JetStream KV lease-based leader election.
type LeaderElectorOptions struct {
	Bucket        string
	Key           string
	ReplicaID     string
	TTL           time.Duration
	RenewInterval time.Duration
	Replicas      int
}

// LeaderElector coordinates single-active leadership across fleet-manager replicas
// using a NATS JetStream KeyValue bucket with TTL-backed leases.
type LeaderElector struct {
	kv        leaderKV
	key       string
	replicaID string
	renewInt  time.Duration
	logger    *slog.Logger

	isLeader atomic.Bool
	rev      atomic.Uint64

	startOnce sync.Once
	stopOnce  sync.Once
	cancel    context.CancelFunc
	done      chan struct{}
}

// NewLeaderElector initializes the JetStream KV bucket and returns a LeaderElector.
func NewLeaderElector(ctx context.Context, js jetstream.JetStream, opts LeaderElectorOptions, logger *slog.Logger) (*LeaderElector, error) {
	if ctx == nil {
		return nil, errors.New("leader elector context is required")
	}
	if js == nil {
		return nil, errors.New("JetStream client is required")
	}
	opts = normalizeLeaderOptions(opts)
	kv, err := js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket:   opts.Bucket,
		TTL:      opts.TTL,
		Storage:  jetstream.FileStorage,
		Replicas: opts.Replicas,
	})
	if err != nil {
		return nil, fmt.Errorf("ensure leader KV bucket %s: %w", opts.Bucket, err)
	}
	return newLeaderElectorWithKV(jsKVAdapter{kv: kv}, opts, logger), nil
}

func newLeaderElectorWithKV(kv leaderKV, opts LeaderElectorOptions, logger *slog.Logger) *LeaderElector {
	opts = normalizeLeaderOptions(opts)
	return &LeaderElector{
		kv:        kv,
		key:       opts.Key,
		replicaID: opts.ReplicaID,
		renewInt:  opts.RenewInterval,
		logger:    logger,
	}
}

func normalizeLeaderOptions(opts LeaderElectorOptions) LeaderElectorOptions {
	if opts.Bucket == "" {
		opts.Bucket = DefaultLeaderBucket
	}
	if opts.Key == "" {
		opts.Key = DefaultLeaderKey
	}
	if opts.ReplicaID == "" {
		host, err := os.Hostname()
		if err != nil || host == "" {
			host = "replica"
		}
		opts.ReplicaID = host + "-" + uuid.NewString()
	}
	if opts.TTL <= 0 {
		opts.TTL = defaultLeaderTTL
	}
	if opts.RenewInterval <= 0 || opts.RenewInterval >= opts.TTL {
		opts.RenewInterval = min(defaultLeaderRenewInterval, max(opts.TTL/3, 50*time.Millisecond))
	}
	if opts.Replicas <= 0 {
		opts.Replicas = 1
	}
	return opts
}

// Start attempts immediate lease acquisition and keeps renewing in a background goroutine.
func (l *LeaderElector) Start(ctx context.Context) {
	if l == nil {
		return
	}
	l.startOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		runCtx, cancel := context.WithCancel(ctx)
		l.cancel = cancel
		l.done = make(chan struct{})
		l.tick(runCtx)
		go l.loop(runCtx)
	})
}

// IsLeader returns true when this replica currently holds a valid active lease.
func (l *LeaderElector) IsLeader() bool {
	if l == nil {
		return true
	}
	return l.isLeader.Load()
}

// Stop releases the active lease (best-effort) and waits for the renewal loop to exit.
func (l *LeaderElector) Stop(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.stopOnce.Do(func() {
		if l.cancel != nil {
			l.cancel()
		}
	})
	if l.done != nil {
		select {
		case <-l.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if l.isLeader.Swap(false) {
		rev := l.rev.Swap(0)
		delCtx, cancel := context.WithTimeout(context.Background(), defaultLeaderOpTimeout)
		defer cancel()
		_ = l.kv.Delete(delCtx, l.key, rev)
	}
	return nil
}

func (l *LeaderElector) loop(ctx context.Context) {
	defer close(l.done)
	ticker := time.NewTicker(l.renewInt)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.tick(ctx)
		}
	}
}

func (l *LeaderElector) tick(parent context.Context) {
	opCtx, cancel := context.WithTimeout(parent, defaultLeaderOpTimeout)
	defer cancel()

	if l.isLeader.Load() {
		rev, err := l.kv.Update(opCtx, l.key, []byte(l.replicaID), l.rev.Load())
		if err != nil {
			l.isLeader.Store(false)
			l.rev.Store(0)
			if l.logger != nil && parent.Err() == nil {
				l.logger.Warn("lost NATS leader lease", "key", l.key, "replica_id", l.replicaID, "error", err)
			}
			return
		}
		l.rev.Store(rev)
		return
	}

	rev, err := l.kv.Create(opCtx, l.key, []byte(l.replicaID))
	if err == nil {
		l.rev.Store(rev)
		l.isLeader.Store(true)
		if l.logger != nil {
			l.logger.Info("acquired NATS leader lease", "key", l.key, "replica_id", l.replicaID)
		}
	}
}
