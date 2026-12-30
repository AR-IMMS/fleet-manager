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
	if report.MeasuredSubsWithoutNATS != 0 {
		t.Fatalf("expected 0 subs without NATS conn, got %d", report.MeasuredSubsWithoutNATS)
	}
	if report.ExpectedShardedSubsPerRep != 1 {
		t.Fatalf("expected 1 sharded sub per replica, got %d", report.ExpectedShardedSubsPerRep)
	}
	if report.ExpectedLegacySubsPerRep != 100 {
		t.Fatalf("expected 100 legacy subs per replica, got %d", report.ExpectedLegacySubsPerRep)
	}
}
