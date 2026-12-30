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

	// 9 ACTIVE agents covering all V2 AssignmentState values (CONVERGED, PENDING, ERROR),
	// absent assignment, stale previous-enrollment assignment, empty node_id,
	// exact 24h staleness boundaries, and zero-time observation.
	activeSpecs := []activeSpec{
		// 1: CONVERGED, fresh obs (23h59m ago), online session
		{agentID: "00000000-0000-4000-8000-000000000001", enrollmentID: "e-01", nodeID: "node-1", enrolledAt: now.Add(-48 * time.Hour), obsReceivedAt: &tFreshObs, assignmentState: "CONVERGED"},
		// 2: PENDING, stale obs (24h01m ago) => STALE
		{agentID: "00000000-0000-4000-8000-000000000002", enrollmentID: "e-02", nodeID: "node-9", enrolledAt: now.Add(-48 * time.Hour), obsReceivedAt: &tStaleObs, assignmentState: "PENDING"},
		// 3: PENDING, missing obs, enrolled_at 25h ago => STALE
		{agentID: "00000000-0000-4000-8000-000000000003", enrollmentID: "e-03", nodeID: "node-2", enrolledAt: now.Add(-25 * time.Hour), obsReceivedAt: nil, assignmentState: "PENDING"},
		// 4: PENDING, missing obs, enrolled_at 1h ago => NOT stale, recently enrolled
		{agentID: "00000000-0000-4000-8000-000000000004", enrollmentID: "e-04", nodeID: "node-3", enrolledAt: now.Add(-1 * time.Hour), obsReceivedAt: nil, assignmentState: "PENDING"},
		// 5: CONVERGED, zero-time ReceivedAt, enrolled_at 25h ago => treated as missing obs => STALE
		{agentID: "00000000-0000-4000-8000-000000000005", enrollmentID: "e-05", nodeID: "node-4", enrolledAt: now.Add(-25 * time.Hour), obsReceivedAt: &tZero, assignmentState: "CONVERGED"},
		// 6: ERROR, stale durable obs => STALE
		{agentID: "00000000-0000-4000-8000-000000000006", enrollmentID: "e-06", nodeID: "node-5", enrolledAt: now.Add(-48 * time.Hour), obsReceivedAt: &tStaleObs, assignmentState: "ERROR"},
		// 7: CONVERGED, fresh obs, recently enrolled
		{agentID: "00000000-0000-4000-8000-000000000007", enrollmentID: "e-07", nodeID: "node-6", enrolledAt: now.Add(-10 * time.Hour), obsReceivedAt: &tFreshObs, assignmentState: "CONVERGED"},
		// 8: UNASSIGNED (no assignment doc), empty node_id (not counted in active_nodes), fresh obs
		{agentID: "00000000-0000-4000-8000-000000000008", enrollmentID: "e-08", nodeID: "", enrolledAt: now.Add(-2 * time.Hour), obsReceivedAt: &tFreshObs, assignmentState: ""},
		// 9: Re-enrolled agent (revoked e-09-old 48h ago + active e-09-new 2h ago) + assignment pointing to OLD enrollment_id => UNASSIGNED, recently enrolled
		{agentID: "00000000-0000-4000-8000-000000000009", enrollmentID: "e-09-new", nodeID: "node-7", enrolledAt: now.Add(-2 * time.Hour), obsReceivedAt: nil, assignmentState: ""},
	}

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

	// Re-enrollment history for agent 9: older REVOKED enrollment e-09-old (48h ago) + assignment bound to e-09-old (must be ignored).
	seedEnrollment(t, ctx, db, "e-09-old", activeSpecs[8].agentID, "node-7", "REVOKED", now.Add(-48*time.Hour))
	seedAssignment(t, ctx, db, activeSpecs[8].agentID, "e-09-old", "CONVERGED", now.Add(-47*time.Hour))

	// Agent 10: REVOKED agent enrolled within 24h (12h ago) on node-revoked with assignment CONVERGED & stale observation ->
	// must count ONLY in lifecycle.total_agents, lifecycle.by_trust_status.revoked, and lifecycle.recently_enrolled_24h.
	revokedAgentID := "00000000-0000-4000-8000-000000000010"
	seedAgent(t, ctx, db, revokedAgentID, now.Add(-12*time.Hour))
	seedEnrollment(t, ctx, db, "e-10", revokedAgentID, "node-revoked", "REVOKED", now.Add(-12*time.Hour))
	if _, err := db.Collection(agentsCollectionName).UpdateOne(ctx, bson.M{"_id": revokedAgentID}, bson.M{
		"$set": bson.M{
			"last_seen_at":           tStaleObs,
			"enrollment_id":          "e-10",
			"observation_generation": uint64(1),
			"observation":            domain.Observation{ReceivedAt: tStaleObs},
		},
	}); err != nil {
		t.Fatalf("update revoked observation: %v", err)
	}
	seedAssignment(t, ctx, db, revokedAgentID, "e-10", "CONVERGED", now)

	// Set e-01, e-04, and e-07 last_seen_at to now-10s (fresh within 90s => ONLINE: 3/9 = 0.3333); leave others > 90s or nil => OFFLINE.
	tOnline := now.Add(-10 * time.Second)
	for _, spec := range []struct {
		agentID string
		enrID   string
	}{
		{activeSpecs[0].agentID, "e-01"},
		{activeSpecs[3].agentID, "e-04"},
		{activeSpecs[6].agentID, "e-07"},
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
		GeneratedAt: now,
		Lifecycle: domain.LifecycleSummary{
			TotalAgents:         10,
			ActiveNodes:         8, // active agents 1..7 + agent 9 have non-empty node_id; agent 8 has ""
			RecentlyEnrolled24h: 5, // e-04 (-1h), e-07 (-10h), e-08 (-2h), e-09-new (-2h), e-10 (-12h REVOKED)
			ByTrustStatus: domain.TrustStatusCounts{
				Active:  9,
				Revoked: 1,
			},
		},
		Connectivity: domain.ConnectivitySummary{
			ByStatus: domain.ConnectivityStatusCounts{
				Online:  3, // e-01, e-04, e-07 (< 90s)
				Offline: 6, // remaining 6 active agents
			},
			OnlineRate: 0.3333, // 3 / 9 rounded to 4dp
			Stale24h:   4,      // e-02 (stale obs), e-03 (missing obs, enrolled 25h), e-05 (zero obs, enrolled 25h), e-06 (stale obs)
		},
		Configuration: domain.ConfigurationSummary{
			ByState: domain.ConfigStateCounts{
				Converged:  3, // agents 1, 5, 7
				Pending:    3, // agents 2, 3, 4
				Error:      1, // agent 6
				Unassigned: 2, // agent 8 (none), agent 9 (old gen assignment ignored)
			},
		},
	}
	if got != want {
		t.Fatalf("GetInventorySummary() =\n%+v\nwant:\n%+v", got, want)
	}
}

