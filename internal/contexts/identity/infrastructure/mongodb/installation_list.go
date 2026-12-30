package mongodb

import (
	"context"
	"regexp"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type installationProjectionRow struct {
	InstallationID    string     `bson:"installation_id"`
	NodeID            string     `bson:"node_id"`
	Status            string     `bson:"status"`
	EnrollmentID      string     `bson:"enrollment_id"`
	ActiveCount       int        `bson:"active_count"`
	Connectivity      string     `bson:"connectivity"`
	LastSeenAt        *time.Time `bson:"last_seen_at"`
	ConfigState       string     `bson:"config_state"`
	ManagedBy         string     `bson:"managed_by"`
	OS                string     `bson:"os"`
	OSVersion         string     `bson:"os_version"`
	Env               string     `bson:"env"`
	Hostname          string     `bson:"hostname"`
	PrimaryIP         string     `bson:"primary_ip"`
	CollectorVersion  string     `bson:"collector_version"`
	StartedAtUnixNano int64      `bson:"started_at_unix_nano"`
	PolicyID          string     `bson:"policy_id"`
	PolicyName        string     `bson:"policy_name"`
}

func rowToEnrollmentInstallation(row installationProjectionRow) domain.EnrollmentInstallation {
	var lastSeen *time.Time
	if row.LastSeenAt != nil && row.LastSeenAt.After(unixEpochUTC) {
		t := row.LastSeenAt.UTC()
		lastSeen = &t
	}
	var startedAt *time.Time
	if row.StartedAtUnixNano > 0 {
		t := time.Unix(0, row.StartedAtUnixNano).UTC()
		startedAt = &t
	}
	policyID := ""
	policyName := ""
	if row.ManagedBy == "POLICY" && row.PolicyID != "" {
		policyID = row.PolicyID
		policyName = row.PolicyName
	}
	return domain.EnrollmentInstallation{
		InstallationID:   row.InstallationID,
		NodeID:           row.NodeID,
		Status:           row.Status,
		EnrollmentID:     row.EnrollmentID,
		Connectivity:     row.Connectivity,
		LastSeenAt:       lastSeen,
		ConfigState:      row.ConfigState,
		ManagedBy:        row.ManagedBy,
		OS:               row.OS,
		OSVersion:        row.OSVersion,
		Env:              row.Env,
		Hostname:         row.Hostname,
		PrimaryIP:        row.PrimaryIP,
		CollectorVersion: row.CollectorVersion,
		StartedAt:        startedAt,
		PolicyID:         policyID,
		PolicyName:       policyName,
	}
}

// ListInstallations roots queries in identity_agents and composes each Agent's
// active or latest revoked enrollment ID, connectivity, config state, host metadata, and management authority.
func (s *MongoEnrollmentStore) ListInstallations(ctx context.Context, q port.InstallationListQuery) (port.InstallationPage, error) {
	if q.Limit < 1 || q.Limit > 50 {
		return port.InstallationPage{}, domain.ErrEnrollmentConflict
	}
	onlineCutoff := s.clock().Add(-domain.OnlineConnectivityWindow)
	pipeline := buildListInstallationsPipeline(q, onlineCutoff)

	cursor, err := s.database.Collection(agentsCollectionName).Aggregate(ctx, pipeline)
	if err != nil {
		return port.InstallationPage{}, errEnrollmentStoreUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()
	var rows []installationProjectionRow
	if err = cursor.All(ctx, &rows); err != nil {
		return port.InstallationPage{}, errEnrollmentStoreUnavailable
	}
	result := port.InstallationPage{Items: make([]domain.EnrollmentInstallation, 0, q.Limit)}
	for i, row := range rows {
		if row.ActiveCount > 1 {
			return port.InstallationPage{}, domain.ErrEnrollmentConflict
		}
		if i == q.Limit {
			result.NextCursor = result.Items[i-1].InstallationID
			break
		}
		result.Items = append(result.Items, rowToEnrollmentInstallation(row))
	}
	return result, nil
}

func buildInstallationEnrichmentStages(onlineCutoff time.Time) mongo.Pipeline {
	activeStatus := string(domain.EnrollmentActive)
	enrollmentLookup := bson.D{
		{Key: "from", Value: enrollmentsCollectionName},
		{Key: "let", Value: bson.M{"aid": "$_id"}},
		{Key: "pipeline", Value: mongo.Pipeline{
			{{Key: "$match", Value: bson.M{"$expr": bson.M{"$eq": bson.A{"$agent_id", "$$aid"}}}}},
			{{Key: "$sort", Value: bson.D{{Key: "status", Value: 1}, {Key: "enrolled_at", Value: -1}, {Key: "_id", Value: -1}}}},
			{{Key: "$project", Value: bson.M{"_id": 1, "node_id": 1, "status": 1, "enrolled_at": 1}}},
		}},
		{Key: "as", Value: "enrollments"},
	}

	assignmentLookup := bson.D{
		{Key: "from", Value: rolloutAssignmentsCollectionName},
		{Key: "let", Value: bson.M{"aid": "$_id", "eid": "$enrollment_id", "st": "$status"}},
		{Key: "pipeline", Value: mongo.Pipeline{
			{{Key: "$match", Value: bson.M{
				"$expr": bson.M{"$and": bson.A{
					bson.M{"$eq": bson.A{"$$st", activeStatus}},
					bson.M{"$eq": bson.A{"$_id", "$$aid"}},
					bson.M{"$eq": bson.A{"$enrollment_id", "$$eid"}},
				}},
			}}},
			{{Key: "$project", Value: bson.M{"_id": 0, "managed_by": 1, "state": 1, "owner_id": 1}}},
		}},
		{Key: "as", Value: "assign"},
	}

	policyLookup := bson.D{
		{Key: "from", Value: rolloutPoliciesCollectionName},
		{Key: "let", Value: bson.M{"mb": "$assignment.managed_by", "pid": "$assignment.owner_id"}},
		{Key: "pipeline", Value: mongo.Pipeline{
			{{Key: "$match", Value: bson.M{
				"$expr": bson.M{"$and": bson.A{
					bson.M{"$eq": bson.A{"$$mb", "POLICY"}},
					bson.M{"$ne": bson.A{"$$pid", ""}},
					bson.M{"$eq": bson.A{"$_id", "$$pid"}},
				}},
			}}},
			{{Key: "$project", Value: bson.M{"_id": 0, "name": 1}}},
		}},
		{Key: "as", Value: "policy_docs"},
	}

	obsMatches := bson.M{
		"$eq": bson.A{"$obs_enrollment_id", "$enrollment_id"},
	}
	hasValidLastSeen := bson.M{
		"$and": bson.A{
			obsMatches,
			bson.M{"$eq": bson.A{bson.M{"$type": "$last_seen_at"}, "date"}},
			bson.M{"$gt": bson.A{"$last_seen_at", unixEpochUTC}},
		},
	}
	isOnline := bson.M{
		"$and": bson.A{
			bson.M{"$eq": bson.A{"$status", activeStatus}},
			hasValidLastSeen,
			bson.M{"$gt": bson.A{"$last_seen_at", onlineCutoff}},
		},
	}

	return mongo.Pipeline{
		{{Key: "$lookup", Value: enrollmentLookup}},
		{{Key: "$addFields", Value: bson.M{
			"obs_enrollment_id": bson.M{"$ifNull": bson.A{"$enrollment_id", ""}},
			"selected":          bson.M{"$arrayElemAt": bson.A{"$enrollments", 0}},
			"active_count": bson.M{"$size": bson.M{"$filter": bson.M{
				"input": "$enrollments",
				"as":    "e",
				"cond":  bson.M{"$eq": bson.A{"$$e.status", activeStatus}},
			}}},
		}}},
		{{Key: "$addFields", Value: bson.M{
			"status":        bson.M{"$ifNull": bson.A{"$selected.status", "UNKNOWN"}},
			"enrollment_id": bson.M{"$ifNull": bson.A{"$selected._id", ""}},
		}}},
		{{Key: "$lookup", Value: assignmentLookup}},
		{{Key: "$addFields", Value: bson.M{
			"assignment": bson.M{"$arrayElemAt": bson.A{"$assign", 0}},
		}}},
		{{Key: "$lookup", Value: policyLookup}},
		{{Key: "$addFields", Value: bson.M{
			"policy_doc": bson.M{"$arrayElemAt": bson.A{"$policy_docs", 0}},
		}}},
		{{Key: "$project", Value: bson.M{
			"_id":             1,
			"installation_id": "$_id",
			"node_id":         bson.M{"$ifNull": bson.A{"$selected.node_id", ""}},
			"status":          1,
			"enrollment_id":   1,
			"enrolled_at":     "$selected.enrolled_at",
			"active_count":    1,
			"hostname": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.description.hostname", ""}}, "else": ""},
			},
			"os": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.description.os", ""}}, "else": ""},
			},
			"os_version": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.description.os_version", ""}}, "else": ""},
			},
			"env": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.description.env", ""}}, "else": ""},
			},
			"primary_ip": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.description.primary_ip", ""}}, "else": ""},
			},
			"ip_addresses": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.description.ip_addresses", bson.A{}}}, "else": bson.A{}},
			},
			"collector_version": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.description.serviceversion", ""}}, "else": ""},
			},
			"started_at_unix_nano": bson.M{
				"$cond": bson.M{"if": obsMatches, "then": bson.M{"$ifNull": bson.A{"$observation.healthdetail.starttimeunixnano", int64(0)}}, "else": int64(0)},
			},
			"last_seen_at": bson.M{
				"$cond": bson.M{"if": hasValidLastSeen, "then": "$last_seen_at", "else": nil},
			},
			"connectivity": bson.M{
				"$cond": bson.M{"if": isOnline, "then": "ONLINE", "else": "OFFLINE"},
			},
			"config_state": bson.M{
				"$cond": bson.M{
					"if":   bson.M{"$in": bson.A{"$assignment.state", bson.A{"CONVERGED", "PENDING", "ERROR"}}},
					"then": "$assignment.state",
					"else": "UNASSIGNED",
				},
			},
			"managed_by": bson.M{
				"$cond": bson.M{
					"if":   bson.M{"$in": bson.A{"$assignment.managed_by", bson.A{"POLICY", "MANUAL"}}},
					"then": "$assignment.managed_by",
					"else": "",
				},
			},
			"policy_id": bson.M{
				"$cond": bson.M{
					"if":   bson.M{"$eq": bson.A{"$assignment.managed_by", "POLICY"}},
					"then": bson.M{"$ifNull": bson.A{"$assignment.owner_id", ""}},
					"else": "",
				},
			},
			"policy_name": bson.M{
				"$cond": bson.M{
					"if":   bson.M{"$eq": bson.A{"$assignment.managed_by", "POLICY"}},
					"then": bson.M{"$ifNull": bson.A{"$policy_doc.name", ""}},
					"else": "",
				},
			},
		}}},
	}
}

