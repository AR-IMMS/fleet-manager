package main

import "testing"

func TestRunLocalBenchZeroErrorsAndShardedSubCount(t *testing.T) {
	report, err := runLocalBench(300, 3, 16)
	if err != nil {
		t.Fatalf("runLocalBench failed: %v", err)
	}
	if report.Errors != 0 {
		t.Fatalf("expected 0 errors, got %d", report.Errors)
	}
	if report.NATSSubsPerReplicaSharded != 1 {
		t.Fatalf("expected 1 sharded sub per replica, got %d", report.NATSSubsPerReplicaSharded)
	}
	if report.NATSSubsPerReplicaLegacy != 100 {
		t.Fatalf("expected 100 legacy subs per replica, got %d", report.NATSSubsPerReplicaLegacy)
	}
}