func TestGetInventorySummaryRejectsOrphanAgentWithoutEnrollment(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	store, err := NewMongoEnrollmentStore(db, testSummaryStoreKey)
	if err != nil {
		t.Fatalf("NewMongoEnrollmentStore() failed: %v", err)
	}
	now := time.Now().UTC()
	seedAgent(t, ctx, db, "00000000-0000-4000-8000-000000000098", now)

	_, err = store.GetInventorySummary(ctx, now, now.Add(-24*time.Hour), port.InventorySummarySessionSnapshot{})
	if !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("expected ErrEnrollmentConflict for orphan agent, got %v", err)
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

func TestSupersededRevokedAgentsExcludedFromListAndSummaryButReadableByID(t *testing.T) {
	ctx, db := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, db); err != nil {
		t.Fatalf("InitializeSchema() failed: %v", err)
	}
	store, err := NewMongoEnrollmentStore(db, testSummaryStoreKey)
	if err != nil {
		t.Fatalf("NewMongoEnrollmentStore() failed: %v", err)
	}

	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	// Node A: two old REVOKED agents + one ACTIVE agent.
	nodeAOld1 := "00000000-0000-4000-8000-000000000101"
	nodeAOld2 := "00000000-0000-4000-8000-000000000102"
	nodeAActive := "00000000-0000-4000-8000-000000000103"
	seedAgent(t, ctx, db, nodeAOld1, now.Add(-72*time.Hour))
	seedEnrollment(t, ctx, db, "e-a-1", nodeAOld1, "node-a", "REVOKED", now.Add(-72*time.Hour))
	seedAgent(t, ctx, db, nodeAOld2, now.Add(-48*time.Hour))
	seedEnrollment(t, ctx, db, "e-a-2", nodeAOld2, "node-a", "REVOKED", now.Add(-48*time.Hour))
	seedAgent(t, ctx, db, nodeAActive, now.Add(-2*time.Hour))
	seedEnrollment(t, ctx, db, "e-a-3", nodeAActive, "node-a", "ACTIVE", now.Add(-2*time.Hour))

	// Node B: two REVOKED agents (older T1 and newer T2, no ACTIVE).
	nodeBOld := "00000000-0000-4000-8000-000000000201"
	nodeBNew := "00000000-0000-4000-8000-000000000202"
	seedAgent(t, ctx, db, nodeBOld, now.Add(-96*time.Hour))
	seedEnrollment(t, ctx, db, "e-b-1", nodeBOld, "node-b", "REVOKED", now.Add(-96*time.Hour))
	seedAgent(t, ctx, db, nodeBNew, now.Add(-24*time.Hour-time.Minute))
	seedEnrollment(t, ctx, db, "e-b-2", nodeBNew, "node-b", "REVOKED", now.Add(-24*time.Hour-time.Minute))

	allPage, err := store.ListInstallations(ctx, port.InstallationListQuery{Limit: 20})
	if err != nil {
		t.Fatalf("ListInstallations(all) error = %v", err)
	}
	if len(allPage.Items) != 2 || allPage.Items[0].InstallationID != nodeAActive || allPage.Items[1].InstallationID != nodeBNew {
		t.Fatalf("ListInstallations(all) = %+v, want [%s, %s]", allPage.Items, nodeAActive, nodeBNew)
	}

	revPage, err := store.ListInstallations(ctx, port.InstallationListQuery{Limit: 20, Status: "REVOKED"})
	if err != nil {
		t.Fatalf("ListInstallations(REVOKED) error = %v", err)
	}
	if len(revPage.Items) != 1 || revPage.Items[0].InstallationID != nodeBNew {
		t.Fatalf("ListInstallations(REVOKED) = %+v, want [%s]", revPage.Items, nodeBNew)
	}

	summary, err := store.GetInventorySummary(ctx, now, now.Add(-24*time.Hour), port.InventorySummarySessionSnapshot{})
	if err != nil {
		t.Fatalf("GetInventorySummary() error = %v", err)
	}
	if err := summary.ValidateInvariants(); err != nil {
		t.Fatalf("ValidateInvariants() error = %v", err)
	}
	if summary.Lifecycle.TotalAgents != 2 ||
		summary.Lifecycle.ByTrustStatus.Active != 1 ||
		summary.Lifecycle.ByTrustStatus.Revoked != 1 ||
		summary.Lifecycle.ActiveNodes != 1 {
		t.Fatalf("GetInventorySummary().Lifecycle = %+v, want total=2 active=1 revoked=1 active_nodes=1", summary.Lifecycle)
	}

	// Superseded historical agents remain directly readable by ID for audit traceability.
	for _, oldID := range []string{nodeAOld1, nodeAOld2, nodeBOld} {
		got, err := store.GetInstallationByAgentID(ctx, oldID)
		if err != nil {
			t.Fatalf("GetInstallationByAgentID(%s) error = %v", oldID, err)
		}
		if got.InstallationID != oldID || got.Status != "REVOKED" {
			t.Fatalf("GetInstallationByAgentID(%s) = %+v, want REVOKED", oldID, got)
		}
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
