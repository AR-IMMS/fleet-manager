package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	testAgentUUID  = "11111111-1111-4111-8111-111111111111"
	testRev1UUID   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	testRev2UUID   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	testRev3UUID   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	testEnrollID   = "enroll-1"
	testEffHashHex = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

func testHash(ch byte) string {
	return strings.Repeat(string(ch), 64)
}

func TestApplyStatusReportIgnoresStaleHashAndDerives3States(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	hash1 := testHash('1')
	hash2 := testHash('2')

	a, err := PrepareAssign(nil, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev2UUID, SHA256: hash2}, ManagedByManual, "actor-1", "actor-1", now)
	if err != nil {
		t.Fatalf("PrepareAssign failed: %v", err)
	}
	if a.State != AssignmentStatePending {
		t.Fatalf("expected PENDING, got %s", a.State)
	}

	// Stale report carrying old hash1 must be ignored without mutating state.
	if changed := a.ApplyStatusReport(StatusReport{
		EnrollmentID:           testEnrollID,
		HasRemoteConfigStatus:  true,
		ReportedHashHex:        hash1,
		Status:                 "FAILED",
		ErrorMessage:           "old failure",
		EffectiveConfigPresent: true,
		EffectiveConfigHashHex: testEffHashHex,
		CurrentHealthy:         true,
		ReportedAt:             now.Add(2 * time.Second),
	}); changed || a.State != AssignmentStatePending || a.LastError != "" {
		t.Fatalf("stale report mutated assignment: changed=%v state=%s err=%q", changed, a.State, a.LastError)
	}

	// Message N: RemoteConfigStatus=APPLIED without Healthy yet -> stays PENDING.
	if changed := a.ApplyStatusReport(StatusReport{
		EnrollmentID:          testEnrollID,
		HasRemoteConfigStatus: true,
		ReportedHashHex:       hash2,
		Status:                "APPLIED",
		ReportedAt:            now.Add(3 * time.Second),
	}); !changed || a.State != AssignmentStatePending || a.ReportedStatus != "APPLIED" {
		t.Fatalf("expected PENDING until healthy, got changed=%v state=%s", changed, a.State)
	}

	// Message N+1: EffectiveConfig arrives while Healthy is still false -> stays PENDING.
	if changed := a.ApplyStatusReport(StatusReport{
		EnrollmentID:           testEnrollID,
		HasRemoteConfigStatus:  false,
		EffectiveConfigPresent: true,
		EffectiveConfigHashHex: testEffHashHex,
		CurrentHealthy:         false,
		ReportedAt:             now.Add(4 * time.Second),
	}); !changed || a.State != AssignmentStatePending || a.EffectiveHash != testEffHashHex {
		t.Fatalf("expected PENDING with recorded EffectiveHash, got changed=%v state=%s eff=%q", changed, a.State, a.EffectiveHash)
	}

	// Message N+2: Healthy=true arrives without repeating RemoteConfigStatus -> CONVERGED!
	if changed := a.ApplyStatusReport(StatusReport{
		EnrollmentID:   testEnrollID,
		CurrentHealthy: true,
		ReportedAt:     now.Add(5 * time.Second),
	}); !changed || a.State != AssignmentStateConverged || a.EffectiveAt.IsZero() {
		t.Fatalf("expected promotion to CONVERGED on Message N+2, got changed=%v state=%s", changed, a.State)
	}
}

func TestApplyStatusReportSupervisorOrderApplyingEffectiveHealthApplied(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	h1 := testHash('1')
	a, err := PrepareAssign(nil, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev1UUID, SHA256: h1}, ManagedByManual, "actor", "actor", now)
	if err != nil {
		t.Fatal(err)
	}
	a.ApplyStatusReport(StatusReport{EnrollmentID: testEnrollID, HasRemoteConfigStatus: true, ReportedHashHex: h1, Status: "APPLYING", ReportedAt: now})
	a.ApplyStatusReport(StatusReport{EnrollmentID: testEnrollID, EffectiveConfigPresent: true, EffectiveConfigHashHex: testEffHashHex, ReportedAt: now.Add(time.Second)})
	a.ApplyStatusReport(StatusReport{EnrollmentID: testEnrollID, CurrentHealthy: true, ReportedAt: now.Add(2 * time.Second)})
	if changed := a.ApplyStatusReport(StatusReport{EnrollmentID: testEnrollID, HasRemoteConfigStatus: true, ReportedHashHex: h1, Status: "APPLIED", CurrentHealthy: true, ReportedAt: now.Add(3 * time.Second)}); !changed || a.State != AssignmentStateConverged || a.EffectiveHash != testEffHashHex {
		t.Fatalf("expected CONVERGED when APPLIED arrives after APPLYING->EffectiveConfig->Healthy, got changed=%v state=%s eff=%q", changed, a.State, a.EffectiveHash)
	}
}

