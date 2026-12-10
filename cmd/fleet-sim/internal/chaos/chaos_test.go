package chaos

import (
	"math/rand"
	"testing"
	"time"
)

func TestConfigValidationAndHelpers(t *testing.T) {
	if err := (Config{FailRate: -0.1}).Validate(); err == nil {
		t.Fatal("expected error for negative fail-rate")
	}
	if err := (Config{OfflineRate: 1.5}).Validate(); err == nil {
		t.Fatal("expected error for >1 offline-rate")
	}
	if err := (Config{DriftInterval: -time.Second}).Validate(); err == nil {
		t.Fatal("expected error for negative drift-interval")
	}
	if err := (Config{FailRate: 0.1, OfflineRate: 0.2, DriftInterval: time.Minute}).Validate(); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}

	rng := rand.New(rand.NewSource(1))
	if !(Config{FailRate: 1.0}).ShouldFailApply(rng) {
		t.Fatal("fail-rate 1.0 must always fail")
	}
	if (Config{FailRate: 0.0}).ShouldFailApply(rng) {
		t.Fatal("fail-rate 0.0 must never fail")
	}

	off := Config{OfflineRate: 0.2}
	eligible := 0
	for i := range 10 {
		if off.IsOfflineEligible(i, 10) {
			eligible++
		}
	}
	if eligible != 2 {
		t.Fatalf("eligible offline nodes = %d, want 2", eligible)
	}
}
