//go:build fm11fault

package mongodb

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDurabilityFaultIsolationAndOneShot(t *testing.T) {
	t.Setenv("FM11_FAULTS_ENABLED", "true")
	id := "e191e0b1-3877-46d2-a2b9-d5c068e73a0d"
	base := filepath.Join(os.TempDir(), "fm11-unlink-"+id+"-after-commit")
	defer func() {
		_ = os.Remove(base + ".arm")
		_ = os.Remove(base + ".reached")
		_ = os.Remove(base + ".released")
	}()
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

func TestDurabilityFaultOperationIdentity(t *testing.T) {
	for _, id := range []string{"e191e0b1-3877-46d2-a2b9-d5c068e73a0d", strings.Repeat("a", 64)} {
		if !durabilityOperationID.MatchString(id) {
			t.Fatal("valid operation identity rejected")
		}
	}
	for _, id := range []string{"../invalid", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("G", 64)} {
		if durabilityOperationID.MatchString(id) {
			t.Fatal("invalid operation identity accepted")
		}
	}
}

func TestDurabilityOutboxFaultOneShot(t *testing.T) {
	t.Setenv("FM11_FAULTS_ENABLED", "true")
	eventID := "enrollment:test-outbox-identity"
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(eventID)))
	for _, point := range []string{"after-claim", "before-ack"} {
		t.Run(point, func(t *testing.T) {
			base := filepath.Join(os.TempDir(), "fm11-outbox-"+id+"-"+point)
			defer func() {
				_ = os.Remove(base + ".arm")
				_ = os.Remove(base + ".reached")
				_ = os.Remove(base + ".released")
			}()
			if err := os.WriteFile(base+".arm", nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := durabilityOutboxFault(context.Background(), "normal_database", eventID, point); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(base + ".arm"); err != nil {
				t.Fatal("non-test database consumed arm")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if err := durabilityOutboxFault(ctx, "ar_imms_fleet_durability_test", eventID, point); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected bounded cancellation: %v", err)
			}
			if _, err := os.Stat(base + ".reached"); err != nil {
				t.Fatal("barrier not reached")
			}
			if err := durabilityOutboxFault(context.Background(), "ar_imms_fleet_durability_test", eventID, point); err != nil {
				t.Fatal("consumed arm fired again")
			}
		})
	}
}
