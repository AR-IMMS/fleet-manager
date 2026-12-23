package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	// DefaultWorkerCount sets the JetStream rollout worker concurrency.
	DefaultWorkerCount = 8
	workerConsumerName = "fleet-rollout-workers"
)

// ReconcileJob is the JetStream command payload enqueued per target agent in a Deployment.
type ReconcileJob struct {
	DeploymentID  string `json:"deployment_id"`
	AgentID       string `json:"agent_id"`
	RevisionID    string `json:"revision_id"`
	ForceOverride bool   `json:"force_override,omitempty"`
	ActorID       string `json:"actor_id"`
}

// DeploymentDispatcher fans out bulk rollout target jobs onto the FLEET_COMMANDS
// WorkQueuePolicy JetStream stream.
type DeploymentDispatcher struct {
	js jetstream.JetStream
}

var _ port.DeploymentDispatcher = (*DeploymentDispatcher)(nil)

// NewDeploymentDispatcher constructs a JetStream bulk deployment publisher.
func NewDeploymentDispatcher(js jetstream.JetStream) (*DeploymentDispatcher, error) {
	if js == nil {
		return nil, errors.New("JetStream client is required")
	}
	return &DeploymentDispatcher{js: js}, nil
}

// StartDeployment enqueues one durable reconciliation command per target agent.
func (d *DeploymentDispatcher) StartDeployment(ctx context.Context, cmd port.RunDeploymentCommand) error {
	if ctx == nil {
		return fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if !domain.IsValidUUID(cmd.DeploymentID) {
		return fmt.Errorf("%w: deployment_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	for _, agentID := range cmd.TargetAgentIDs {
		job := ReconcileJob{
			DeploymentID:  cmd.DeploymentID,
			AgentID:       agentID,
			RevisionID:    cmd.RevisionID,
			ForceOverride: cmd.ForceOverride,
			ActorID:       cmd.ActorID,
		}
		payload, err := json.Marshal(job)
		if err != nil {
			return fmt.Errorf("marshal rollout reconcile job: %w", err)
		}
		subject := platformnats.SubjectRolloutReconcilePrefix + agentID
		msgID := fmt.Sprintf("dep-%s-%s", cmd.DeploymentID, agentID)
		if _, err := d.js.Publish(ctx, subject, payload, jetstream.WithMsgID(msgID)); err != nil {
			return fmt.Errorf("enqueue rollout job %s: %w", msgID, err)
		}
	}
	return nil
}

// DeploymentWorkerPool consumes FLEET_COMMANDS reconciliation jobs across 8 workers.
type DeploymentWorkerPool struct {
	js         jetstream.JetStream
	reconciler port.ReconcilerDispatcher
	store      port.DeploymentStore
	workers    int
	logger     *slog.Logger

	cc     jetstream.ConsumeContext
	jobsCh chan jetstream.Msg
	wg     sync.WaitGroup
}

// NewDeploymentWorkerPool constructs a JetStream worker pool for bulk rollouts.
func NewDeploymentWorkerPool(
	js jetstream.JetStream,
	reconciler port.ReconcilerDispatcher,
	store port.DeploymentStore,
	workers int,
	logger *slog.Logger,
) (*DeploymentWorkerPool, error) {
	if js == nil || reconciler == nil || store == nil {
		return nil, errors.New("deployment worker pool requires JetStream, reconciler, and deployment store")
	}
	if workers <= 0 {
		workers = DefaultWorkerCount
	}
	return &DeploymentWorkerPool{
		js:         js,
		reconciler: reconciler,
		store:      store,
		workers:    workers,
		logger:     logger,
	}, nil
}

// Start binds the durable consumer and launches the worker goroutine pool.
func (p *DeploymentWorkerPool) Start(ctx context.Context) error {
	if ctx == nil {
		return errors.New("start context is required")
	}
	cons, err := p.js.CreateOrUpdateConsumer(ctx, platformnats.StreamCommands, jetstream.ConsumerConfig{
		Durable:       workerConsumerName,
		FilterSubject: platformnats.SubjectRolloutReconcileWild,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       60 * time.Second,
		MaxDeliver:    5,
	})
	if err != nil {
		return fmt.Errorf("ensure rollout worker consumer: %w", err)
	}

	p.jobsCh = make(chan jetstream.Msg, p.workers*2)
	for range p.workers {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for msg := range p.jobsCh {
				p.processMessage(msg)
			}
		}()
	}

	cc, err := cons.Consume(func(msg jetstream.Msg) {
		p.jobsCh <- msg
	}, jetstream.PullMaxMessages(p.workers))
	if err != nil {
		close(p.jobsCh)
		p.wg.Wait()
		return fmt.Errorf("consume rollout commands: %w", err)
	}
	p.cc = cc
	return nil
}

// Stop stops fetching new commands and waits for active workers to finish.
func (p *DeploymentWorkerPool) Stop(ctx context.Context) error {
	if p == nil || p.cc == nil {
		return nil
	}
	p.cc.Stop()
	close(p.jobsCh)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.wg.Wait()
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *DeploymentWorkerPool) processMessage(msg jetstream.Msg) {
	var job ReconcileJob
	if err := json.Unmarshal(msg.Data(), &job); err != nil {
		if p.logger != nil {
			p.logger.Warn("dropping malformed rollout command", "error", err)
		}
		_ = msg.Term()
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if dep, err := p.store.GetByID(ctx, job.DeploymentID); err != nil {
		if errors.Is(err, domain.ErrStoreUnavailable) {
			_ = msg.NakWithDelay(3 * time.Second)
			return
		}
		if errors.Is(err, domain.ErrDeploymentNotFound) {
			_ = msg.Ack()
			return
		}
	} else if dep.Status == domain.DeploymentStatusCancelled || dep.Status == domain.DeploymentStatusPaused {
		_ = msg.Ack()
		return
	}

	assignment, assignErr := p.reconciler.Assign(ctx, port.AssignCommand{
		AgentID:        job.AgentID,
		RevisionID:     job.RevisionID,
		ManagedBy:      domain.ManagedByManual,
		OwnerID:        job.DeploymentID,
		ActorID:        job.ActorID,
		ForceOverride:  job.ForceOverride,
		DeferIfOffline: true,
		IdempotencyKey: fmt.Sprintf("dep-%s-%s", job.DeploymentID, job.AgentID),
	})
	depUC := usecase.DeploymentUseCase{Deployments: p.store}
	_, recErr := depUC.RecordTargetAssignOutcome(ctx, job.DeploymentID, job.AgentID, assignment, assignErr)

	if errors.Is(assignErr, domain.ErrStoreUnavailable) || errors.Is(recErr, domain.ErrStoreUnavailable) {
		_ = msg.NakWithDelay(3 * time.Second)
		return
	}
	_ = msg.Ack()
}
