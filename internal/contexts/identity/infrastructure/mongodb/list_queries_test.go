package mongodb

import (
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestBuildListInstallationsPipelineObservationGating(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	pipeline := buildListInstallationsPipeline(port.InstallationListQuery{Limit: 20}, now)
	rawBytes, err := bson.MarshalExtJSON(bson.D{{Key: "p", Value: pipeline}}, false, false)
	if err != nil {
		t.Fatalf("marshal pipeline: %v", err)
	}
	raw := string(rawBytes)
	if !strings.Contains(raw, "obs_enrollment_id") {
		t.Fatalf("expected pipeline to preserve obs_enrollment_id before overwriting enrollment_id")
	}
	if !strings.Contains(raw, "$observation.description.hostname") || !strings.Contains(raw, "$observation.description.primary_ip") ||
		!strings.Contains(raw, "$observation.description.serviceversion") || !strings.Contains(raw, "$observation.description.os_version") ||
		!strings.Contains(raw, "$observation.healthdetail.starttimeunixnano") {
		t.Fatalf("expected pipeline to read observation.description and observation.healthdetail fields")
	}
	if !strings.Contains(raw, "config_state") || !strings.Contains(raw, "UNASSIGNED") || !strings.Contains(raw, "fleet_policies") {
		t.Fatalf("expected pipeline to project config_state and join fleet_policies")
	}
	if strings.Contains(raw, "\"$description.hostname\"") {
		t.Fatalf("pipeline must not reference top-level $description.hostname")
	}
	if !strings.Contains(raw, "superseded_by") {
		t.Fatalf("expected list pipeline to include superseded_by filter stages")
	}
}

func TestSupersededFilterPlacement(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	enrichBytes, err := bson.MarshalExtJSON(bson.D{{Key: "p", Value: buildInstallationEnrichmentStages(now)}}, false, false)
	if err != nil {
		t.Fatalf("marshal enrichment stages: %v", err)
	}
	enrichRaw := string(enrichBytes)
	if strings.Contains(enrichRaw, "superseded_by") {
		t.Fatalf("enrichment stages (reused by GetInstallationByAgentID) must not exclude superseded agents")
	}
	if !strings.Contains(enrichRaw, "\"enrolled_at\":\"$selected.enrolled_at\"") {
		t.Fatalf("expected enrichment stages to project enrolled_at from selected enrollment")
	}

	summaryBytes, err := bson.MarshalExtJSON(bson.D{{Key: "p", Value: buildInventorySummaryPipeline(now.Add(-24*time.Hour), now.Add(-90*time.Second))}}, false, false)
	if err != nil {
		t.Fatalf("marshal summary pipeline: %v", err)
	}
	if !strings.Contains(string(summaryBytes), "superseded_by") {
		t.Fatalf("expected inventory summary pipeline to include superseded_by filter stages")
	}
}

func TestBuildListInstallationsPostFilter(t *testing.T) {
	post := buildListInstallationsPostFilter(port.InstallationListQuery{
		NodeID:        "node-1",
		Status:        "ACTIVE",
		Connectivity:  "ONLINE",
		ConfigState:   "ERROR",
		OS:            "linux",
		Env:           "prod",
		ManagedBy:     "POLICY",
		Search:        "10.0.0.1",
		SearchNodeIDs: []string{"node-2", "node-3"},
	})

	if post["node_id"] != "node-1" || post["status"] != "ACTIVE" ||
		post["connectivity"] != "ONLINE" || post["config_state"] != "ERROR" ||
		post["os"] != "linux" || post["env"] != "prod" || post["managed_by"] != "POLICY" {
		t.Fatalf("missing expected scalar filters: %+v", post)
	}
	orClauses, ok := post["$or"].(bson.A)
	if !ok || len(orClauses) != 5 {
		t.Fatalf("expected 5 $or clauses (4 regex + node_id $in), got %+v", post["$or"])
	}
}

func TestBuildListInvitationsFilterEffectiveExpiry(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	pending := buildListInvitationsFilter(port.InvitationListQuery{
		Status: string(domain.InvitationPending),
	}, now)
	if pending["status"] != "PENDING" {
		t.Fatalf("expected status=PENDING, got %+v", pending)
	}
	expCond, ok := pending["expires_at"].(bson.M)
	if !ok || expCond["$gt"] != now {
		t.Fatalf("expected expires_at > now for PENDING filter, got %+v", pending)
	}

	expired := buildListInvitationsFilter(port.InvitationListQuery{
		Status: string(domain.InvitationExpired),
		NodeID: "node-9",
	}, now)
	andClauses, ok := expired["$and"].(bson.A)
	if !ok || len(andClauses) != 2 {
		t.Fatalf("expected $and with node_id and $or for EXPIRED filter, got %+v", expired)
	}

	targeted := buildListInvitationsFilter(port.InvitationListQuery{
		NodeID:        "node-9",
		TargetAgentID: "11111111-1111-4111-8111-111111111111",
	}, now)
	targetedClauses, ok := targeted["$and"].(bson.A)
	if !ok || len(targetedClauses) != 2 {
		t.Fatalf("expected $and with node_id and target_agent_id, got %+v", targeted)
	}
	second, ok := targetedClauses[1].(bson.M)
	if !ok || second["target_agent_id"] != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("expected target_agent_id filter clause, got %+v", targetedClauses[1])
	}
}
