//go:build fm11fault

package mongodb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDurabilityFaultIsolationAndOneShot(t *testing.T) {
	t.Setenv("FM11_FAULTS_ENABLED", "true")
	id := "e191e0b1-3877-46d2-a2b9-d5c068e73a0d"
	base := filepath.Join(os.TempDir(), "fm11-unlink-"+id+"-after-commit")
	defer func() { _ = os.Remove(base + ".arm"); _ = os.Remove(base + ".reached") }()
	if err := os.WriteFile(base+".arm", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := durabilityFault(context.Background(), "normal_database", id, "unlink", "after-commit"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(base + ".arm"); err != nil {
		t.Fatal("non-isolated database consumed marker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := durabilityFault(ctx, "ar_imms_fleet_durability_test", id, "unlink", "after-commit"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected bounded cancellation, got %v", err)
	}
	if _, err := os.Stat(base + ".reached"); err != nil {
		t.Fatal("barrier was not reached")
	}
	if err := durabilityFault(context.Background(), "ar_imms_fleet_durability_test", id, "unlink", "after-commit"); err != nil {
		t.Fatal("consumed arm must not fire again")
	}
}
