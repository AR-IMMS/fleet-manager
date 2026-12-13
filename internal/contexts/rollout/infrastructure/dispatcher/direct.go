// Package dispatcher serializes per-agent reconciler commands locally.
package dispatcher

import (
	"context"
	"errors"
	"sync"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

// DirectDispatcher serializes per-agent calls with sharded in-process locks.
type DirectDispatcher struct {
	locks [64]sync.Mutex
	uc    usecase.AgentReconcilerUseCase
}

// NewDirectDispatcher constructs an in-process serialized ReconcilerDispatcher.
func NewDirectDispatcher(uc usecase.AgentReconcilerUseCase) (*DirectDispatcher, error) {
	if uc.Revisions == nil || uc.Delivery == nil || uc.Store == nil {
		return nil, errors.New("direct dispatcher requires complete reconciler use case")
	}
	return &DirectDispatcher{uc: uc}, nil
}

func (d *DirectDispatcher) lockFor(agentID string) *sync.Mutex {
	hash := uint32(2166136261)
	for _, c := range agentID {
		hash = (hash ^ uint32(c)) * 16777619
	}
	return &d.locks[hash%uint32(len(d.locks))]
}

func (d *DirectDispatcher) Assign(ctx context.Context, cmd port.AssignCommand) (domain.Assignment, error) {
	mu := d.lockFor(cmd.AgentID)
	mu.Lock()
	defer mu.Unlock()
	return d.uc.Assign(ctx, cmd)
}

func (d *DirectDispatcher) Rollback(ctx context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
	mu := d.lockFor(cmd.AgentID)
	mu.Lock()
	defer mu.Unlock()
	return d.uc.Rollback(ctx, cmd)
}

func (d *DirectDispatcher) ReleaseManual(ctx context.Context, cmd port.ReleaseManualCommand) (domain.Assignment, error) {
	mu := d.lockFor(cmd.AgentID)
	mu.Lock()
	defer mu.Unlock()
	return d.uc.ReleaseManual(ctx, cmd)
}

func (d *DirectDispatcher) GetAssignment(ctx context.Context, agentID string) (domain.Assignment, error) {
	return d.uc.GetAssignment(ctx, agentID)
}

func (d *DirectDispatcher) NotifyStatus(ctx context.Context, notification port.StatusNotification) error {
	mu := d.lockFor(notification.AgentID)
	mu.Lock()
	defer mu.Unlock()
	_, _, err := d.uc.OnAgentStatus(ctx, notification)
	return err
}

func (d *DirectDispatcher) NotifyAgentConnected(ctx context.Context, notification port.AgentConnectedNotification) error {
	mu := d.lockFor(notification.AgentID)
	mu.Lock()
	defer mu.Unlock()
	_, err := d.uc.OnAgentConnected(ctx, notification)
	return err
}
