package app

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultObserverQueueCapacity = 4096
	defaultObserverWorkers       = 8
)

type boundedEventQueue[T any] struct {
	name       string
	ch         chan T
	perItemTTL time.Duration
	handler    func(context.Context, T)
	logger     *slog.Logger

	mu       sync.RWMutex
	stopped  bool
	stopOnce sync.Once

	runCtx    context.Context
	runCancel context.CancelFunc
	wg        sync.WaitGroup
	done      chan struct{}

	dropped    atomic.Int64
	lastWarnNs atomic.Int64
}

func newBoundedEventQueue[T any](
	name string,
	capacity int,
	workers int,
	perItemTTL time.Duration,
	logger *slog.Logger,
	handler func(context.Context, T),
) *boundedEventQueue[T] {
	if capacity <= 0 {
		capacity = defaultObserverQueueCapacity
	}
	if workers <= 0 {
		workers = defaultObserverWorkers
	}
	if perItemTTL <= 0 {
		perItemTTL = 5 * time.Second
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	q := &boundedEventQueue[T]{
		name:       name,
		ch:         make(chan T, capacity),
		perItemTTL: perItemTTL,
		handler:    handler,
		logger:     logger,
		runCtx:     runCtx,
		runCancel:  runCancel,
		done:       make(chan struct{}),
	}
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go q.worker()
	}
	go func() {
		q.wg.Wait()
		close(q.done)
	}()
	return q
}

func (q *boundedEventQueue[T]) Enqueue(ev T) {
	q.mu.RLock()
	if q.stopped {
		q.mu.RUnlock()
		return
	}
	select {
	case q.ch <- ev:
		q.mu.RUnlock()
		return
	default:
	}
	q.mu.RUnlock()

	total := q.dropped.Add(1)
	nowNs := time.Now().UnixNano()
	prev := q.lastWarnNs.Load()
	if q.logger != nil && nowNs-prev >= int64(5*time.Second) && q.lastWarnNs.CompareAndSwap(prev, nowNs) {
		q.logger.Warn("observer queue full; dropping event", "queue", q.name, "dropped_total", total)
	}
}

func (q *boundedEventQueue[T]) worker() {
	defer q.wg.Done()
	for ev := range q.ch {
		if q.runCtx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(q.runCtx, q.perItemTTL)
		q.handler(ctx, ev)
		cancel()
	}
}

// Stop closes incoming submissions and drains queued events for a bounded grace
// period before cancelling in-flight handlers, ensuring blocked handlers unwind
// cleanly within ctx's deadline.
func (q *boundedEventQueue[T]) Stop(ctx context.Context) error {
	q.stopOnce.Do(func() {
		q.mu.Lock()
		q.stopped = true
		close(q.ch)
		q.mu.Unlock()
	})
	drainGrace := 2 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		half := time.Until(deadline) / 2
		if half < drainGrace {
			drainGrace = half
		}
		if drainGrace < 25*time.Millisecond {
			drainGrace = 25 * time.Millisecond
		}
	}
	timer := time.NewTimer(drainGrace)
	defer timer.Stop()

	select {
	case <-q.done:
		q.runCancel()
		return nil
	case <-timer.C:
		q.runCancel()
		select {
		case <-q.done:
			return nil
		case <-ctx.Done():
			<-q.done
			return ctx.Err()
		}
	case <-ctx.Done():
		q.runCancel()
		<-q.done
		return ctx.Err()
	}
}
