package mongodb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MongoAssignmentStore persists single-owner per-Agent configuration assignments.
type MongoAssignmentStore struct {
	collection *mongo.Collection
}

type assignmentDoc struct {
	AgentID            string     `bson:"_id"`
	EnrollmentID       string     `bson:"enrollment_id"`
	ManagedBy          string     `bson:"managed_by"`
	OwnerID            string     `bson:"owner_id,omitempty"`
	DesiredRevisionID  string     `bson:"desired_revision_id,omitempty"`
	DesiredHash        string     `bson:"desired_hash,omitempty"`
	PreviousRevisionID string     `bson:"previous_revision_id,omitempty"`
	ReportedHash       string     `bson:"reported_hash,omitempty"`
	EffectiveHash      string     `bson:"effective_hash,omitempty"`
	ReportedStatus     string     `bson:"reported_status,omitempty"`
	ReportedHealthy    bool       `bson:"reported_healthy,omitempty"`
	State              string     `bson:"state"`
	LastError          string     `bson:"last_error,omitempty"`
	UpdatedBy          string     `bson:"updated_by"`
	UpdatedAt          time.Time  `bson:"updated_at"`
	EffectiveAt        *time.Time `bson:"effective_at,omitempty"`
	Version            int64      `bson:"version,omitempty"`
}

// NewMongoAssignmentStore constructs a MongoDB-backed AssignmentStore.
func NewMongoAssignmentStore(database *mongo.Database) (*MongoAssignmentStore, error) {
	if database == nil {
		return nil, errors.New("rollout database handle is required")
	}
	return &MongoAssignmentStore{
		collection: database.Collection(assignmentsCollectionName),
	}, nil
}

// GetByAgentID fetches the single assignment owned by an Agent UUID.
func (s *MongoAssignmentStore) GetByAgentID(ctx context.Context, agentID string) (domain.Assignment, error) {
	var doc assignmentDoc
	err := s.collection.FindOne(ctx, bson.M{"_id": agentID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Assignment{}, domain.ErrAssignmentNotFound
		}
		return domain.Assignment{}, fmt.Errorf("%w: read agent assignment: %v", domain.ErrStoreUnavailable, err)
	}
	return fromAssignmentDoc(doc), nil
}

// Upsert persists or replaces the single assignment document keyed by _id (agent_id)
// using optimistic CAS on the monotonic version field.
func (s *MongoAssignmentStore) Upsert(ctx context.Context, assignment domain.Assignment) error {
	assignment.State = assignment.DeriveState()
	doc := toAssignmentDoc(assignment)
	if assignment.Version <= 0 {
		doc.Version = 1
		filter := bson.M{
			"_id": doc.AgentID,
			"$or": bson.A{
				bson.M{"version": bson.M{"$exists": false}},
				bson.M{"version": int64(0)},
			},
		}
		opts := options.Replace().SetUpsert(true)
		if _, err := s.collection.ReplaceOne(ctx, filter, doc, opts); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return domain.ErrAssignmentVersionConflict
			}
			return fmt.Errorf("%w: upsert agent assignment: %v", domain.ErrStoreUnavailable, err)
		}
		return nil
	}

	expectedVersion := assignment.Version
	doc.Version = expectedVersion + 1
	filter := bson.M{
		"_id":     doc.AgentID,
		"version": expectedVersion,
	}
	res, err := s.collection.ReplaceOne(ctx, filter, doc, options.Replace().SetUpsert(false))
	if err != nil {
		return fmt.Errorf("%w: upsert agent assignment: %v", domain.ErrStoreUnavailable, err)
	}
	if res.MatchedCount == 0 {
		return domain.ErrAssignmentVersionConflict
	}
	return nil
}

// ListPolicyManaged returns all Assignments currently owned by POLICY authority.
func (s *MongoAssignmentStore) ListPolicyManaged(ctx context.Context) ([]domain.Assignment, error) {
	return s.findMany(ctx, bson.M{"managed_by": string(domain.ManagedByPolicy)})
}

