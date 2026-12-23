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

func TestDeploymentCancellationAndTerminalHelpers(t *testing.T) {
	if !DeploymentStatusCompleted.IsTerminal() ||
		!DeploymentStatusCompletedWithFailures.IsTerminal() ||
		!DeploymentStatusRolledBack.IsTerminal() ||
		!DeploymentStatusCancelled.IsTerminal() {
		t.Fatalf("expected completed, completed_with_failures, rolled_back, cancelled to be terminal")
	}
	if DeploymentStatusInProgress.IsTerminal() ||
		DeploymentStatusScheduled.IsTerminal() ||
		DeploymentStatusPaused.IsTerminal() {
		t.Fatalf("expected in_progress, scheduled, paused not to be terminal")
	}

	now := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	agentA := "11111111-1111-4111-8111-111111111111"
	agentB := "22222222-2222-4222-8222-222222222222"
	agentC := "33333333-3333-4333-8333-333333333333"

	dep := Deployment{
		DeploymentID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd",
		Status:       DeploymentStatusPaused,
		PausedReason: "wave 0 failed",
		Targets: []DeploymentTarget{
			{AgentID: agentA, State: TargetStateDispatched},
			{AgentID: agentB, State: TargetStateQueued},
			{AgentID: agentC, State: TargetStateSkipped, SkipReason: SkipReasonOwnedByManual},
		},
	}
	if !dep.CanResume() || !dep.CanCancel() {
		t.Fatalf("paused deployment should be both resumable and cancellable")
	}

	cancelledCount := dep.ApplyCancellation(now)
	if cancelledCount != 1 {
		t.Fatalf("expected 1 queued target cancelled, got %d", cancelledCount)
	}
	if dep.Status != DeploymentStatusCancelled || dep.PausedReason != "" {
		t.Fatalf("unexpected status=%s paused_reason=%q", dep.Status, dep.PausedReason)
	}
	if dep.Targets[0].State != TargetStateDispatched {
		t.Fatalf("dispatched target must remain DISPATCHED")
	}
	if dep.Targets[1].State != TargetStateSkipped || dep.Targets[1].SkipReason != SkipReasonDeploymentCancelled {
		t.Fatalf("queued target must become SKIPPED/DEPLOYMENT_CANCELLED, got %+v", dep.Targets[1])
	}
	if dep.Targets[2].SkipReason != SkipReasonOwnedByManual {
		t.Fatalf("existing skipped target skip_reason must be preserved")
	}
	if dep.Summary.Queued != 0 || dep.Summary.Dispatched != 1 || dep.Summary.Skipped != 2 {
		t.Fatalf("unexpected summary after cancel: %+v", dep.Summary)
	}

	// EnrichDeploymentWithAssignments must preserve CANCELLED even with pending/converged targets.
	EnrichDeploymentWithAssignments(&dep, map[string]Assignment{
		agentA: {AgentID: agentA, DesiredHash: testHash('1'), ReportedHash: testHash('1'), ReportedStatus: "APPLIED", ReportedHealthy: true},
	})
	if dep.Status != DeploymentStatusCancelled {
		t.Fatalf("expected CANCELLED preserved after enrich, got %s", dep.Status)
	}
	if dep.CanResume() || dep.CanCancel() {
		t.Fatalf("cancelled deployment must not be resumable or cancellable")
	}

	// All-DISPATCHED cancellation case.
	allDispatched := Deployment{
		DeploymentID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee",
		Status:       DeploymentStatusInProgress,
		Targets: []DeploymentTarget{
			{AgentID: agentA, State: TargetStateDispatched},
		},
	}
	if got := allDispatched.ApplyCancellation(now); got != 0 {
		t.Fatalf("expected 0 queued targets cancelled, got %d", got)
	}
	if allDispatched.Status != DeploymentStatusCancelled || allDispatched.Targets[0].State != TargetStateDispatched {
		t.Fatalf("unexpected all-dispatched cancel state: %+v", allDispatched)
	}
}
