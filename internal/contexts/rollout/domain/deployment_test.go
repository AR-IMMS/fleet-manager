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
	if len(dep.Targets) != 2 || dep.Summary.Total != 2 || dep.Summary.Queued != 2 || dep.Status != DeploymentStatusInProgress {
		t.Fatalf("unexpected deployment initialization: %+v", dep)
	}
	if dep.RequestHash != ComputeDeploymentRequestHash(testRev1UUID, []string{agentA, agentB}, false) {
		t.Fatalf("expected deterministic canonical request hash regardless of target order")
	}
	if dep.RequestHash == ComputeDeploymentRequestHash(testRev1UUID, []string{agentA, agentB}, true) {
		t.Fatalf("force_override must alter request hash")
	}

	// Summary & join transitions: QUEUED/PENDING stay IN_PROGRESS; CONVERGED+SKIPPED -> COMPLETED; ERROR -> COMPLETED_WITH_FAILURES.
	summary, st := ComputeDeploymentSummary([]DeploymentTarget{
		{AgentID: agentA, State: TargetStateDispatched, AssignmentState: AssignmentStateConverged},
		{AgentID: agentB, State: TargetStateQueued},
	})
	if st != DeploymentStatusInProgress || summary.Dispatched != 1 || summary.Converged != 1 || summary.Queued != 1 {
		t.Fatalf("unexpected pending summary=%+v status=%s", summary, st)
	}
	EnrichDeploymentWithAssignments(&dep, map[string]Assignment{
		agentA: {AgentID: agentA, DesiredHash: testHash('1'), ReportedHash: testHash('1'), ReportedStatus: "APPLIED", ReportedHealthy: true},
	})
	dep.Targets[0].State = TargetStateDispatched
	dep.Targets[1].State = TargetStateSkipped
	EnrichDeploymentWithAssignments(&dep, map[string]Assignment{
		agentB: {AgentID: agentB, DesiredHash: testHash('1'), ReportedHash: testHash('1'), ReportedStatus: "APPLIED", ReportedHealthy: true},
	})
	if dep.Status != DeploymentStatusCompleted || dep.Summary.Converged != 1 || dep.Summary.Skipped != 1 {
		t.Fatalf("expected COMPLETED with converged+skipped, got %s summary=%+v", dep.Status, dep.Summary)
	}
	_, st = ComputeDeploymentSummary([]DeploymentTarget{
		{AgentID: agentA, State: TargetStateDispatched, AssignmentState: AssignmentStateError},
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
