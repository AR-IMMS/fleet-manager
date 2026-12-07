package mongodb

import (
	"context"
	"errors"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// MongoAgentRepository persists and reads first-class Fleet Agents.
type MongoAgentRepository struct {
	collection *mongo.Collection
}

var _ port.AgentReader = (*MongoAgentRepository)(nil)

// NewMongoAgentRepository creates a canonical Agent repository over identity_agents.
func NewMongoAgentRepository(database *mongo.Database) (*MongoAgentRepository, error) {
	if database == nil {
		return nil, fmt.Errorf("agent repository database is required")
	}
	return &MongoAgentRepository{collection: database.Collection(agentsCollectionName)}, nil
}

// GetByID returns a canonical Agent or domain.ErrEnrollmentNotFound.
func (r *MongoAgentRepository) GetByID(ctx context.Context, agentID domain.AgentID) (domain.Agent, error) {
	if !agentID.Valid() {
		return domain.Agent{}, domain.ErrInvalidAgentID
	}
	var found agentRecord
	err := r.collection.FindOne(ctx, bson.M{"_id": agentID.String()}).Decode(&found)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.Agent{}, domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return domain.Agent{}, domain.ErrIdentityUnavailable
	}
	parsedID, parseErr := domain.ParseAgentID(found.ID)
	if parseErr != nil || found.RegisteredAt.IsZero() {
		return domain.Agent{}, domain.ErrIdentityUnavailable
	}
	return domain.Agent{ID: parsedID, RegisteredAt: found.RegisteredAt}, nil
}

func (r *MongoAgentRepository) exists(ctx context.Context, agentID string) (bool, error) {
	count, err := r.collection.CountDocuments(ctx, bson.M{"_id": agentID})
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *MongoAgentRepository) insert(ctx context.Context, agent domain.Agent) error {
	if err := agent.Validate(); err != nil {
		return err
	}
	_, err := r.collection.InsertOne(ctx, agentRecord{
		ID:           agent.ID.String(),
		RegisteredAt: agent.RegisteredAt,
	})
	return err
}
