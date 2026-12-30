package mongodb

import (
	"context"
	"errors"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MongoObservationStore persists bounded runtime observations directly on identity_agents.
// It never stores raw messages, config bodies, errors, or credentials.
type MongoObservationStore struct{ database *mongo.Database }

var (
	_ port.ObservationStore        = (*MongoObservationStore)(nil)
	_ port.BulkObservationStore    = (*MongoObservationStore)(nil)
	_ port.AgentRuntimeReader      = (*MongoObservationStore)(nil)
	_ port.BatchAgentRuntimeReader = (*MongoObservationStore)(nil)
)

func NewMongoObservationStore(database *mongo.Database) *MongoObservationStore {
	return &MongoObservationStore{database: database}
}

func normalizePersistedObservation(obs domain.Observation) (domain.Observation, time.Time) {
	// Sequence numbers are connection-local; avoid BSON uint64 overflow. Persist
	// only the known relevant capability bits, never arbitrary client bits.
	obs.Sequence = 0
	obs.AdvertisedCapabilities &= 0x6802
	lastSeen := obs.ReceivedAt.UTC()
	if lastSeen.IsZero() {
		lastSeen = time.Now().UTC()
	}
	return obs, lastSeen
}

func buildObservationUpdateModel(id domain.AgentID, enrollment string, generation uint64, observation domain.Observation) (bson.M, bson.M) {
	normalized, lastSeen := normalizePersistedObservation(observation)
	filter := bson.M{
		"_id": id.String(),
		"$or": bson.A{
			bson.M{"enrollment_id": bson.M{"$ne": enrollment}},
			bson.M{"observation_generation": bson.M{"$lt": generation}},
			bson.M{"observation_generation": bson.M{"$exists": false}},
		},
	}
	update := bson.M{
		"$set": bson.M{
			"last_seen_at":           lastSeen,
			"enrollment_id":          enrollment,
			"observation_generation": generation,
			"observation":            normalized,
			"lifecycle_status":       domain.LifecycleActive,
		},
		"$unset": bson.M{
			"stale_since": "",
		},
		"$setOnInsert": bson.M{
			"registered_at": lastSeen,
		},
	}
	return filter, update
}

func (s *MongoObservationStore) SaveObservation(ctx context.Context, id domain.AgentID, enrollment string, generation uint64, observation domain.Observation) (bool, error) {
	if !id.Valid() || !domain.IsValidUUIDv4(enrollment) || generation == 0 {
		return false, domain.ErrEnrollmentConflict
	}
	filter, update := buildObservationUpdateModel(id, enrollment, generation, observation)
	result, err := s.database.Collection(agentsCollectionName).UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			_, currentGeneration, found, loadErr := s.LoadObservation(ctx, id, enrollment)
			if loadErr != nil {
				return false, loadErr
			}
			if found && currentGeneration >= generation {
				return false, nil
			}
			if !found {
				return false, domain.ErrEnrollmentConflict
			}
		}
		return false, domain.ErrEnrollmentUnavailable
	}
	return result.MatchedCount > 0 || result.UpsertedCount > 0, nil
}

// SaveObservationsBulk persists coalesced agent observation updates in a single unordered BulkWrite.
func (s *MongoObservationStore) SaveObservationsBulk(ctx context.Context, items []port.AgentObservationBatchItem) error {
	if len(items) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, 0, len(items))
	for _, item := range items {
		if !item.AgentID.Valid() || !domain.IsValidUUIDv4(item.EnrollmentID) || item.Generation == 0 {
			continue
		}
		filter, update := buildObservationUpdateModel(item.AgentID, item.EnrollmentID, item.Generation, item.Observation)
		models = append(models, mongo.NewUpdateOneModel().SetFilter(filter).SetUpdate(update).SetUpsert(true))
	}
	if len(models) == 0 {
		return nil
	}
	if _, err := s.database.Collection(agentsCollectionName).BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false)); err != nil {
		var bwe mongo.BulkWriteException
		if errors.As(err, &bwe) {
			// Ignore duplicate key errors caused by stale generation races against concurrent writers.
			onlyDup := len(bwe.WriteErrors) > 0
			for _, we := range bwe.WriteErrors {
				if we.Code != 11000 {
					onlyDup = false
					break
				}
			}
			if onlyDup {
				return nil
			}
		}
		return domain.ErrEnrollmentUnavailable
	}
	return nil
}

func (s *MongoObservationStore) LoadObservation(ctx context.Context, id domain.AgentID, enrollment string) (domain.Observation, uint64, bool, error) {
	var record agentRecord
	err := s.database.Collection(agentsCollectionName).FindOne(ctx, bson.M{
		"_id":           id.String(),
		"enrollment_id": enrollment,
	}).Decode(&record)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.Observation{}, 0, false, nil
	}
	if err != nil {
		return domain.Observation{}, 0, false, domain.ErrEnrollmentUnavailable
	}
	if record.Observation == nil {
		return domain.Observation{}, 0, false, nil
	}
	return record.Observation.Clone(), record.ObservationGeneration, true, nil
}

