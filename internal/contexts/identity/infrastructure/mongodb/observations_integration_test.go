//go:build integration

package mongodb

import (
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"testing"
	"time"
)

func TestLatestObservationPersistsAndIsGenerationScoped(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	id, _ := domain.ParseAgentID("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5")
	generation := "85af335b-c08d-434e-b585-d979bccd0715"
	now := time.Now().UTC().Truncate(time.Millisecond)
	store := NewMongoObservationStore(db)
	applied, err := store.SaveObservation(ctx, id, generation, 2, domain.Observation{Description: domain.Description{Hostname: "newer"}, DescriptionAt: now, ReceivedAt: now, Sequence: 999})
	if err != nil || !applied {
		t.Fatal(err)
	}
	applied, err = store.SaveObservation(ctx, id, generation, 1, domain.Observation{Description: domain.Description{Hostname: "older"}, DescriptionAt: now.Add(-time.Second), ReceivedAt: now.Add(-time.Second)})
	if err != nil || applied {
		t.Fatalf("older generation was accepted: applied=%t err=%v", applied, err)
	}
	read := NewMongoObservationStore(db)
	got, storedGeneration, found, err := read.LoadObservation(ctx, id, generation)
	if err != nil || !found || storedGeneration != 2 || got.Description.Hostname != "newer" || !got.ReceivedAt.Equal(now) || got.Sequence != 0 {
		t.Fatalf("unexpected persisted evidence: %+v %t %v", got, found, err)
	}
	_, _, found, err = read.LoadObservation(ctx, id, "48da4809-5cbe-42a4-8293-e788bf5a1c09")
	if err != nil || found {
		t.Fatal("cross-generation leak")
	}
}
