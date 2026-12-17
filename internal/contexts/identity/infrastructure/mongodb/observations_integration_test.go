//go:build integration

package mongodb

import (
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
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

func TestLoadAgentRuntimesBatchesAndExcludesInactive(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	activeID1, _ := domain.ParseAgentID("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5")
	activeID2, _ := domain.ParseAgentID("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e6")
	revokedID, _ := domain.ParseAgentID("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e7")
	missingID, _ := domain.ParseAgentID("bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e8")

	enrActive1 := "85af335b-c08d-434e-b585-d979bccd0715"
	enrActive2 := "85af335b-c08d-434e-b585-d979bccd0716"
	enrRevoked := "85af335b-c08d-434e-b585-d979bccd0717"
	now := time.Now().UTC().Truncate(time.Millisecond)

	if _, err := db.Collection(enrollmentsCollectionName).InsertMany(ctx, []any{
		bson.M{"_id": enrActive1, "agent_id": activeID1.String(), "invitation_id": "inv-1", "node_id": "node-1", "status": string(domain.EnrollmentActive), "enrolled_at": now},
		bson.M{"_id": enrActive2, "agent_id": activeID2.String(), "invitation_id": "inv-2", "node_id": "node-2", "status": string(domain.EnrollmentActive), "enrolled_at": now},
		bson.M{"_id": enrRevoked, "agent_id": revokedID.String(), "invitation_id": "inv-3", "node_id": "node-3", "status": string(domain.EnrollmentRevoked), "enrolled_at": now, "revoked_at": now},
	}); err != nil {
		t.Fatal(err)
	}

	store := NewMongoObservationStore(db)
	if ok, err := store.SaveObservation(ctx, activeID1, enrActive1, 1, domain.Observation{
		Description:   domain.Description{Hostname: "host-1", OS: "linux"},
		DescriptionAt: now,
		ReceivedAt:    now,
	}); err != nil || !ok {
		t.Fatalf("SaveObservation(active1): ok=%v err=%v", ok, err)
	}
	if ok, err := store.SaveObservation(ctx, revokedID, enrRevoked, 1, domain.Observation{
		Description:   domain.Description{Hostname: "host-revoked", OS: "linux"},
		DescriptionAt: now,
		ReceivedAt:    now,
	}); err != nil || !ok {
		t.Fatalf("SaveObservation(revoked): ok=%v err=%v", ok, err)
	}

	got, err := store.LoadAgentRuntimes(ctx, []domain.AgentID{activeID1, activeID1, activeID2, revokedID, missingID})
	if err != nil {
		t.Fatalf("LoadAgentRuntimes() error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2 (active1 + active2)", len(got))
	}
	if snap1, ok := got[activeID1]; !ok || !snap1.Active || snap1.EnrollmentID != enrActive1 || snap1.Observation.Description.Hostname != "host-1" {
		t.Fatalf("unexpected snap1: %+v ok=%v", snap1, ok)
	}
	if snap2, ok := got[activeID2]; !ok || !snap2.Active || snap2.EnrollmentID != enrActive2 || !snap2.LastSeenAt.IsZero() {
		t.Fatalf("unexpected snap2 (no observation yet): %+v ok=%v", snap2, ok)
	}
	if _, ok := got[revokedID]; ok {
		t.Fatal("revoked agent should not appear in LoadAgentRuntimes")
	}
}
