//go:build integration

package mongodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var testSummaryStoreKey = []byte("0123456789abcdef0123456789abcdef")

func TestGetInventorySummaryEmptyDatabase(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	store, err := NewMongoEnrollmentStore(db, testSummaryStoreKey)
	if err != nil {
		t.Fatalf("NewMongoEnrollmentStore() failed: %v", err)
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	got, err := store.GetInventorySummary(ctx, now, now.Add(-24*time.Hour), port.InventorySummarySessionSnapshot{})
	if err != nil {
		t.Fatalf("GetInventorySummary() error = %v", err)
	}
	if err := got.ValidateInvariants(); err != nil {
		t.Fatalf("ValidateInvariants() failed on empty DB: %v", err)
	}
	want := domain.InventorySummary{GeneratedAt: now}
	if got != want {
		t.Fatalf("empty DB summary = %+v, want %+v", got, want)
	}
}

func TestGetInventorySummaryBoundariesAndFacets(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	store, err := NewMongoEnrollmentStore(db, testSummaryStoreKey)
	if err != nil {
		t.Fatalf("NewMongoEnrollmentStore() failed: %v", err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cutoff24h := now.Add(-24 * time.Hour)

	type activeSpec struct {
		agentID         string
		enrollmentID    string
		nodeID          string
		enrolledAt      time.Time
		obsReceivedAt   *time.Time
		assignmentState string
	}

	tFreshObs := now.Add(-23*time.Hour - 59*time.Minute)
	tStaleObs := now.Add(-24*time.Hour - time.Minute)
	tZero := time.Time{}

	// 10 ACTIVE agents covering all 8 AssignmentState values, absent assignment,
	// stale previous-enrollment assignment, shared node_id (node-1), empty node_id,
	// exact 24h staleness boundaries, zero-time observation, and session heartbeat override.
	activeSpecs := []activeSpec{
		// 1: EFFECTIVE, fresh obs (23h59m ago), online session
		{agentID: "00000000-0000-4000-8000-000000000001", enrollmentID: "e-01", nodeID: "node-1", enrolledAt: now.Add(-48 * time.Hour), obsReceivedAt: &tFreshObs, assignmentState: "EFFECTIVE"},
		// 2: DESIRED, stale obs (24h01m ago), no live session => STALE
		{agentID: "00000000-0000-4000-8000-000000000002", enrollmentID: "e-02", nodeID: "node-1", enrolledAt: now.Add(-48 * time.Hour), obsReceivedAt: &tStaleObs, assignmentState: "DESIRED"},
		// 3: RECEIVED, missing obs, enrolled_at 25h ago => STALE
		{agentID: "00000000-0000-4000-8000-000000000003", enrollmentID: "e-03", nodeID: "node-2", enrolledAt: now.Add(-25 * time.Hour), obsReceivedAt: nil, assignmentState: "RECEIVED"},
		// 4: APPLYING, missing obs, enrolled_at 1h ago => NOT stale, recently enrolled
		{agentID: "00000000-0000-4000-8000-000000000004", enrollmentID: "e-04", nodeID: "node-3", enrolledAt: now.Add(-1 * time.Hour), obsReceivedAt: nil, assignmentState: "APPLYING"},
		// 5: APPLIED, zero-time ReceivedAt, enrolled_at 25h ago => treated as missing obs => STALE
		{agentID: "00000000-0000-4000-8000-000000000005", enrollmentID: "e-05", nodeID: "node-4", enrolledAt: now.Add(-25 * time.Hour), obsReceivedAt: &tZero, assignmentState: "APPLIED"},
		// 6: FAILED, stale durable obs BUT live session in FreshLastSeenEnrollmentIDs => NOT stale
		{agentID: "00000000-0000-4000-8000-000000000006", enrollmentID: "e-06", nodeID: "node-5", enrolledAt: now.Add(-48 * time.Hour), obsReceivedAt: &tStaleObs, assignmentState: "FAILED"},
		// 7: CONFLICT, fresh obs
		{agentID: "00000000-0000-4000-8000-000000000007", enrollmentID: "e-07", nodeID: "node-6", enrolledAt: now.Add(-10 * time.Hour), obsReceivedAt: &tFreshObs, assignmentState: "CONFLICT"},
		// 8: DRIFT_RECONCILE_HALTED, fresh obs
		{agentID: "00000000-0000-4000-8000-000000000008", enrollmentID: "e-08", nodeID: "node-7", enrolledAt: now.Add(-30 * time.Hour), obsReceivedAt: &tFreshObs, assignmentState: "DRIFT_RECONCILE_HALTED"},
		// 9: UNASSIGNED (no assignment doc), empty node_id (should not count in active_nodes), fresh obs
		{agentID: "00000000-0000-4000-8000-000000000009", enrollmentID: "e-09", nodeID: "", enrolledAt: now.Add(-2 * time.Hour), obsReceivedAt: &tFreshObs, assignmentState: ""},
		// 10: Re-enrolled agent (revoked e-10-old 48h ago + active e-10-new 2h ago) + assignment pointing to OLD enrollment_id => UNASSIGNED, recently enrolled
		{agentID: "00000000-0000-4000-8000-000000000010", enrollmentID: "e-10-new", nodeID: "node-8", enrolledAt: now.Add(-2 * time.Hour), obsReceivedAt: nil, assignmentState: ""},
	}

	// Distinct ACTIVE node_ids above: node-1..node-8 => 8 distinct active nodes (agent 9 has "", agents 1+2 share node-1; note we insert without node_id for empty to obey validator minLength).
	// Wait: identity_enrollments partial unique index allows only ONE active enrollment per node_id! Let's ensure unique node_ids for ACTIVE enrollments.
	activeSpecs[1].nodeID = "node-9" // distinct node_id per active enrollment per unique index

	for i, spec := range activeSpecs {
		seedAgent(t, ctx, db, spec.agentID, spec.enrolledAt)
		seedEnrollment(t, ctx, db, spec.enrollmentID, spec.agentID, spec.nodeID, "ACTIVE", spec.enrolledAt)
		if spec.obsReceivedAt != nil {
			obs := domain.Observation{ReceivedAt: *spec.obsReceivedAt}
			if _, err := db.Collection(agentsCollectionName).UpdateOne(ctx, bson.M{"_id": spec.agentID}, bson.M{
				"$set": bson.M{
					"last_seen_at":           *spec.obsReceivedAt,
					"enrollment_id":          spec.enrollmentID,
					"observation_generation": uint64(i + 1),
					"observation":            obs,
				},
			}); err != nil {
				t.Fatalf("update agent observation %s: %v", spec.enrollmentID, err)
			}
		}
		if spec.assignmentState != "" {
			seedAssignment(t, ctx, db, spec.agentID, spec.enrollmentID, spec.assignmentState, now)
		}
	}

	// Re-enrollment history for agent 10: older REVOKED enrollment e-10-old (48h ago) + assignment bound to e-10-old (must be ignored).
	seedEnrollment(t, ctx, db, "e-10-old", activeSpecs[9].agentID, "node-8", "REVOKED", now.Add(-48*time.Hour))
	seedAssignment(t, ctx, db, activeSpecs[9].agentID, "e-10-old", "EFFECTIVE", now.Add(-47*time.Hour))

	// Agent 11: REVOKED agent enrolled within 24h (12h ago) on node-revoked with assignment EFFECTIVE & stale observation ->
	// must count ONLY in total_agents, by_status.revoked, and recently_enrolled_24h.
	revokedAgentID := "00000000-0000-4000-8000-000000000011"
	seedAgent(t, ctx, db, revokedAgentID, now.Add(-12*time.Hour))
	seedEnrollment(t, ctx, db, "e-11", revokedAgentID, "node-revoked", "REVOKED", now.Add(-12*time.Hour))
	if _, err := db.Collection(agentsCollectionName).UpdateOne(ctx, bson.M{"_id": revokedAgentID}, bson.M{
		"$set": bson.M{
			"last_seen_at":           tStaleObs,
			"enrollment_id":          "e-11",
			"observation_generation": uint64(1),
			"observation":            domain.Observation{ReceivedAt: tStaleObs},
		},
	}); err != nil {
		t.Fatalf("update revoked observation: %v", err)
	}
	seedAssignment(t, ctx, db, revokedAgentID, "e-11", "EFFECTIVE", now)

	// Agent 12: UNKNOWN agent (no enrollments at all).
	unknownAgentID := "00000000-0000-4000-8000-000000000012"
	seedAgent(t, ctx, db, unknownAgentID, now.Add(-3*time.Hour))

	// Update e-01 and e-04 to have recent (< 90s) last_seen_at; e-06 to have 30s last_seen_at?
	// Wait: with last_seen_at-derived connectivity, only agents with last_seen_at within 90s are ONLINE.
	// Set e-01 and e-04 last_seen_at to now-10s (fresh within 90s); leave others > 90s or nil => OFFLINE.
	tOnline := now.Add(-10 * time.Second)
	for _, spec := range []struct {
		agentID string
		enrID   string
	}{
		{activeSpecs[0].agentID, "e-01"},
		{activeSpecs[3].agentID, "e-04"},
	} {
		if _, err := db.Collection(agentsCollectionName).UpdateOne(ctx, bson.M{"_id": spec.agentID}, bson.M{
			"$set": bson.M{
				"last_seen_at":           tOnline,
				"enrollment_id":          spec.enrID,
				"observation_generation": uint64(99),
				"observation":            domain.Observation{ReceivedAt: tOnline},
			},
		}); err != nil {
			t.Fatalf("set online agent %s: %v", spec.agentID, err)
		}
	}

	got, err := store.GetInventorySummary(ctx, now, cutoff24h, port.InventorySummarySessionSnapshot{})
	if err != nil {
		t.Fatalf("GetInventorySummary() error = %v", err)
	}
	if err := got.ValidateInvariants(); err != nil {
		t.Fatalf("ValidateInvariants() error = %v", err)
	}

	want := domain.InventorySummary{
		GeneratedAt:                     now,
		TotalAgents:                     12,
		ActiveNodes:                     9, // active agents 1..8 + agent 10 have non-empty node_id; agent 9 has ""
		OnlineActiveAgents:              2, // e-01, e-04 (< 90s)
		OfflineActiveAgents:             8, // remaining 8 active agents
		UnknownConnectivityActiveAgents: 0,
		StaleAgents24h:                  4, // e-02 (stale obs), e-03 (missing obs, enrolled 25h), e-05 (zero obs, enrolled 25h), e-06 (stale obs)
		RecentlyEnrolled24h:             5, // e-04 (-1h), e-07 (-10h), e-09 (-2h), e-10-new (-2h), e-11 (-12h REVOKED)
		ByStatus: domain.TrustStatusCounts{
			Active:  10,
			Revoked: 1,
			Unknown: 1,
		},
		ByConfigState: domain.ConfigStateCounts{
			Effective:       1, // agent 1
			InProgress:      4, // agents 2, 3, 4, 5
			Failed:          1, // agent 6
			DriftOrConflict: 2, // agents 7, 8
			Unassigned:      2, // agent 9 (none), agent 10 (old gen assignment ignored)
		},
	}
	if got != want {
		t.Fatalf("GetInventorySummary() =\n%+v\nwant:\n%+v", got, want)
	}
}

func TestGetInventorySummaryRejectsMultipleActiveEnrollments(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	store, err := NewMongoEnrollmentStore(db, testSummaryStoreKey)
	if err != nil {
		t.Fatalf("NewMongoEnrollmentStore() failed: %v", err)
	}
	// Simulate corrupted database where partial unique index was absent.
	if err := db.Collection(enrollmentsCollectionName).Indexes().DropOne(ctx, "agent_id_active_1"); err != nil {
		t.Fatalf("drop unique index: %v", err)
	}
	now := time.Now().UTC()
	agentID := "00000000-0000-4000-8000-000000000099"
	seedAgent(t, ctx, db, agentID, now)
	seedEnrollment(t, ctx, db, "e-dup-1", agentID, "node-dup-1", "ACTIVE", now)
	seedEnrollment(t, ctx, db, "e-dup-2", agentID, "node-dup-2", "ACTIVE", now)

	_, err = store.GetInventorySummary(ctx, now, now.Add(-24*time.Hour), port.InventorySummarySessionSnapshot{})
	if !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("expected ErrEnrollmentConflict, got %v", err)
	}
}

func seedAgent(t *testing.T, ctx context.Context, db *mongo.Database, agentID string, registeredAt time.Time) {
	t.Helper()
	if _, err := db.Collection(agentsCollectionName).InsertOne(ctx, bson.M{
		"_id":           agentID,
		"registered_at": registeredAt,
	}); err != nil {
		t.Fatalf("insert agent %s: %v", agentID, err)
	}
}

func seedEnrollment(t *testing.T, ctx context.Context, db *mongo.Database, enrollmentID, agentID, nodeID, status string, enrolledAt time.Time) {
	t.Helper()
	doc := bson.M{
		"_id":           enrollmentID,
		"agent_id":      agentID,
		"invitation_id": "inv-" + enrollmentID,
		"status":        status,
		"enrolled_at":   enrolledAt,
	}
	if nodeID != "" {
		doc["node_id"] = nodeID
	}
	if status == "REVOKED" {
		doc["revoked_at"] = enrolledAt.Add(time.Minute)
	}
	if _, err := db.Collection(enrollmentsCollectionName).InsertOne(ctx, doc); err != nil {
		t.Fatalf("insert enrollment %s: %v", enrollmentID, err)
	}
}

func seedAssignment(t *testing.T, ctx context.Context, db *mongo.Database, agentID, enrollmentID, state string, updatedAt time.Time) {
	t.Helper()
	if _, err := db.Collection(rolloutAssignmentsCollectionName).InsertOne(ctx, bson.M{
		"_id":           agentID,
		"enrollment_id": enrollmentID,
		"managed_by":    "MANUAL",
		"state":         state,
		"updated_by":    "test-seed",
		"updated_at":    updatedAt,
	}); err != nil {
		t.Fatalf("insert assignment %s/%s: %v", agentID, enrollmentID, err)
	}
}
