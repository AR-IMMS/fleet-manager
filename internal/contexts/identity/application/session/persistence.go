package session

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const (
	observationWriteTimeout = 5 * time.Second
	// DefaultObservationFlushInterval batches OpAMP observations to identity_agents every 2s.
	DefaultObservationFlushInterval = 2 * time.Second
)

type observationKey struct {
	agentID      domain.AgentID
	enrollmentID string
}

type pendingObservation struct {
	enrollmentID string
	latest       domain.Observation
	generation   uint64
}

// SetObservationFlushInterval configures the batch flush interval (defaults to 2s).
func (r *Registry) SetObservationFlushInterval(d time.Duration) {
	r.persistenceMu.Lock()
	defer r.persistenceMu.Unlock()
	if d > 0 {
		r.persistenceFlush = d
	}
}

// StartObservationPersistence starts the 2s batch flusher for asynchronous Mongo
// writes into identity_agents. Must run after SetObservationStore.
func (r *Registry) StartObservationPersistence(workerCount int, logger *slog.Logger) error {
	if workerCount < 1 {
		return fmt.Errorf("observation persistence requires at least one worker")
	}
	r.persistenceMu.Lock()
	defer r.persistenceMu.Unlock()
	if r.store == nil {
		return fmt.Errorf("observation persistence store is required")
	}
	if r.persistenceStarted {
		return fmt.Errorf("observation persistence already started")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if r.persistenceFlush <= 0 {
		r.persistenceFlush = DefaultObservationFlushInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.persistenceDirty = make(map[domain.AgentID]pendingObservation)
	r.persistenceNotify = make(chan struct{}, 1)
	r.persistenceCancel = cancel
	r.persistenceDone = make(chan struct{})
	r.persistenceLogger = logger
	r.persistenceStarted = true
	go r.runObservationBatcher(ctx)
	return nil
}

// StopObservationPersistence flushes remaining dirty observations, cancels retries, and waits for exit.
func (r *Registry) StopObservationPersistence(ctx context.Context) error {
	r.persistenceMu.Lock()
	if !r.persistenceStarted {
		r.persistenceMu.Unlock()
		return nil
	}
	if !r.persistenceStopped {
		r.persistenceStopped = true
		r.persistenceCancel()
	}
	done := r.persistenceDone
	r.persistenceMu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Registry) enqueueObservation(key observationKey, generation uint64, observation domain.Observation, urgent bool) (uint64, bool) {
	r.persistenceMu.Lock()
	defer r.persistenceMu.Unlock()
	if !r.persistenceStarted || r.persistenceStopped {
		return 0, false
	}
	if existing, ok := r.persistenceDirty[key.agentID]; ok && existing.enrollmentID == key.enrollmentID {
		if generation <= existing.generation {
			if existing.generation == math.MaxUint64 {
				return 0, false
			}
			generation = existing.generation + 1
		}
	}
	r.persistenceDirty[key.agentID] = pendingObservation{
		enrollmentID: key.enrollmentID,
		latest:       observation,
		generation:   generation,
	}
	if urgent && r.persistenceNotify != nil {
		select {
		case r.persistenceNotify <- struct{}{}:
		default:
		}
	}
	return generation, true
}

func (r *Registry) runObservationBatcher(ctx context.Context) {
	defer close(r.persistenceDone)

	r.persistenceMu.Lock()
	interval := r.persistenceFlush
	r.persistenceMu.Unlock()
	if interval <= 0 {
		interval = DefaultObservationFlushInterval
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	persistedGen := make(map[observationKey]uint64)
	for {
		select {
		case <-ctx.Done():
			flushCtx, cancel := context.WithTimeout(context.Background(), observationWriteTimeout)
			r.flushDirtyBatch(flushCtx, persistedGen)
			cancel()
			r.persistenceMu.Lock()
			clear(r.persistenceDirty)
			r.persistenceMu.Unlock()
			return
		case <-r.persistenceNotify:
			r.flushDirtyBatch(ctx, persistedGen)
		case <-ticker.C:
			r.flushDirtyBatch(ctx, persistedGen)
		}
	}
}

func (r *Registry) flushDirtyBatch(ctx context.Context, persistedGen map[observationKey]uint64) {
	r.persistenceMu.Lock()
	if len(r.persistenceDirty) == 0 {
		r.persistenceMu.Unlock()
		return
	}
	snapshot := make(map[domain.AgentID]pendingObservation, len(r.persistenceDirty))
	for id, item := range r.persistenceDirty {
		snapshot[id] = item
		delete(r.persistenceDirty, id)
	}
	r.persistenceMu.Unlock()

	batch := make([]port.AgentObservationBatchItem, 0, len(snapshot))
	for id, item := range snapshot {
		if ctx.Err() != nil {
			r.requeueUnflushed(snapshot)
			return
		}
		key := observationKey{agentID: id, enrollmentID: item.enrollmentID}
		storedGen, known := persistedGen[key]
		if !known {
			readCtx, cancel := context.WithTimeout(ctx, observationWriteTimeout)
			_, loadedGen, _, err := r.store.LoadObservation(readCtx, id, item.enrollmentID)
			cancel()
			if err != nil {
				r.logObservationRetry(key, 0, err)
				r.requeueEntry(id, item)
				continue
			}
			storedGen = loadedGen
			persistedGen[key] = storedGen
		}
		if storedGen == math.MaxUint64 {
			r.logObservationRetry(key, storedGen, fmt.Errorf("generation exhausted"))
			continue
		}
		targetGen := storedGen + 1
		if item.generation > targetGen {
			targetGen = item.generation
		}
		item.generation = targetGen
		snapshot[id] = item
		batch = append(batch, port.AgentObservationBatchItem{
			AgentID:      id,
			EnrollmentID: item.enrollmentID,
			Generation:   targetGen,
			Observation:  item.latest,
		})
	}
	if len(batch) == 0 {
		return
	}

	if bulkStore, ok := r.store.(port.BulkObservationStore); ok {
		writeCtx, cancel := context.WithTimeout(ctx, observationWriteTimeout)
		err := bulkStore.SaveObservationsBulk(writeCtx, batch)
		cancel()
		if err != nil {
			r.logBatchRetry(len(batch), err)
			r.requeueUnflushed(snapshot)
			return
		}
		for _, item := range batch {
			persistedGen[observationKey{agentID: item.AgentID, enrollmentID: item.EnrollmentID}] = item.Generation
		}
		return
	}

	for _, item := range batch {
		if ctx.Err() != nil {
			r.requeueEntry(item.AgentID, snapshot[item.AgentID])
			continue
		}
		key := observationKey{agentID: item.AgentID, enrollmentID: item.EnrollmentID}
		writeCtx, cancel := context.WithTimeout(ctx, observationWriteTimeout)
		applied, err := r.store.SaveObservation(writeCtx, item.AgentID, item.EnrollmentID, item.Generation, item.Observation)
		cancel()
		if err != nil {
			r.logObservationRetry(key, item.Generation, err)
			r.requeueEntry(item.AgentID, snapshot[item.AgentID])
			continue
		}
		if !applied {
			delete(persistedGen, key)
			r.requeueEntry(item.AgentID, snapshot[item.AgentID])
			continue
		}
		persistedGen[key] = item.Generation
	}
}

func (r *Registry) requeueUnflushed(snapshot map[domain.AgentID]pendingObservation) {
	for id, item := range snapshot {
		r.requeueEntry(id, item)
	}
}

func (r *Registry) requeueEntry(id domain.AgentID, item pendingObservation) {
	r.persistenceMu.Lock()
	defer r.persistenceMu.Unlock()
	if r.persistenceDirty == nil {
		return
	}
	if existing, ok := r.persistenceDirty[id]; ok {
		if existing.enrollmentID == item.enrollmentID && existing.generation < item.generation {
			r.persistenceDirty[id] = item
		}
		return
	}
	r.persistenceDirty[id] = item
}

func (r *Registry) logObservationRetry(key observationKey, generation uint64, err error) {
	if r.persistenceLogger != nil {
		r.persistenceLogger.Warn("observation persistence will retry", "agent_id", key.agentID.String(), "generation", generation, "error", err)
	}
}

func (r *Registry) logBatchRetry(size int, err error) {
	if r.persistenceLogger != nil {
		r.persistenceLogger.Warn("observation bulk persistence will retry", "batch_size", size, "error", err)
	}
}