// LoadAgentRuntime reads the persisted identity + observation snapshot for one Agent.
func (s *MongoObservationStore) LoadAgentRuntime(ctx context.Context, id domain.AgentID) (domain.AgentRuntimeSnapshot, bool, error) {
	if !id.Valid() {
		return domain.AgentRuntimeSnapshot{}, false, domain.ErrInvalidAgentID
	}
	var agent agentRecord
	err := s.database.Collection(agentsCollectionName).FindOne(ctx, bson.M{"_id": id.String()}).Decode(&agent)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.AgentRuntimeSnapshot{}, false, nil
	}
	if err != nil {
		return domain.AgentRuntimeSnapshot{}, false, domain.ErrEnrollmentUnavailable
	}

	var activeEnrollment enrollmentRecord
	enrErr := s.database.Collection(enrollmentsCollectionName).FindOne(ctx, bson.M{
		"agent_id": id.String(),
		"status":   string(domain.EnrollmentActive),
	}).Decode(&activeEnrollment)
	if enrErr != nil && !errors.Is(enrErr, mongo.ErrNoDocuments) {
		return domain.AgentRuntimeSnapshot{}, false, domain.ErrEnrollmentUnavailable
	}

	snap := domain.AgentRuntimeSnapshot{
		AgentID: id,
		Active:  enrErr == nil,
	}
	if enrErr == nil {
		snap = buildAgentRuntimeSnapshot(id, activeEnrollment.ID, &agent)
	}
	return snap, true, nil
}

// LoadAgentRuntimes batch-loads persisted identity + active enrollment snapshots for the given Agent IDs.
func (s *MongoObservationStore) LoadAgentRuntimes(ctx context.Context, ids []domain.AgentID) (map[domain.AgentID]domain.AgentRuntimeSnapshot, error) {
	out := make(map[domain.AgentID]domain.AgentRuntimeSnapshot, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	idStrings := make([]string, 0, len(ids))
	seen := make(map[domain.AgentID]struct{}, len(ids))
	for _, id := range ids {
		if !id.Valid() {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		idStrings = append(idStrings, id.String())
	}
	if len(idStrings) == 0 {
		return out, nil
	}

	agentCursor, err := s.database.Collection(agentsCollectionName).Find(ctx, bson.M{
		"_id": bson.M{"$in": idStrings},
	})
	if err != nil {
		return nil, domain.ErrEnrollmentUnavailable
	}
	var agentRows []agentRecord
	if err := agentCursor.All(ctx, &agentRows); err != nil {
		_ = agentCursor.Close(ctx)
		return nil, domain.ErrEnrollmentUnavailable
	}
	_ = agentCursor.Close(ctx)

	agentsByID := make(map[string]*agentRecord, len(agentRows))
	for i := range agentRows {
		agentsByID[agentRows[i].ID] = &agentRows[i]
	}

	enrCursor, err := s.database.Collection(enrollmentsCollectionName).Find(ctx, bson.M{
		"agent_id": bson.M{"$in": idStrings},
		"status":   string(domain.EnrollmentActive),
	})
	if err != nil {
		return nil, domain.ErrEnrollmentUnavailable
	}
	var enrollments []enrollmentRecord
	if err := enrCursor.All(ctx, &enrollments); err != nil {
		_ = enrCursor.Close(ctx)
		return nil, domain.ErrEnrollmentUnavailable
	}
	_ = enrCursor.Close(ctx)

	for _, enr := range enrollments {
		id, err := domain.ParseAgentID(enr.AgentID)
		if err != nil {
			continue
		}
		out[id] = buildAgentRuntimeSnapshot(id, enr.ID, agentsByID[enr.AgentID])
	}
	return out, nil
}

func buildAgentRuntimeSnapshot(id domain.AgentID, enrollmentID string, agent *agentRecord) domain.AgentRuntimeSnapshot {
	snap := domain.AgentRuntimeSnapshot{
		AgentID:      id,
		EnrollmentID: enrollmentID,
		Active:       true,
	}
	if agent != nil && agent.Discovery != nil {
		snap.Discovery = agent.Discovery.Clone()
	}
	if agent != nil && agent.EnrollmentID == enrollmentID {
		if agent.LastSeenAt != nil {
			snap.LastSeenAt = agent.LastSeenAt.UTC()
		}
		if agent.Observation != nil {
			snap.Observation = agent.Observation.Clone()
		}
	}
	return snap
}

// ListActiveAgentRuntimes reads all ACTIVE enrollments joined with persisted identity_agents observations.
func (s *MongoObservationStore) ListActiveAgentRuntimes(ctx context.Context) ([]domain.AgentRuntimeSnapshot, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"status": string(domain.EnrollmentActive)}}},
		{{Key: "$lookup", Value: bson.D{
			{Key: "from", Value: agentsCollectionName},
			{Key: "localField", Value: "agent_id"},
			{Key: "foreignField", Value: "_id"},
			{Key: "as", Value: "agent"},
		}}},
		{{Key: "$project", Value: bson.M{
			"enrollment_id": "$_id",
			"agent_id":      1,
			"agent":         bson.M{"$arrayElemAt": bson.A{"$agent", 0}},
		}}},
	}
	cursor, err := s.database.Collection(enrollmentsCollectionName).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, domain.ErrEnrollmentUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()

	var rows []struct {
		EnrollmentID string       `bson:"enrollment_id"`
		AgentID      string       `bson:"agent_id"`
		Agent        *agentRecord `bson:"agent"`
	}
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, domain.ErrEnrollmentUnavailable
	}

	out := make([]domain.AgentRuntimeSnapshot, 0, len(rows))
	for _, row := range rows {
		id, err := domain.ParseAgentID(row.AgentID)
		if err != nil {
			continue
		}
		out = append(out, buildAgentRuntimeSnapshot(id, row.EnrollmentID, row.Agent))
	}
	return out, nil
}

