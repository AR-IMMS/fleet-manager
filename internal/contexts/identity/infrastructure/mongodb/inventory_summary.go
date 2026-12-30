package mongodb

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	rolloutAssignmentsCollectionName = "fleet_assignments"
	rolloutPoliciesCollectionName    = "fleet_policies"
)

var unixEpochUTC = time.Unix(0, 0).UTC()

type inventorySummaryFacetRow struct {
	Integrity []struct {
		Conflicts int64 `bson:"conflicts"`
	} `bson:"integrity"`
	Totals []struct {
		TotalAgents         int64 `bson:"total_agents"`
		Active              int64 `bson:"active"`
		Revoked             int64 `bson:"revoked"`
		Stale24h            int64 `bson:"stale_24h"`
		RecentlyEnrolled24h int64 `bson:"recently_enrolled_24h"`
	} `bson:"totals"`
	ActiveNodes []struct {
		Count int64 `bson:"count"`
	} `bson:"active_nodes"`
	Connectivity []struct {
		Online  int64 `bson:"online"`
		Offline int64 `bson:"offline"`
	} `bson:"connectivity"`
	ByConfigState []struct {
		Converged  int64 `bson:"converged"`
		Pending    int64 `bson:"pending"`
		Error      int64 `bson:"error"`
		Unassigned int64 `bson:"unassigned"`
	} `bson:"by_config_state"`
}

