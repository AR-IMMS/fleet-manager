//go:build integration

package mongodb

import (
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMongoCredentialStoreRotateOTLPCredential(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema failed: %v", err)
	}
	store, err := NewMongoCredentialStore(db)
	if err != nil {
		t.Fatalf("NewMongoCredentialStore failed: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	store.clock = func() time.Time { return now }

	agentUUID := "bfbfe8c8-2bf5-4b77-86b0-29071c9ca1e5"
	agentID, _ := domain.ParseAgentID(agentUUID)
	enrollmentID := "enroll-rotate-1"
	if _, err := db.Collection(agentsCollectionName).InsertOne(ctx, bson.M{"_id": agentUUID, "registered_at": now}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection(enrollmentsCollectionName).InsertOne(ctx, bson.M{
		"_id": enrollmentID, "agent_id": agentUUID, "invitation_id": "inv-rotate-1", "node_id": "node-rotate-1", "status": "ACTIVE", "enrolled_at": now,
	}); err != nil {
		t.Fatal(err)
	}
	oldToken := "old-otlp-token-01234567890123456789012345"
	oldExp := now.Add(24 * time.Hour)
	if err := store.insertEnrollmentCredential(ctx, enrollmentID, agentID, "otlp-old", oldToken, domain.ScopeOTLPWrite, now, &oldExp); err != nil {
		t.Fatal(err)
	}

	newToken := "new-otlp-token-01234567890123456789012345"
	newExp := now.Add(90 * 24 * time.Hour)
	if err := store.RotateOTLPCredential(ctx, agentID, enrollmentID, "otlp-new", newToken, now.Add(time.Minute), newExp); err != nil {
		t.Fatalf("RotateOTLPCredential failed: %v", err)
	}

	if _, err := store.VerifyOTLP(ctx, oldToken); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("expected old OTLP token to be rejected after rotation, got %v", err)
	}
	got, err := store.VerifyOTLP(ctx, newToken)
	if err != nil || got.CredentialID != "otlp-new" || got.AgentID != agentUUID || got.NodeID != "node-rotate-1" {
		t.Fatalf("VerifyOTLP(newToken) failed: got=%+v err=%v", got, err)
	}
}
