// Package restateclient dispatches AgentReconciler commands to Restate or local locks.
package restateclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
)

// DirectDispatcher serializes per-agent calls with sharded in-process locks when
// Restate is disabled (unit tests or standalone Supervisor runs).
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

func (d *DirectDispatcher) MarkConflict(ctx context.Context, cmd port.MarkConflictCommand) (domain.Assignment, error) {
	mu := d.lockFor(cmd.AgentID)
	mu.Lock()
	defer mu.Unlock()
	return d.uc.MarkConflict(ctx, cmd)
}

func (d *DirectDispatcher) RecordDriftFailure(ctx context.Context, cmd port.RecordDriftFailureCommand) (domain.Assignment, error) {
	mu := d.lockFor(cmd.AgentID)
	mu.Lock()
	defer mu.Unlock()
	return d.uc.RecordDriftFailure(ctx, cmd)
}

func (d *DirectDispatcher) ResetDriftFailures(ctx context.Context, cmd port.ResetDriftFailuresCommand) (domain.Assignment, error) {
	mu := d.lockFor(cmd.AgentID)
	mu.Lock()
	defer mu.Unlock()
	return d.uc.ResetDriftFailures(ctx, cmd)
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

// RestateDispatcher routes AgentReconciler invocations through Restate Ingress.
type RestateDispatcher struct {
	client *ingress.Client
	uc     usecase.AgentReconcilerUseCase
}

// NewRestateDispatcher constructs a Restate Virtual Object ingress dispatcher.
func NewRestateDispatcher(ingressURL, authKey string, uc usecase.AgentReconcilerUseCase) (*RestateDispatcher, error) {
	if strings.TrimSpace(ingressURL) == "" {
		return nil, errors.New("restate ingress URL is required")
	}
	if uc.Store == nil {
		return nil, errors.New("restate dispatcher requires rollout store for reads")
	}
	var opts []ingress.ClientOption
	if strings.TrimSpace(authKey) != "" {
		opts = append(opts, ingress.WithAuthKey(strings.TrimSpace(authKey)))
	}
	return &RestateDispatcher{
		client: ingress.NewClient(strings.TrimRight(ingressURL, "/"), opts...),
		uc:     uc,
	}, nil
}

func (d *RestateDispatcher) Assign(ctx context.Context, cmd port.AssignCommand) (domain.Assignment, error) {
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	req := ingress.Object[port.AssignCommand, domain.Assignment](d.client, "AgentReconciler", cmd.AgentID, "Assign")
	var out domain.Assignment
	var err error
	if cmd.IdempotencyKey != "" {
		out, err = req.Request(ctx, cmd, restate.WithIdempotencyKey(cmd.IdempotencyKey))
	} else {
		out, err = req.Request(ctx, cmd)
	}
	return out, decodeIngressError(err)
}

func (d *RestateDispatcher) Rollback(ctx context.Context, cmd port.RollbackCommand) (domain.Assignment, error) {
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	req := ingress.Object[port.RollbackCommand, domain.Assignment](d.client, "AgentReconciler", cmd.AgentID, "Rollback")
	var out domain.Assignment
	var err error
	if cmd.IdempotencyKey != "" {
		out, err = req.Request(ctx, cmd, restate.WithIdempotencyKey(cmd.IdempotencyKey))
	} else {
		out, err = req.Request(ctx, cmd)
	}
	return out, decodeIngressError(err)
}

func (d *RestateDispatcher) ReleaseManual(ctx context.Context, cmd port.ReleaseManualCommand) (domain.Assignment, error) {
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	req := ingress.Object[port.ReleaseManualCommand, domain.Assignment](d.client, "AgentReconciler", cmd.AgentID, "ReleaseManual")
	var out domain.Assignment
	var err error
	if cmd.IdempotencyKey != "" {
		out, err = req.Request(ctx, cmd, restate.WithIdempotencyKey(cmd.IdempotencyKey))
	} else {
		out, err = req.Request(ctx, cmd)
	}
	return out, decodeIngressError(err)
}

func (d *RestateDispatcher) MarkConflict(ctx context.Context, cmd port.MarkConflictCommand) (domain.Assignment, error) {
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	req := ingress.Object[port.MarkConflictCommand, domain.Assignment](d.client, "AgentReconciler", cmd.AgentID, "MarkConflict")
	out, err := req.Request(ctx, cmd)
	return out, decodeIngressError(err)
}

func (d *RestateDispatcher) RecordDriftFailure(ctx context.Context, cmd port.RecordDriftFailureCommand) (domain.Assignment, error) {
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	req := ingress.Object[port.RecordDriftFailureCommand, domain.Assignment](d.client, "AgentReconciler", cmd.AgentID, "RecordDriftFailure")
	out, err := req.Request(ctx, cmd)
	return out, decodeIngressError(err)
}

func (d *RestateDispatcher) ResetDriftFailures(ctx context.Context, cmd port.ResetDriftFailuresCommand) (domain.Assignment, error) {
	if !domain.IsValidUUID(cmd.AgentID) {
		return domain.Assignment{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	req := ingress.Object[port.ResetDriftFailuresCommand, domain.Assignment](d.client, "AgentReconciler", cmd.AgentID, "ResetDriftFailures")
	out, err := req.Request(ctx, cmd)
	return out, decodeIngressError(err)
}

func (d *RestateDispatcher) GetAssignment(ctx context.Context, agentID string) (domain.Assignment, error) {
	return d.uc.GetAssignment(ctx, agentID)
}

func (d *RestateDispatcher) NotifyStatus(ctx context.Context, notification port.StatusNotification) error {
	if !domain.IsValidUUID(notification.AgentID) {
		return nil
	}
	sender := ingress.Object[port.StatusNotification, struct {
		Updated bool   `json:"updated"`
		State   string `json:"state"`
	}](d.client, "AgentReconciler", notification.AgentID, "OnAgentStatus")
	key := fmt.Sprintf("opamp-%s-%s-%d", notification.AgentID, notification.Report.EnrollmentID, notification.Sequence)
	_, err := sender.Send(ctx, notification, restate.WithIdempotencyKey(key))
	return err
}

func (d *RestateDispatcher) NotifyAgentConnected(ctx context.Context, notification port.AgentConnectedNotification) error {
	if !domain.IsValidUUID(notification.AgentID) {
		return nil
	}
	sender := ingress.Object[port.AgentConnectedNotification, struct {
		Updated bool   `json:"updated"`
		State   string `json:"state"`
	}](d.client, "AgentReconciler", notification.AgentID, "OnAgentConnected")
	key := fmt.Sprintf("connected-%s-%s-%t-%d", notification.AgentID, notification.EnrollmentID, notification.ComponentsComplete, notification.Sequence)
	_, err := sender.Send(ctx, notification, restate.WithIdempotencyKey(key))
	return err
}

func decodeIngressError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "[ROLLOUT:NON_LINUX]"):
		return domain.ErrNonLinuxRemoteConfig("")
	case strings.Contains(msg, "[ROLLOUT:ASSIGNMENT_NOT_FOUND]"):
		return domain.ErrAssignmentNotFound
	case strings.Contains(msg, "[ROLLOUT:REVISION_NOT_FOUND]"):
		return domain.ErrRevisionNotFound
	case strings.Contains(msg, "[ROLLOUT:INVALID]"):
		return fmt.Errorf("%w: %s", domain.ErrInvalidRequest, msg)
	case strings.Contains(msg, "[ROLLOUT:AGENT_OFFLINE]"):
		return domain.ErrAgentOffline
	case strings.Contains(msg, "[ROLLOUT:INCOMPATIBLE]"):
		return fmt.Errorf("%w: %s", domain.ErrIncompatibleRuntime, msg)
	case strings.Contains(msg, "[ROLLOUT:NO_PREVIOUS]"):
		return domain.ErrNoPreviousRevision
	case strings.Contains(msg, "[ROLLOUT:OWNED_MANUAL]"):
		return domain.ErrOwnedByManual
	case strings.Contains(msg, "[ROLLOUT:DELIVERY_FAILED]"):
		return domain.ErrDeliveryFailed
	default:
		return err
	}
}
