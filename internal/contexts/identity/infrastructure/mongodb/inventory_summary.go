package mongodb

import (
	"context"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const rolloutAssignmentsCollectionName = "fleet_assignments"

var unixEpochUTC = time.Unix(0, 0).UTC()

type inventorySummaryFacetRow struct {
	Integrity []struct {
		Conflicts int64 `bson:"conflicts"`
	} `bson:"integrity"`
	Totals []struct {
		TotalAgents         int64 `bson:"total_agents"`
		Active              int64 `bson:"active"`
		Revoked             int64 `bson:"revoked"`
		Unknown             int64 `bson:"unknown"`
		StaleAgents24h      int64 `bson:"stale_agents_24h"`
		RecentlyEnrolled24h int64 `bson:"recently_enrolled_24h"`
	} `bson:"totals"`
	ActiveNodes []struct {
		Count int64 `bson:"count"`
	} `bson:"active_nodes"`
	Connectivity []struct {
		Online  int64 `bson:"online"`
		Offline int64 `bson:"offline"`
		Unknown int64 `bson:"unknown"`
	} `bson:"connectivity"`
	ByConfigState []struct {
		Effective       int64 `bson:"effective"`
		InProgress      int64 `bson:"in_progress"`
		Failed          int64 `bson:"failed"`
		DriftOrConflict int64 `bson:"drift_or_conflict"`
		Unassigned      int64 `bson:"unassigned"`
	} `bson:"by_config_state"`
}

// GetInventorySummary computes all inventory summary buckets via a single
// MongoDB $facet aggregation rooted in identity_agents, joined against
// representative enrollments, durable observations, rollout assignments, and live session evidence.
func (s *MongoEnrollmentStore) GetInventorySummary(
	ctx context.Context,
	now time.Time,
	cutoff24h time.Time,
	sessions port.InventorySummarySessionSnapshot,
) (domain.InventorySummary, error) {
	onlineIDs := toBSONArray(sessions.OnlineEnrollmentIDs)
	offlineIDs := toBSONArray(sessions.OfflineEnrollmentIDs)
	freshIDs := toBSONArray(sessions.FreshLastSeenEnrollmentIDs)

	pipeline := buildInventorySummaryPipeline(cutoff24h, onlineIDs, offlineIDs, freshIDs)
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
	if len(rows) == 0 {
		return summary, nil
	}
	row := rows[0]
	if len(row.Integrity) > 0 && row.Integrity[0].Conflicts > 0 {
		return domain.InventorySummary{}, domain.ErrEnrollmentConflict
	}

	if len(row.Totals) > 0 {
		t := row.Totals[0]
		summary.TotalAgents = nonNegativeUint64(t.TotalAgents)
		summary.ByStatus = domain.TrustStatusCounts{
			Active:  nonNegativeUint64(t.Active),
			Revoked: nonNegativeUint64(t.Revoked),
			Unknown: nonNegativeUint64(t.Unknown),
		}
		summary.StaleAgents24h = nonNegativeUint64(t.StaleAgents24h)
		summary.RecentlyEnrolled24h = nonNegativeUint64(t.RecentlyEnrolled24h)
	}
	if len(row.ActiveNodes) > 0 {
		summary.ActiveNodes = nonNegativeUint64(row.ActiveNodes[0].Count)
	}
	if len(row.Connectivity) > 0 {
		c := row.Connectivity[0]
		summary.OnlineActiveAgents = nonNegativeUint64(c.Online)
		summary.OfflineActiveAgents = nonNegativeUint64(c.Offline)
		summary.UnknownConnectivityActiveAgents = nonNegativeUint64(c.Unknown)
	}
	if len(row.ByConfigState) > 0 {
		cfg := row.ByConfigState[0]
		summary.ByConfigState = domain.ConfigStateCounts{
			Effective:       nonNegativeUint64(cfg.Effective),
			InProgress:      nonNegativeUint64(cfg.InProgress),
			Failed:          nonNegativeUint64(cfg.Failed),
			DriftOrConflict: nonNegativeUint64(cfg.DriftOrConflict),
			Unassigned:      nonNegativeUint64(cfg.Unassigned),
		}
	}
	return summary, nil
}

func buildInventorySummaryPipeline(
	cutoff24h time.Time,
	onlineIDs bson.A,
	offlineIDs bson.A,
	freshIDs bson.A,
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

	observationLookup := bson.D{
		{Key: "from", Value: observationsCollectionName},
		{Key: "let", Value: bson.M{"eid": "$enrollment_id", "st": "$status"}},
		{Key: "pipeline", Value: mongo.Pipeline{
			{{Key: "$match", Value: bson.M{
				"$expr": bson.M{"$and": bson.A{
					bson.M{"$eq": bson.A{"$$st", activeStatus}},
					bson.M{"$eq": bson.A{"$_id", "$$eid"}},
				}},
			}}},
			{{Key: "$project", Value: bson.M{"_id": 0, "received_at": "$evidence.receivedat"}}},
		}},
		{Key: "as", Value: "obs"},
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

	hasValidObsTime := bson.M{
		"$and": bson.A{
			bson.M{"$eq": bson.A{bson.M{"$type": "$obs_received_at"}, "date"}},
			bson.M{"$gt": bson.A{"$obs_received_at", unixEpochUTC}},
		},
	}
	hasValidEnrolledAt := bson.M{
		"$eq": bson.A{bson.M{"$type": "$enrolled_at"}, "date"},
	}
	isStale := bson.M{
		"$and": bson.A{
			bson.M{"$eq": bson.A{"$status", activeStatus}},
			bson.M{"$not": bson.A{bson.M{"$in": bson.A{"$enrollment_id", freshIDs}}}},
			bson.M{
				"$or": bson.A{
					bson.M{"$and": bson.A{
						hasValidObsTime,
						bson.M{"$lt": bson.A{"$obs_received_at", cutoff24h}},
					}},
					bson.M{"$and": bson.A{
						bson.M{"$not": bson.A{hasValidObsTime}},
						hasValidEnrolledAt,
						bson.M{"$lt": bson.A{"$enrolled_at", cutoff24h}},
					}},
				},
			},
		},
	}

	return mongo.Pipeline{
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
			"_id":           1,
			"status":        bson.M{"$ifNull": bson.A{"$selected.status", "UNKNOWN"}},
			"enrollment_id": bson.M{"$ifNull": bson.A{"$selected._id", ""}},
			"node_id":       bson.M{"$ifNull": bson.A{"$selected.node_id", ""}},
			"enrolled_at":   "$selected.enrolled_at",
			"active_count":  1,
		}}},
		{{Key: "$lookup", Value: observationLookup}},
		{{Key: "$lookup", Value: assignmentLookup}},
		{{Key: "$addFields", Value: bson.M{
			"obs_received_at":  bson.M{"$arrayElemAt": bson.A{"$obs.received_at", 0}},
			"assignment_state": bson.M{"$ifNull": bson.A{bson.M{"$arrayElemAt": bson.A{"$assign.state", 0}}, ""}},
		}}},
		{{Key: "$facet", Value: bson.M{
			"integrity": mongo.Pipeline{
				{{Key: "$match", Value: bson.M{"active_count": bson.M{"$gt": 1}}}},
				{{Key: "$count", Value: "conflicts"}},
			},
			"totals": mongo.Pipeline{
				{{Key: "$group", Value: bson.M{
					"_id":          nil,
					"total_agents": bson.M{"$sum": int64(1)},
					"active":       sumCond(bson.M{"$eq": bson.A{"$status", activeStatus}}),
					"revoked":      sumCond(bson.M{"$eq": bson.A{"$status", revokedStatus}}),
					"unknown": sumCond(bson.M{"$and": bson.A{
						bson.M{"$ne": bson.A{"$status", activeStatus}},
						bson.M{"$ne": bson.A{"$status", revokedStatus}},
					}}),
					"recently_enrolled_24h": sumCond(bson.M{
						"$and": bson.A{
							hasValidEnrolledAt,
							bson.M{"$gte": bson.A{"$enrolled_at", cutoff24h}},
						},
					}),
					"stale_agents_24h": sumCond(isStale),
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
					"online":  sumCond(bson.M{"$in": bson.A{"$enrollment_id", onlineIDs}}),
					"offline": sumCond(bson.M{"$in": bson.A{"$enrollment_id", offlineIDs}}),
					"unknown": sumCond(bson.M{"$and": bson.A{
						bson.M{"$not": bson.A{bson.M{"$in": bson.A{"$enrollment_id", onlineIDs}}}},
						bson.M{"$not": bson.A{bson.M{"$in": bson.A{"$enrollment_id", offlineIDs}}}},
					}}),
				}}},
			},
			"by_config_state": mongo.Pipeline{
				{{Key: "$match", Value: bson.M{"status": activeStatus}}},
				{{Key: "$group", Value: bson.M{
					"_id":         nil,
					"effective":   sumCond(bson.M{"$eq": bson.A{"$assignment_state", "EFFECTIVE"}}),
					"in_progress": sumCond(bson.M{"$in": bson.A{"$assignment_state", bson.A{"DESIRED", "RECEIVED", "APPLYING", "APPLIED"}}}),
					"failed":      sumCond(bson.M{"$eq": bson.A{"$assignment_state", "FAILED"}}),
					"drift_or_conflict": sumCond(bson.M{
						"$in": bson.A{"$assignment_state", bson.A{"CONFLICT", "DRIFT_RECONCILE_HALTED"}},
					}),
					"unassigned": sumCond(bson.M{
						"$not": bson.A{bson.M{"$in": bson.A{
							"$assignment_state",
							bson.A{"EFFECTIVE", "DESIRED", "RECEIVED", "APPLYING", "APPLIED", "FAILED", "CONFLICT", "DRIFT_RECONCILE_HALTED"},
						}}},
					}),
				}}},
			},
		}}},
	}
}

func sumCond(cond any) bson.M {
	return bson.M{"$sum": bson.M{"$cond": bson.A{cond, int64(1), int64(0)}}}
}

func toBSONArray(items []string) bson.A {
	out := make(bson.A, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func nonNegativeUint64(v int64) uint64 {
	if v <= 0 {
		return 0
	}
	return uint64(v)
}
