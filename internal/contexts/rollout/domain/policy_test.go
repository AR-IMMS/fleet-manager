package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestResolveWinningPolicyDeterministicTieBreaking(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	broad, _ := domain.NewPolicy("11111111-1111-4111-8111-111111111111", "prod-broad", map[string]string{"env": "prod"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1", true, "admin-1", now.Add(time.Hour))
	specificOlder, _ := domain.NewPolicy("33333333-3333-4333-8333-333333333333", "prod-linux-old", map[string]string{"os": "linux", "env": "prod"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2", true, "admin-1", now)
	specificNewer, _ := domain.NewPolicy("22222222-2222-4222-8222-222222222222", "prod-role-new", map[string]string{"env": "prod", "role": "edge"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3", true, "admin-1", now.Add(30*time.Minute))
	sameSpecSameTimeA, _ := domain.NewPolicy("00000000-0000-4000-8000-000000000001", "tie-a", map[string]string{"env": "prod", "tier": "1"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa4", true, "admin-1", now)
	sameSpecSameTimeB, _ := domain.NewPolicy("00000000-0000-4000-8000-000000000002", "tie-b", map[string]string{"env": "prod", "tier": "1"}, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa5", true, "admin-1", now)

	labels := domain.AgentLabels{
		AgentID:  "99999999-9999-4999-8999-999999999999",
		OS:       "linux",
		Env:      "prod",
		HostTags: map[string]string{"role": "edge", "tier": "1"},
	}

	// 1. Specificity beats newer UpdatedAt (2 selector keys > 1 selector key).
	res1 := domain.ResolveWinningPolicy(labels, []domain.Policy{broad, specificOlder})
	if !res1.Matched || res1.WinningPolicy.PolicyID != specificOlder.PolicyID {
		t.Fatalf("expected more specific policy to win, got %+v", res1)
	}

	// 2. Same specificity -> newer UpdatedAt wins.
	res2 := domain.ResolveWinningPolicy(labels, []domain.Policy{specificOlder, specificNewer})
	if !res2.Matched || res2.WinningPolicy.PolicyID != specificNewer.PolicyID {
		t.Fatalf("expected newer UpdatedAt to win on equal specificity, got %+v", res2)
	}

	// 3. Same specificity & same UpdatedAt -> smaller PolicyID wins.
	res3 := domain.ResolveWinningPolicy(labels, []domain.Policy{sameSpecSameTimeB, sameSpecSameTimeA})
	if !res3.Matched || res3.WinningPolicy.PolicyID != sameSpecSameTimeA.PolicyID {
		t.Fatalf("expected smaller PolicyID to break tie, got %+v", res3)
	}
}

func TestDriftDetection(t *testing.T) {
	t.Parallel()

	a := domain.Assignment{
		AgentID:         "99999999-9999-4999-8999-999999999999",
		ManagedBy:       domain.ManagedByPolicy,
		DesiredHash:     strings.Repeat("a", 64),
		ReportedHash:    strings.Repeat("a", 64),
		EffectiveHash:   strings.Repeat("e", 64),
		ReportedStatus:  "APPLIED",
		ReportedHealthy: true,
		State:           domain.AssignmentStateConverged,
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