// GetInventorySummary computes all inventory summary buckets via a single
// MongoDB $facet aggregation rooted in identity_agents, deriving connectivity
// directly from persisted identity_agents.last_seen_at (< 90s => ONLINE).
func (s *MongoEnrollmentStore) GetInventorySummary(
	ctx context.Context,
	now time.Time,
	cutoff24h time.Time,
	_ port.InventorySummarySessionSnapshot,
) (domain.InventorySummary, error) {
	onlineCutoff := now.UTC().Add(-domain.OnlineConnectivityWindow)
	pipeline := buildInventorySummaryPipeline(cutoff24h, onlineCutoff)
	cursor, err := s.database.Collection(agentsCollectionName).Aggregate(ctx, pipeline)
	if err != nil {
		return domain.InventorySummary{}, errEnrollmentStoreUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()

	var rows []inventorySummaryFacetRow
	if err := cursor.All(ctx, &rows); err != nil {
		return domain.InventorySummary{}, errEnrollmentStoreUnavailable
	}

	summary := domain.InventorySummary{
		GeneratedAt: now.UTC(),
	}
	pendingInvitations, err := s.database.Collection(invitationsCollectionName).CountDocuments(
		ctx,
		bson.M{
			"status":     string(domain.InvitationPending),
			"expires_at": bson.M{"$gt": now.UTC()},
		},
	)
	if err != nil {
		return domain.InventorySummary{}, errEnrollmentStoreUnavailable
	}
	summary.Lifecycle.PendingInvitations = nonNegativeUint64(pendingInvitations)
	if len(rows) == 0 {
		return summary, nil
	}
	row := rows[0]
	if len(row.Integrity) > 0 && row.Integrity[0].Conflicts > 0 {
		return domain.InventorySummary{}, domain.ErrEnrollmentConflict
	}

	if len(row.Totals) > 0 {
		t := row.Totals[0]
		summary.Lifecycle.TotalAgents = nonNegativeUint64(t.TotalAgents)
		summary.Lifecycle.ByTrustStatus = domain.TrustStatusCounts{
			Active:  nonNegativeUint64(t.Active),
			Revoked: nonNegativeUint64(t.Revoked),
		}
		summary.Connectivity.Stale24h = nonNegativeUint64(t.Stale24h)
		summary.Lifecycle.RecentlyEnrolled24h = nonNegativeUint64(t.RecentlyEnrolled24h)
	}
	if len(row.ActiveNodes) > 0 {
		summary.Lifecycle.ActiveNodes = nonNegativeUint64(row.ActiveNodes[0].Count)
	}
	if len(row.Connectivity) > 0 {
		c := row.Connectivity[0]
		summary.Connectivity.ByStatus = domain.ConnectivityStatusCounts{
			Online:  nonNegativeUint64(c.Online),
			Offline: nonNegativeUint64(c.Offline),
		}
	}
	summary.Connectivity.OnlineRate = domain.ComputeOnlineRate(
		summary.Connectivity.ByStatus.Online,
		summary.Lifecycle.ByTrustStatus.Active,
	)
	if len(row.ByConfigState) > 0 {
		cfg := row.ByConfigState[0]
		summary.Configuration.ByState = domain.ConfigStateCounts{
			Converged:  nonNegativeUint64(cfg.Converged),
			Pending:    nonNegativeUint64(cfg.Pending),
			Error:      nonNegativeUint64(cfg.Error),
			Unassigned: nonNegativeUint64(cfg.Unassigned),
		}
	}
	return summary, nil
}

func buildInventorySummaryPipeline(
	cutoff24h time.Time,
	onlineCutoff time.Time,
) mongo.Pipeline {
	activeStatus := string(domain.EnrollmentActive)
	revokedStatus := string(domain.EnrollmentRevoked)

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
			{{Key: "$project", Value: bson.M{"_id": 0, "state": 1}}},
		}},
		{Key: "as", Value: "assign"},
	}

	hasValidLastSeen := bson.M{
		"$and": bson.A{
			bson.M{"$eq": bson.A{"$obs_enrollment_id", "$enrollment_id"}},
			bson.M{"$eq": bson.A{bson.M{"$type": "$last_seen_at"}, "date"}},
			bson.M{"$gt": bson.A{"$last_seen_at", unixEpochUTC}},
		},
	}
	isOnline := bson.M{
		"$and": bson.A{
			hasValidLastSeen,
			bson.M{"$gt": bson.A{"$last_seen_at", onlineCutoff}},
		},
	}
	hasValidEnrolledAt := bson.M{
		"$eq": bson.A{bson.M{"$type": "$enrolled_at"}, "date"},
	}
	isStale := bson.M{
		"$and": bson.A{
			bson.M{"$eq": bson.A{"$status", activeStatus}},
			bson.M{
				"$or": bson.A{
					bson.M{"$and": bson.A{
						hasValidLastSeen,
						bson.M{"$lt": bson.A{"$last_seen_at", cutoff24h}},
					}},
					bson.M{"$and": bson.A{
						bson.M{"$not": bson.A{hasValidLastSeen}},
						hasValidEnrolledAt,
						bson.M{"$lt": bson.A{"$enrolled_at", cutoff24h}},
					}},
				},
			},
		},
	}

	pipeline := mongo.Pipeline{
		{{Key: "$project", Value: bson.M{"_id": 1, "enrollment_id": 1, "last_seen_at": 1}}},
		{{Key: "$lookup", Value: enrollmentLookup}},
		{{Key: "$addFields", Value: bson.M{
			"selected": bson.M{"$arrayElemAt": bson.A{"$enrollments", 0}},
			"active_count": bson.M{"$size": bson.M{"$filter": bson.M{
				"input": "$enrollments",
				"as":    "e",
				"cond":  bson.M{"$eq": bson.A{"$$e.status", activeStatus}},
			}}},
		}}},
		{{Key: "$project", Value: bson.M{
			"_id":               1,
			"last_seen_at":      1,
			"obs_enrollment_id": bson.M{"$ifNull": bson.A{"$enrollment_id", ""}},
			"status":            bson.M{"$ifNull": bson.A{"$selected.status", "UNKNOWN"}},
			"enrollment_id":     bson.M{"$ifNull": bson.A{"$selected._id", ""}},
			"node_id":           bson.M{"$ifNull": bson.A{"$selected.node_id", ""}},
			"enrolled_at":       "$selected.enrolled_at",
			"active_count":      1,
		}}},
	}
	pipeline = append(pipeline, buildSupersedingEnrollmentStages(activeStatus, revokedStatus)...)
	pipeline = append(pipeline,
		bson.D{{Key: "$lookup", Value: assignmentLookup}},
		bson.D{{Key: "$addFields", Value: bson.M{
			"assignment_state": bson.M{"$ifNull": bson.A{bson.M{"$arrayElemAt": bson.A{"$assign.state", 0}}, ""}},
		}}},
		bson.D{{Key: "$facet", Value: bson.M{
			"integrity": mongo.Pipeline{
				{{Key: "$match", Value: bson.M{
					"$or": bson.A{
						bson.M{"active_count": bson.M{"$gt": 1}},
						bson.M{"status": bson.M{"$nin": bson.A{activeStatus, revokedStatus}}},
					},
				}}},
				{{Key: "$count", Value: "conflicts"}},
			},
			"totals": mongo.Pipeline{
				{{Key: "$group", Value: bson.M{
					"_id":          nil,
					"total_agents": bson.M{"$sum": int64(1)},
					"active":       sumCond(bson.M{"$eq": bson.A{"$status", activeStatus}}),
					"revoked":      sumCond(bson.M{"$eq": bson.A{"$status", revokedStatus}}),
					"recently_enrolled_24h": sumCond(bson.M{
						"$and": bson.A{
							hasValidEnrolledAt,
							bson.M{"$gte": bson.A{"$enrolled_at", cutoff24h}},
						},
					}),
					"stale_24h": sumCond(isStale),
				}}},
			},
			"active_nodes": mongo.Pipeline{
				{{Key: "$match", Value: bson.M{"status": activeStatus, "node_id": bson.M{"$ne": ""}}}},
				{{Key: "$group", Value: bson.M{"_id": "$node_id"}}},
				{{Key: "$count", Value: "count"}},
			},
			"connectivity": mongo.Pipeline{
				{{Key: "$match", Value: bson.M{"status": activeStatus}}},
				{{Key: "$group", Value: bson.M{
					"_id":     nil,
					"online":  sumCond(isOnline),
					"offline": sumCond(bson.M{"$not": bson.A{isOnline}}),
				}}},
			},
			"by_config_state": mongo.Pipeline{
				{{Key: "$match", Value: bson.M{"status": activeStatus}}},
				{{Key: "$group", Value: bson.M{
					"_id":       nil,
					"converged": sumCond(bson.M{"$eq": bson.A{"$assignment_state", "CONVERGED"}}),
					"pending":   sumCond(bson.M{"$eq": bson.A{"$assignment_state", "PENDING"}}),
					"error":     sumCond(bson.M{"$eq": bson.A{"$assignment_state", "ERROR"}}),
					"unassigned": sumCond(bson.M{
						"$not": bson.A{bson.M{"$in": bson.A{
							"$assignment_state",
							bson.A{"CONVERGED", "PENDING", "ERROR"},
						}}},
					}),
				}}},
			},
		}}},
	)
	return pipeline
}

func sumCond(cond any) bson.M {
	return bson.M{"$sum": bson.M{"$cond": bson.A{cond, int64(1), int64(0)}}}
}

func nonNegativeUint64(v int64) uint64 {
	if v <= 0 {
		return 0
	}
	return uint64(v)
}