func buildSupersedingEnrollmentStages(activeStatus, revokedStatus string) mongo.Pipeline {
	supersedingLookup := bson.D{
		{Key: "from", Value: enrollmentsCollectionName},
		{Key: "let", Value: bson.M{
			"aid": "$_id",
			"nid": "$node_id",
			"st":  "$status",
			"eat": "$enrolled_at",
			"eid": "$enrollment_id",
		}},
		{Key: "pipeline", Value: mongo.Pipeline{
			{{Key: "$match", Value: bson.M{
				"$expr": bson.M{"$and": bson.A{
					bson.M{"$eq": bson.A{"$$st", revokedStatus}},
					bson.M{"$ne": bson.A{"$$nid", ""}},
					bson.M{"$eq": bson.A{"$node_id", "$$nid"}},
					bson.M{"$ne": bson.A{"$agent_id", "$$aid"}},
					bson.M{"$or": bson.A{
						bson.M{"$eq": bson.A{"$status", activeStatus}},
						bson.M{"$gt": bson.A{"$enrolled_at", "$$eat"}},
						bson.M{"$and": bson.A{
							bson.M{"$eq": bson.A{"$enrolled_at", "$$eat"}},
							bson.M{"$gt": bson.A{"$_id", "$$eid"}},
						}},
					}},
				}},
			}}},
			{{Key: "$limit", Value: int64(1)}},
			{{Key: "$project", Value: bson.M{"_id": 1}}},
		}},
		{Key: "as", Value: "superseded_by"},
	}
	return mongo.Pipeline{
		{{Key: "$lookup", Value: supersedingLookup}},
		{{Key: "$match", Value: bson.M{"superseded_by": bson.M{"$size": int64(0)}}}},
	}
}

