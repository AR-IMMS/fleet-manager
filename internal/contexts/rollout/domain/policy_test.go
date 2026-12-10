package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestPolicyMatchingAndConflictFailSafe(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	p1, err := domain.NewPolicy("11111111-1111-4111-8111-111111111111", "prod-linux", map[string]string{"os": "linux", "env": "prod"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1", true, "admin-1", now)
	if err != nil {
		t.Fatal(err)
	}
	p2Same, _ := domain.NewPolicy("22222222-2222-4222-8222-222222222222", "prod-role", map[string]string{"env": "prod", "role": "edge"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1", true, "admin-1", now)
	p3Diff, _ := domain.NewPolicy("33333333-3333-4333-8333-333333333333", "prod-alt", map[string]string{"env": "prod"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2", true, "admin-1", now)

	labels := domain.AgentLabels{
		AgentID:  "99999999-9999-4999-8999-999999999999",
		OS:       "linux",
		Env:      "prod",
		HostTags: map[string]string{"role": "edge"},
	}

	// Same DesiredRevisionID converges cleanly.
	evalSame := domain.EvaluateAgentPolicies(labels, []domain.Policy{p1, p2Same})
	if evalSame.Kind != domain.PolicyEvalMatched || evalSame.RevisionID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1" {
		t.Fatalf("expected MATCHED on shared revision, got %+v", evalSame)
	}

	// Distinct DesiredRevisionIDs fail safe to CONFLICT.
	evalConflict := domain.EvaluateAgentPolicies(labels, []domain.Policy{p1, p3Diff})
	if evalConflict.Kind != domain.PolicyEvalConflict || len(evalConflict.DistinctRevs) != 2 {
		t.Fatalf("expected CONFLICT on diverging policies, got %+v", evalConflict)
	}
}

func TestDriftDetectionAndCircuitBreaker(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	a := domain.Assignment{
		AgentID:       "99999999-9999-4999-8999-999999999999",
		ManagedBy:     domain.ManagedByPolicy,
		DesiredHash:   strings.Repeat("a", 64),
		EffectiveHash: strings.Repeat("e", 64),
		State:         domain.AssignmentStateEffective,
	}

	if a.DetectDrift(strings.Repeat("e", 64), strings.Repeat("a", 64), true) {
		t.Fatal("matching hashes must not report drift")
	}
	if !a.DetectDrift(strings.Repeat("f", 64), strings.Repeat("a", 64), true) {
		t.Fatal("expected drift when effective_hash diverges")
	}
	if !a.DetectDrift("", strings.Repeat("b", 64), true) {
		t.Fatal("expected drift when reported_hash diverges")
	}

	// 3 consecutive drift failures -> DRIFT_RECONCILE_HALTED.
	a.RecordDriftFailure(3, "collector rejected #1", now)
	if a.State != domain.AssignmentStateFailed || a.DriftFailures != 1 {
		t.Fatalf("unexpected state after failure 1: %+v", a)
	}
	a.RecordDriftFailure(3, "collector rejected #2", now.Add(time.Second))
	if a.State != domain.AssignmentStateFailed || a.DriftFailures != 2 {
		t.Fatalf("unexpected state after failure 2: %+v", a)
	}
	a.RecordDriftFailure(3, "collector rejected #3", now.Add(2*time.Second))
	if a.State != domain.AssignmentStateDriftReconcileHalted || a.DriftFailures != 3 || !strings.HasPrefix(a.LastError, "DRIFT_RECONCILE_HALTED:") {
		t.Fatalf("expected DRIFT_RECONCILE_HALTED after 3 failures, got %+v", a)
	}
}

func TestBatch7BranchErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		err     error
		wantTag string
	}{
		{domain.ErrPolicyPriorityAndMerge(), "BRANCH[G07-P01-PolicyPriorityAndMergeEngine]"},
		{domain.ErrComplexCELSelector(), "BRANCH[G07-P01-ComplexCELSelector]"},
		{domain.ErrCustomRemediationScripts(), "BRANCH[G07-P02-CustomRemediationScripts]"},
	}
	for _, tc := range cases {
		if !errors.Is(tc.err, brancherr.ErrBranchDeferred) {
			t.Fatalf("expected ErrBranchDeferred for %s", tc.wantTag)
		}
		var be *brancherr.BranchError
		if !errors.As(tc.err, &be) || be.Tag != tc.wantTag {
			t.Fatalf("unexpected branch error: %+v", tc.err)
		}
	}
}
