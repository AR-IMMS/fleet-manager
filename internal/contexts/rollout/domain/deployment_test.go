package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestDeploymentCreationSummaryAndHash(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	agentA := "11111111-1111-4111-8111-111111111111"
	agentB := "22222222-2222-4222-8222-222222222222"
	depID := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"

	dep, err := NewDeployment(
		depID,
		"idem-1",
		RevisionTarget{RevisionID: testRev1UUID, SHA256: testHash('1')},
		[]string{agentB, agentA, agentB},
		false,
		"operator-1",
		now,
	)
	if err != nil {
		t.Fatalf("NewDeployment failed: %v", err)
	}
	if len(dep.Targets) != 2 || dep.Summary.Total != 2 || dep.Summary.InProgress != 2 || dep.Status != DeploymentStatusInProgress {
		t.Fatalf("unexpected deployment initialization: %+v", dep)
	}
	if dep.RequestHash != ComputeDeploymentRequestHash(testRev1UUID, []string{agentA, agentB}, false) {
		t.Fatalf("expected deterministic canonical request hash regardless of target order")
	}
	if dep.RequestHash == ComputeDeploymentRequestHash(testRev1UUID, []string{agentA, agentB}, true) {
		t.Fatalf("force_override must alter request hash")
	}

	// Summary transitions: pending_offline stays IN_PROGRESS; skipped + effective -> COMPLETED; failed -> COMPLETED_WITH_FAILURES.
	summary, st := ComputeDeploymentSummary([]DeploymentTarget{
		{AgentID: agentA, State: TargetStateEffective},
		{AgentID: agentB, State: TargetStatePendingOffline},
	})
	if st != DeploymentStatusInProgress || summary.Effective != 1 || summary.PendingOffline != 1 {
		t.Fatalf("unexpected pending summary=%+v status=%s", summary, st)
	}
	_, st = ComputeDeploymentSummary([]DeploymentTarget{
		{AgentID: agentA, State: TargetStateEffective},
		{AgentID: agentB, State: TargetStateSkipped},
	})
	if st != DeploymentStatusCompleted {
		t.Fatalf("expected COMPLETED with effective+skipped, got %s", st)
	}
	_, st = ComputeDeploymentSummary([]DeploymentTarget{
		{AgentID: agentA, State: TargetStateFailed},
		{AgentID: agentB, State: TargetStateSkipped},
	})
	if st != DeploymentStatusCompletedWithFailures {
		t.Fatalf("expected COMPLETED_WITH_FAILURES, got %s", st)
	}
}

func TestDeploymentBranchErrors(t *testing.T) {
	cases := []struct {
		err    error
		reason string
		tag    string
	}{
		{ErrCanaryAndRingRollout(), "CANARY_ROLLOUT_DEFERRED", "BRANCH[G04-P01-CanaryAndRingRollout]"},
		{ErrDynamicQueryTargetResolution(), "DYNAMIC_TARGET_QUERY_DEFERRED", "BRANCH[G04-P01-DynamicQueryTargetResolution]"},
		{ErrMaintenanceWindowScheduling(), "MAINTENANCE_WINDOW_DEFERRED", "BRANCH[G04-P02-MaintenanceWindowScheduling]"},
		{ErrDistributedAtomicRollback(), "DISTRIBUTED_ATOMIC_ROLLBACK_DEFERRED", "BRANCH[G04-P02-DistributedAtomicRollback]"},
	}
	for _, tc := range cases {
		var be *brancherr.BranchError
		if !errors.As(tc.err, &be) || be.Kind != brancherr.KindDeferred || be.Reason != tc.reason || be.Tag != tc.tag {
			t.Fatalf("unexpected branch error %+v (want reason=%s tag=%s)", be, tc.reason, tc.tag)
		}
	}
}
