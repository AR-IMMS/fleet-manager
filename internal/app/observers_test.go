package app

import (
	"context"
	"sync"
	"testing"
	"time"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	identitydomain "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	opsdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

type blockingObserverDispatcher struct {
	startedOnce sync.Once
	started     chan struct{}
}

func (d *blockingObserverDispatcher) signalStarted() {
	d.startedOnce.Do(func() {
		if d.started != nil {
			close(d.started)
		}
	})
}

func (d *blockingObserverDispatcher) Assign(context.Context, rolloutport.AssignCommand) (rolloutdomain.Assignment, error) {
	return rolloutdomain.Assignment{}, nil
}

func (d *blockingObserverDispatcher) Rollback(context.Context, rolloutport.RollbackCommand) (rolloutdomain.Assignment, error) {
	return rolloutdomain.Assignment{}, nil
}

func (d *blockingObserverDispatcher) ReleaseManual(context.Context, rolloutport.ReleaseManualCommand) (rolloutdomain.Assignment, error) {
	return rolloutdomain.Assignment{}, nil
}

func (d *blockingObserverDispatcher) MarkConflict(context.Context, rolloutport.MarkConflictCommand) (rolloutdomain.Assignment, error) {
	return rolloutdomain.Assignment{}, nil
}

func (d *blockingObserverDispatcher) RecordDriftFailure(context.Context, rolloutport.RecordDriftFailureCommand) (rolloutdomain.Assignment, error) {
	return rolloutdomain.Assignment{}, nil
}

func (d *blockingObserverDispatcher) ResetDriftFailures(context.Context, rolloutport.ResetDriftFailuresCommand) (rolloutdomain.Assignment, error) {
	return rolloutdomain.Assignment{}, nil
}

func (d *blockingObserverDispatcher) GetAssignment(context.Context, string) (rolloutdomain.Assignment, error) {
	return rolloutdomain.Assignment{}, nil
}

func (d *blockingObserverDispatcher) NotifyStatus(ctx context.Context, _ rolloutport.StatusNotification) error {
	d.signalStarted()
	<-ctx.Done()
	return ctx.Err()
}

func (d *blockingObserverDispatcher) NotifyAgentConnected(ctx context.Context, _ rolloutport.AgentConnectedNotification) error {
	d.signalStarted()
	<-ctx.Done()
	return ctx.Err()
}

type blockingRestartStore struct {
	startedOnce sync.Once
	started     chan struct{}
}

func (s *blockingRestartStore) GetByID(context.Context, string) (opsdomain.RestartOperation, error) {
	return opsdomain.RestartOperation{}, nil
}

func (s *blockingRestartStore) GetByIdempotencyKey(context.Context, string) (opsdomain.RestartOperation, bool, error) {
	return opsdomain.RestartOperation{}, false, nil
}

func (s *blockingRestartStore) LatestForAgent(context.Context, string) (opsdomain.RestartOperation, bool, error) {
	return opsdomain.RestartOperation{}, false, nil
}

func (s *blockingRestartStore) CreatePending(context.Context, opsdomain.RestartOperation) error {
	return nil
}

func (s *blockingRestartStore) FindPendingByAgent(ctx context.Context, _ string) ([]opsdomain.RestartOperation, error) {
	s.startedOnce.Do(func() {
		if s.started != nil {
			close(s.started)
		}
	})
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *blockingRestartStore) UpdateVerification(context.Context, opsdomain.RestartOperation) error {
	return nil
}

func TestQueuedObserversConcurrentSendAndStopWithoutPanic(t *testing.T) {
	agentID, err := identitydomain.ParseAgentID("11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatalf("ParseAgentID failed: %v", err)
	}

	t.Run("RemoteConfigObserver", func(t *testing.T) {
		disp := &blockingObserverDispatcher{started: make(chan struct{})}
		obs := newQueuedRemoteConfigObserver(disp, rolloutusecase.DriftReconcilerUseCase{}, nil)

		stopProducers := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stopProducers:
						return
					default:
						obs.OnRemoteConfigReported(context.Background(), identityport.RemoteConfigReport{
							AgentID:      agentID,
							EnrollmentID: "enroll-1",
						})
					}
				}
			}()
		}

		select {
		case <-disp.started:
		case <-time.After(time.Second):
			t.Fatal("worker did not start processing report")
		}

		stopCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if err := obs.Stop(stopCtx); err != nil {
			t.Fatalf("Stop returned error: %v", err)
		}
		// Keep producers hammering briefly after Stop to prove no panic on closed channel.
		time.Sleep(10 * time.Millisecond)
		close(stopProducers)
		wg.Wait()
	})

	t.Run("AgentConnectedObserver", func(t *testing.T) {
		disp := &blockingObserverDispatcher{started: make(chan struct{})}
		obs := newQueuedAgentConnectedObserver(disp, rolloutusecase.DriftReconcilerUseCase{}, nil)

		stopProducers := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stopProducers:
						return
					default:
						obs.OnAgentConnected(context.Background(), identityport.AgentConnectedEvent{
							AgentID:      agentID,
							EnrollmentID: "enroll-1",
						})
					}
				}
			}()
		}

		select {
		case <-disp.started:
		case <-time.After(time.Second):
			t.Fatal("worker did not start processing connect event")
		}

		stopCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if err := obs.Stop(stopCtx); err != nil {
			t.Fatalf("Stop returned error: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
		close(stopProducers)
		wg.Wait()
	})

	t.Run("HealthObserver", func(t *testing.T) {
		store := &blockingRestartStore{started: make(chan struct{})}
		obs := newQueuedHealthObserver(opsusecase.RestartHealthReconciler{Store: store}, nil)

		stopProducers := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stopProducers:
						return
					default:
						obs.OnHealthReported(context.Background(), identityport.HealthReportEvent{
							AgentID: agentID,
							Healthy: true,
						})
					}
				}
			}()
		}

		select {
		case <-store.started:
		case <-time.After(time.Second):
			t.Fatal("worker did not start processing health event")
		}

		stopCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if err := obs.Stop(stopCtx); err != nil {
			t.Fatalf("Stop returned error: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
		close(stopProducers)
		wg.Wait()
	})
}
