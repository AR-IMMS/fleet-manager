//go:build fm11fault

package mongodb

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var durabilityOperationID = regexp.MustCompile(`^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{64})$`)

// durabilityFault is a test-build-only one-shot barrier at a real persistence
// boundary. The runner arms an operation-specific marker via isolated Docker exec.
// Rename consumes the arm before waiting, so a crash/restart cannot re-arm it.
// Never expose the filesystem control over HTTP or Restate.
func durabilityFault(ctx context.Context, database, operationID, kind, point string) error {
	if database != "ar_imms_fleet_durability_test" || os.Getenv("FM11_FAULTS_ENABLED") != "true" || !durabilityOperationID.MatchString(operationID) {
		return nil
	}
	if kind == "outbox" {
		if point != "after-claim" && point != "before-ack" {
			return errors.New("invalid outbox durability fault point")
		}
	} else {
		if kind != "close" && kind != "unlink" && kind != "complete" {
			return errors.New("invalid durability fault kind")
		}
		if point != "before-transaction" && point != "before-commit" && point != "after-commit" {
			return errors.New("invalid durability fault point")
		}
	}
	base := filepath.Join(os.TempDir(), "fm11-"+kind+"-"+operationID+"-"+point)
	if err := os.Rename(base+".arm", base+".reached"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return errors.New("durability fault marker failed")
	}
	defer func() { _ = os.WriteFile(base+".released", nil, 0600) }()
	_, _ = fmt.Fprintf(os.Stderr, "FM11 barrier reached: %s %s %s\n", kind, operationID, point)
	// The timeout fails the step rather than returning success; the runner must
	// observe the marker and kill the process before it expires.
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("durability fault barrier expired")
	}
}

// durabilityOutboxFault hashes the non-secret event identity to a safe marker name.
// The production build compiles this helper to a no-op.
func durabilityOutboxFault(ctx context.Context, database, eventID, point string) error {
	return durabilityFault(ctx, database, fmt.Sprintf("%x", sha256.Sum256([]byte(eventID))), "outbox", point)
}
