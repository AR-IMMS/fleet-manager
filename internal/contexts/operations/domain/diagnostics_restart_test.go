package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestBoundAndRedactLogs(t *testing.T) {
	t.Parallel()

	raw := make([]string, 0, 230)
	for i := 0; i < 230; i++ {
		raw = append(raw, "line authorization=Bearer super-secret-jwt-val password=my-db-pass https://user:urlpass@example.com/v1")
	}

	out, truncated := domain.BoundAndRedactLogs(raw, 200)
	if !truncated {
		t.Fatal("expected truncated=true for >200 lines")
	}
	if len(out) != 200 {
		t.Fatalf("expected 200 bounded lines, got %d", len(out))
	}
	for _, line := range out {
		for _, leaked := range []string{"super-secret-jwt-val", "my-db-pass", "urlpass"} {
			if strings.Contains(line, leaked) {
				t.Fatalf("secret %q survived Layer 2 redaction: %s", leaked, line)
			}
		}
	}
}

func TestRestartOperationVerifyProofAndTimeout(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	op := domain.RestartOperation{
		OperationID:               "op-1",
		AgentID:                   "agent-1",
		Status:                    domain.RestartStatusPending,
		PreviousStartTimeUnixNano: 1000,
		RequestedAt:               now,
		VerifyDeadline:            now.Add(10 * time.Second),
	}

	// Same StartTimeUnixNano does NOT prove restart.
	if op.EvaluateHealthReport(true, 1000, now.Add(2*time.Second)) {
		t.Fatal("same start time must not complete verification")
	}
	if op.Status != domain.RestartStatusPending {
		t.Fatalf("expected PENDING, got %s", op.Status)
	}

	// Different StartTimeUnixNano but unhealthy does NOT verify healthy.
	if op.EvaluateHealthReport(false, 2000, now.Add(3*time.Second)) {
		t.Fatal("unhealthy collector must not verify healthy")
	}

	// Different StartTimeUnixNano + Healthy=true -> VERIFIED_HEALTHY.
	if !op.EvaluateHealthReport(true, 2000, now.Add(4*time.Second)) {
		t.Fatal("expected transition on new healthy start time")
	}
	if op.Status != domain.RestartStatusVerifiedHealthy || op.NewStartTimeUnixNano != 2000 {
		t.Fatalf("unexpected operation state: %+v", op)
	}

	// Timeout transitions PENDING -> FAILED.
	opTimeout := domain.RestartOperation{
		OperationID:               "op-2",
		Status:                    domain.RestartStatusPending,
		PreviousStartTimeUnixNano: 1000,
		VerifyDeadline:            now.Add(5 * time.Second),
	}
	if !opTimeout.EvaluateHealthReport(true, 1000, now.Add(6*time.Second)) || opTimeout.Status != domain.RestartStatusFailed {
		t.Fatalf("expected FAILED after deadline, got %+v", opTimeout)
	}
}

func TestBatch6BranchErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		err     error
		wantTag string
	}{
		{domain.ErrFullAgentLogStreaming(), "BRANCH[G06-P01-FullAgentLogStreaming]"},
		{domain.ErrRemoteShellAndPprof(), "BRANCH[G06-P01-RemoteShellAndPprof]"},
		{domain.ErrHostOSReboot(), "BRANCH[G06-P02-HostOSReboot]"},
		{domain.ErrRemoteBinaryPackageUpgrade(), "BRANCH[G06-P02-RemoteBinaryPackageUpgrade]"},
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