// MarkStaleAgents finds agents with an ACTIVE enrollment whose last_seen_at is older
// than cutoff and lifecycle_status != STALE, skipping any agent reported live across
// replicas via isLive, and atomically transitions them to STALE.
func (s *MongoObservationStore) MarkStaleAgents(
	ctx context.Context,
	cutoff, now time.Time,
	isLive func(context.Context, string) bool,
	limit int,
) ([]domain.StaleAgentRecord, error) {
	if limit <= 0 {
		limit = 200
	}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{
			"last_seen_at":     bson.M{"$lt": cutoff.UTC()},
			"lifecycle_status": bson.M{"$ne": domain.LifecycleStale},
		}}},
		{{Key: "$lookup", Value: bson.D{
			{Key: "from", Value: enrollmentsCollectionName},
			{Key: "let", Value: bson.M{"aid": "$_id"}},
			{Key: "pipeline", Value: mongo.Pipeline{
				{{Key: "$match", Value: bson.M{
					"$expr":  bson.M{"$eq": bson.A{"$agent_id", "$$aid"}},
					"status": string(domain.EnrollmentActive),
				}}},
				{{Key: "$limit", Value: 1}},
				{{Key: "$project", Value: bson.M{"_id": 1}}},
			}},
			{Key: "as", Value: "active_enrollment"},
		}}},
		{{Key: "$match", Value: bson.M{"active_enrollment.0": bson.M{"$exists": true}}}},
		{{Key: "$limit", Value: limit}},
		{{Key: "$project", Value: bson.M{"_id": 1, "last_seen_at": 1}}},
	}
	cursor, err := s.database.Collection(agentsCollectionName).Aggregate(ctx, pipeline)
	if err != nil {
		return nil, domain.ErrEnrollmentUnavailable
	}
	defer func() { _ = cursor.Close(ctx) }()

	var rows []struct {
		ID         string     `bson:"_id"`
		LastSeenAt *time.Time `bson:"last_seen_at"`
	}
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, domain.ErrEnrollmentUnavailable
	}
	if len(rows) == 0 {
		return nil, nil
	}

	nowUTC := now.UTC()
	stale := make([]domain.StaleAgentRecord, 0, len(rows))
	col := s.database.Collection(agentsCollectionName)
	for _, row := range rows {
		if isLive != nil && isLive(ctx, row.ID) {
			continue
		}
		// Atomic conditional transition prevents marking STALE if a heartbeat arrived concurrently.
		updateFilter := bson.M{
			"_id":              row.ID,
			"last_seen_at":     bson.M{"$lt": cutoff.UTC()},
			"lifecycle_status": bson.M{"$ne": domain.LifecycleStale},
		}
		update := bson.M{
			"$set": bson.M{
				"lifecycle_status": domain.LifecycleStale,
				"stale_since":      nowUTC,
			},
		}
		res, err := col.UpdateOne(ctx, updateFilter, update)
		if err != nil {
			return stale, domain.ErrEnrollmentUnavailable
		}
		if res.ModifiedCount > 0 {
			stale = append(stale, domain.StaleAgentRecord{
				AgentID:    row.ID,
				LastSeenAt: row.LastSeenAt,
				StaleSince: nowUTC,
			})
		}
	}
	return stale, nil
}