// ListPending returns all Assignments currently in PENDING derived state.
func (s *MongoAssignmentStore) ListPending(ctx context.Context) ([]domain.Assignment, error) {
	return s.findMany(ctx, bson.M{"state": string(domain.AssignmentStatePending)})
}

// FindByAgentIDs returns Assignments keyed by agent_id for dynamic Deployment hydration.
func (s *MongoAssignmentStore) FindByAgentIDs(ctx context.Context, agentIDs []string) (map[string]domain.Assignment, error) {
	if len(agentIDs) == 0 {
		return map[string]domain.Assignment{}, nil
	}
	items, err := s.findMany(ctx, bson.M{"_id": bson.M{"$in": agentIDs}})
	if err != nil {
		return nil, err
	}
	out := make(map[string]domain.Assignment, len(items))
	for _, item := range items {
		out[item.AgentID] = item
	}
	return out, nil
}

func (s *MongoAssignmentStore) findMany(ctx context.Context, filter bson.M) ([]domain.Assignment, error) {
	cursor, err := s.collection.Find(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("%w: query assignments: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []assignmentDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("%w: decode assignments: %v", domain.ErrStoreUnavailable, err)
	}
	out := make([]domain.Assignment, 0, len(docs))
	for _, doc := range docs {
		out = append(out, fromAssignmentDoc(doc))
	}
	return out, nil
}

func toAssignmentDoc(a domain.Assignment) assignmentDoc {
	var effAt *time.Time
	if !a.EffectiveAt.IsZero() {
		t := a.EffectiveAt.UTC().Truncate(time.Millisecond)
		effAt = &t
	}
	reportedStatus := a.ReportedStatus
	if reportedStatus == "" {
		reportedStatus = "UNSET"
	}
	return assignmentDoc{
		AgentID:            a.AgentID,
		EnrollmentID:       a.EnrollmentID,
		ManagedBy:          string(a.ManagedBy),
		OwnerID:            a.OwnerID,
		DesiredRevisionID:  a.DesiredRevisionID,
		DesiredHash:        a.DesiredHash,
		PreviousRevisionID: a.PreviousRevisionID,
		ReportedHash:       a.ReportedHash,
		EffectiveHash:      a.EffectiveHash,
		ReportedStatus:     reportedStatus,
		ReportedHealthy:    a.ReportedHealthy,
		State:              string(a.DeriveState()),
		LastError:          a.LastError,
		UpdatedBy:          a.UpdatedBy,
		UpdatedAt:          a.UpdatedAt.UTC().Truncate(time.Millisecond),
		EffectiveAt:        effAt,
		Version:            a.Version,
	}
}

func fromAssignmentDoc(doc assignmentDoc) domain.Assignment {
	var effAt time.Time
	if doc.EffectiveAt != nil {
		effAt = doc.EffectiveAt.UTC()
	}
	reportedStatus := doc.ReportedStatus
	if reportedStatus == "" {
		reportedStatus = "UNSET"
	}
	a := domain.Assignment{
		AgentID:            doc.AgentID,
		EnrollmentID:       doc.EnrollmentID,
		ManagedBy:          domain.ManagedBy(doc.ManagedBy),
		OwnerID:            doc.OwnerID,
		DesiredRevisionID:  doc.DesiredRevisionID,
		DesiredHash:        doc.DesiredHash,
		PreviousRevisionID: doc.PreviousRevisionID,
		ReportedHash:       doc.ReportedHash,
		EffectiveHash:      doc.EffectiveHash,
		ReportedStatus:     reportedStatus,
		ReportedHealthy:    doc.ReportedHealthy,
		LastError:          doc.LastError,
		UpdatedBy:          doc.UpdatedBy,
		UpdatedAt:          doc.UpdatedAt.UTC(),
		EffectiveAt:        effAt,
		Version:            doc.Version,
	}
	a.State = a.DeriveState()
	return a
}