func TestFailedRevisionDoesNotOverwritePreviousRevisionID(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	hash1, hash2, hash3 := testHash('1'), testHash('2'), testHash('3')

	a1, err := PrepareAssign(nil, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev1UUID, SHA256: hash1}, ManagedByManual, "actor", "actor", now)
	if err != nil {
		t.Fatal(err)
	}
	a1.ApplyStatusReport(StatusReport{
		EnrollmentID:           testEnrollID,
		HasRemoteConfigStatus:  true,
		ReportedHashHex:        hash1,
		Status:                 "APPLIED",
		EffectiveConfigPresent: true,
		EffectiveConfigHashHex: testEffHashHex,
		CurrentHealthy:         true,
		ReportedAt:             now.Add(time.Second),
	})
	if a1.State != AssignmentStateConverged {
		t.Fatalf("expected v1 CONVERGED, got %s", a1.State)
	}

	// v2 assigned -> PreviousRevisionID becomes v1.
	a2, err := PrepareAssign(&a1, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev2UUID, SHA256: hash2}, ManagedByManual, "actor", "actor", now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if a2.PreviousRevisionID != testRev1UUID || a2.EffectiveHash != "" {
		t.Fatalf("unexpected v2 initial state: %+v", a2)
	}
	a2.ApplyStatusReport(StatusReport{
		EnrollmentID:          testEnrollID,
		HasRemoteConfigStatus: true,
		ReportedHashHex:       hash2,
		Status:                "FAILED",
		ErrorMessage:          "invalid bind address",
		ReportedAt:            now.Add(3 * time.Second),
	})
	if a2.State != AssignmentStateError {
		t.Fatalf("expected ERROR, got %s", a2.State)
	}

	// Re-assign / rollback after failed v2 must keep PreviousRevisionID = v1.
	a3, err := PrepareAssign(&a2, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev3UUID, SHA256: hash3}, ManagedByManual, "actor", "actor", now.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if a3.PreviousRevisionID != testRev1UUID || a3.State != AssignmentStatePending {
		t.Fatalf("failed revision v2 overwrote PreviousRevisionID or stayed ERROR: %+v", a3)
	}
}

func TestManualOwnershipPrecedenceAndNonLinuxBranchError(t *testing.T) {
	now := time.Now().UTC()
	existing := Assignment{
		AgentID:           testAgentUUID,
		EnrollmentID:      testEnrollID,
		ManagedBy:         ManagedByManual,
		DesiredRevisionID: testRev1UUID,
		DesiredHash:       testHash('1'),
		ReportedHash:      testHash('1'),
		ReportedStatus:    "APPLIED",
		ReportedHealthy:   true,
		State:             AssignmentStateConverged,
	}
	if _, err := PrepareAssign(&existing, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev2UUID, SHA256: testHash('2')}, ManagedByPolicy, "pol-1", "system", now); !errors.Is(err, ErrOwnedByManual) {
		t.Fatalf("expected ErrOwnedByManual for POLICY, got %v", err)
	}
	if _, err := PrepareAssignWithOverride(&existing, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev2UUID, SHA256: testHash('2')}, ManagedByManual, "dep-1", "system", false, now); !errors.Is(err, ErrOwnedByManual) {
		t.Fatalf("expected MANUAL without forceOverride to fail ErrOwnedByManual, got %v", err)
	}
	overridden, err := PrepareAssignWithOverride(&existing, testAgentUUID, testEnrollID, RevisionTarget{RevisionID: testRev2UUID, SHA256: testHash('2')}, ManagedByManual, "dep-1", "system", true, now)
	if err != nil {
		t.Fatalf("expected MANUAL with forceOverride=true to succeed, got %v", err)
	}
	if overridden.ManagedBy != ManagedByManual || overridden.OwnerID != "dep-1" || overridden.PreviousRevisionID != testRev1UUID {
		t.Fatalf("unexpected overridden assignment: %+v", overridden)
	}
	if changed, err := existing.ReleaseManual("admin-1", now); err != nil || !changed || existing.ManagedBy != ManagedByPolicy {
		t.Fatalf("expected ReleaseManual to unlock, got changed=%v err=%v managedBy=%s", changed, err, existing.ManagedBy)
	}
	if err := ErrNonLinuxRemoteConfig("windows"); !errors.Is(err, ErrIncompatibleRuntime) {
		t.Fatalf("expected ErrNonLinuxRemoteConfig to wrap ErrIncompatibleRuntime, got %v", err)
	}
}
