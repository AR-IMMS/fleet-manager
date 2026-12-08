package mongodb

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const observationsCollectionName = "identity_latest_observations"

type observationRecord struct {
	EnrollmentID string             `bson:"_id"`
	AgentID      string             `bson:"agent_id"`
	Generation   uint64             `bson:"generation"`
	Evidence     domain.Observation `bson:"evidence"`
}

// MongoObservationStore owns bounded, normalized latest facts. It never stores
// raw messages, config bodies, errors, or credentials. No session is persisted.
type MongoObservationStore struct{ database *mongo.Database }

func NewMongoObservationStore(database *mongo.Database) *MongoObservationStore {
	return &MongoObservationStore{database: database}
}

func (s *MongoObservationStore) SaveObservation(ctx context.Context, id domain.AgentID, enrollment string, generation uint64, observation domain.Observation) (bool, error) {
	if !id.Valid() || !domain.IsValidUUIDv4(enrollment) || generation == 0 {
		return false, domain.ErrEnrollmentConflict
	}
	// Sequence numbers are connection-local; avoid BSON uint64 overflow. Persist
	// only the three known relevant capability bits, never arbitrary client bits.
	observation.Sequence = 0
	observation.AdvertisedCapabilities &= 0x2802
	filter := bson.M{
		"_id":      enrollment,
		"agent_id": id.String(),
		"$or": bson.A{
			bson.M{"generation": bson.M{"$lt": generation}},
			bson.M{"generation": bson.M{"$exists": false}},
		},
	}
	update := bson.M{"$set": bson.M{
		"agent_id":   id.String(),
		"generation": generation,
		"evidence":   observation,
	}}
	result, err := s.database.Collection(observationsCollectionName).UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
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

func (s *MongoObservationStore) LoadObservation(ctx context.Context, id domain.AgentID, enrollment string) (domain.Observation, uint64, bool, error) {
	var record observationRecord
	err := s.database.Collection(observationsCollectionName).FindOne(ctx, bson.M{"_id": enrollment, "agent_id": id.String()}).Decode(&record)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.Observation{}, 0, false, nil
	}
	if err != nil {
		return domain.Observation{}, 0, false, domain.ErrEnrollmentUnavailable
	}
	return record.Evidence, record.Generation, true, nil
}
