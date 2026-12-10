package session

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

const observationWriteTimeout = 2 * time.Second

type observationKey struct {
	agentID      domain.AgentID
	enrollmentID string
}

type pendingObservation struct {
	latest     domain.Observation
	generation uint64
}

// StartObservationPersistence starts bounded workers for asynchronous Mongo
// writes. It must run after SetObservationStore and before OpAMP accepts reports.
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
	ctx, cancel := context.WithCancel(context.Background())
	r.persistenceQueue = make(chan observationKey, maxTracked)
	r.persistencePending = make(map[observationKey]*pendingObservation)
	r.persistenceCancel = cancel
	r.persistenceDone = make(chan struct{})
	r.persistenceLogger = logger
	r.persistenceStarted = true
	go r.runObservationWorkers(ctx, workerCount)
	return nil
}

// StopObservationPersistence cancels in-flight writes and waits for workers.
// Pending RAM snapshots may be lost on shutdown, as they may be on a crash.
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

func (r *Registry) enqueueObservation(key observationKey, generation uint64, observation domain.Observation) (uint64, bool) {
	r.persistenceMu.Lock()
	defer r.persistenceMu.Unlock()
	if !r.persistenceStarted || r.persistenceStopped {
		return 0, false
	}
	if pending := r.persistencePending[key]; pending != nil {
		if generation <= pending.generation {
			if pending.generation == math.MaxUint64 {
				return 0, false
			}
			generation = pending.generation + 1
		}
		pending.latest = observation
		pending.generation = generation
		return generation, true
	}
	if len(r.persistencePending) >= maxTracked {
		return 0, false
	}
	pending := &pendingObservation{latest: observation, generation: generation}
	select {
	case r.persistenceQueue <- key:
		r.persistencePending[key] = pending
		return generation, true
	default:
		return 0, false
	}
}

func (r *Registry) runObservationWorkers(ctx context.Context, count int) {
	var workers sync.WaitGroup
	workers.Add(count)
	for range count {
		go func() {
			defer workers.Done()
			r.observationWorker(ctx)
		}()
	}
	workers.Wait()
	r.persistenceMu.Lock()
	clear(r.persistencePending)
	r.persistenceMu.Unlock()
	close(r.persistenceDone)
}

func (r *Registry) observationWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case key := <-r.persistenceQueue:
			if ctx.Err() != nil {
				return
			}
			r.persistLatestObservation(ctx, key)
		}
	}
}

func (r *Registry) persistLatestObservation(ctx context.Context, key observationKey) {
	var persistedGeneration uint64
	loadedGeneration := false
	retryDelay := 100 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return
		}
		r.persistenceMu.Lock()
		pending := r.persistencePending[key]
		if pending == nil {
			r.persistenceMu.Unlock()
			return
		}
		snapshot := pending.latest
		snapshotGeneration := pending.generation
		r.persistenceMu.Unlock()

		if !loadedGeneration {
			readCtx, cancel := context.WithTimeout(ctx, observationWriteTimeout)
			_, storedGeneration, _, err := r.store.LoadObservation(readCtx, key.agentID, key.enrollmentID)
			cancel()
			if err != nil {
				r.logObservationRetry(key, 0, err)
				if !waitForObservationRetry(ctx, retryDelay) {
					return
				}
				retryDelay = nextObservationRetry(retryDelay)
				continue
			}
			persistedGeneration = storedGeneration
			loadedGeneration = true
		}
		if persistedGeneration == math.MaxUint64 {
			r.logObservationRetry(key, persistedGeneration, fmt.Errorf("generation exhausted"))
			if !waitForObservationRetry(ctx, retryDelay) {
				return
			}
			retryDelay = nextObservationRetry(retryDelay)
			continue
		}

		targetGeneration := persistedGeneration + 1
		if snapshotGeneration > targetGeneration {
			targetGeneration = snapshotGeneration
		}
		writeCtx, cancel := context.WithTimeout(ctx, observationWriteTimeout)
		applied, err := r.store.SaveObservation(writeCtx, key.agentID, key.enrollmentID, targetGeneration, snapshot)
		cancel()
		if err != nil {
			r.logObservationRetry(key, targetGeneration, err)
			if !waitForObservationRetry(ctx, retryDelay) {
				return
			}
			retryDelay = nextObservationRetry(retryDelay)
			continue
		}
		if !applied {
			// Another writer advanced the database fence. Reload before retrying.
			loadedGeneration = false
			continue
		}

		retryDelay = 100 * time.Millisecond
		r.persistenceMu.Lock()
		pending = r.persistencePending[key]
		if pending == nil || pending.generation == snapshotGeneration {
			delete(r.persistencePending, key)
			r.persistenceMu.Unlock()
			return
		}
		r.persistenceMu.Unlock()
	}
}

func (r *Registry) logObservationRetry(key observationKey, generation uint64, err error) {
	r.persistenceLogger.Warn("observation persistence will retry", "agent_id", key.agentID.String(), "generation", generation, "error", err)
}

func waitForObservationRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func nextObservationRetry(delay time.Duration) time.Duration {
	if delay >= 5*time.Second {
		return 5 * time.Second
	}
	delay *= 2
	if delay > 5*time.Second {
		return 5 * time.Second
	}
	return delay
}