func buildListInstallationsPipeline(q port.InstallationListQuery, onlineCutoff time.Time) mongo.Pipeline {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"_id": bson.M{"$gt": q.After}}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
	}
	pipeline = append(pipeline, buildInstallationEnrichmentStages(onlineCutoff)...)
	pipeline = append(pipeline, buildSupersedingEnrollmentStages(string(domain.EnrollmentActive), string(domain.EnrollmentRevoked))...)

	post := buildListInstallationsPostFilter(q)
	if len(post) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: post}})
	}
	pipeline = append(pipeline,
		bson.D{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
		bson.D{{Key: "$limit", Value: int64(q.Limit + 1)}},
	)
	return pipeline
}

func buildListInstallationsPostFilter(q port.InstallationListQuery) bson.M {
	post := bson.M{}
	if q.NodeID != "" {
		post["node_id"] = q.NodeID
	}
	if q.Status != "" {
		post["status"] = q.Status
	}
	if q.Connectivity != "" {
		post["connectivity"] = q.Connectivity
	}
	if q.ConfigState != "" {
		post["config_state"] = q.ConfigState
	}
	if q.OS != "" {
		post["os"] = q.OS
	}
	if q.Env != "" {
		post["env"] = q.Env
	}
	if q.ManagedBy != "" {
		post["managed_by"] = q.ManagedBy
	}
	if q.Search != "" {
		re := bson.Regex{Pattern: regexp.QuoteMeta(q.Search), Options: "i"}
		orClauses := bson.A{
			bson.M{"installation_id": re},
			bson.M{"hostname": re},
			bson.M{"primary_ip": re},
			bson.M{"ip_addresses": re},
		}
		if len(q.SearchNodeIDs) > 0 {
			orClauses = append(orClauses, bson.M{"node_id": bson.M{"$in": q.SearchNodeIDs}})
		}
		post["$or"] = orClauses
	} else if len(q.SearchNodeIDs) > 0 {
		post["node_id"] = bson.M{"$in": q.SearchNodeIDs}
	}
	return post
}
