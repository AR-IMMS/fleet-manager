package mongodb

import (
	"context"
	"errors"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MongoDiscoveryStore persists agent discovery snapshots on identity_agents
// and provides enrollment node_id lookups for self-uninstall.
type MongoDiscoveryStore struct {
	database *mongo.Database
}

// NewMongoDiscoveryStore constructs a MongoDiscoveryStore.
func NewMongoDiscoveryStore(database *mongo.Database) *MongoDiscoveryStore {
	return &MongoDiscoveryStore{database: database}
}

// SaveDiscovery persists discovery metadata on identity_agents without clobbering observations.
func (s *MongoDiscoveryStore) SaveDiscovery(ctx context.Context, agentID domain.AgentID, discovery domain.AgentDiscovery) error {
	if !agentID.Valid() {
		return domain.ErrInvalidAgentID
	}
	now := discovery.ScannedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := s.database.Collection(agentsCollectionName).UpdateOne(
		ctx,
		bson.M{"_id": agentID.String()},
		bson.M{
			"$set": bson.M{
				"discovery": discovery,
			},
			"$setOnInsert": bson.M{
				"registered_at": now,
			},
		},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil {
		return domain.ErrEnrollmentUnavailable
	}
	return nil
}

// LoadAgentOS returns the agent's reported OS (lowercased) if available.
func (s *MongoDiscoveryStore) LoadAgentOS(ctx context.Context, agentID domain.AgentID) (string, error) {
	if !agentID.Valid() {
		return "", domain.ErrInvalidAgentID
	}
	var record agentRecord
	err := s.database.Collection(agentsCollectionName).FindOne(ctx, bson.M{"_id": agentID.String()}).Decode(&record)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	if err != nil {
		return "", domain.ErrEnrollmentUnavailable
	}
	if record.Observation != nil {
		return record.Observation.Description.OS, nil
	}
	return "", nil
}

// FindNodeIDByEnrollment resolves the node_id associated with an enrollment ID.
func (s *MongoDiscoveryStore) FindNodeIDByEnrollment(ctx context.Context, enrollmentID string) (string, error) {
	var rec enrollmentRecord
	err := s.database.Collection(enrollmentsCollectionName).FindOne(ctx, bson.M{"_id": enrollmentID}).Decode(&rec)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	if err != nil {
		return "", domain.ErrEnrollmentUnavailable
	}
	return rec.NodeID, nil
}
