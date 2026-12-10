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
	State              string     `bson:"state"`
	LastError          string     `bson:"last_error,omitempty"`
	UpdatedBy          string     `bson:"updated_by"`
	UpdatedAt          time.Time  `bson:"updated_at"`
	EffectiveAt        *time.Time `bson:"effective_at,omitempty"`
	DriftFailures      int32      `bson:"drift_failures,omitempty"`
	LastDriftAt        *time.Time `bson:"last_drift_at,omitempty"`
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
	cursor, err := s.collection.Find(ctx, bson.M{"managed_by": string(domain.ManagedByPolicy)})
	if err != nil {
		return nil, fmt.Errorf("%w: list policy assignments: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []assignmentDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("%w: decode policy assignments: %v", domain.ErrStoreUnavailable, err)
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
	var driftAt *time.Time
	if !a.LastDriftAt.IsZero() {
		t := a.LastDriftAt.UTC().Truncate(time.Millisecond)
		driftAt = &t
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
		State:              string(a.State),
		LastError:          a.LastError,
		UpdatedBy:          a.UpdatedBy,
		UpdatedAt:          a.UpdatedAt.UTC().Truncate(time.Millisecond),
		EffectiveAt:        effAt,
		DriftFailures:      int32(a.DriftFailures),
		LastDriftAt:        driftAt,
		Version:            a.Version,
	}
}

func fromAssignmentDoc(doc assignmentDoc) domain.Assignment {
	var effAt time.Time
	if doc.EffectiveAt != nil {
		effAt = doc.EffectiveAt.UTC()
	}
	var driftAt time.Time
	if doc.LastDriftAt != nil {
		driftAt = doc.LastDriftAt.UTC()
	}
	return domain.Assignment{
		AgentID:            doc.AgentID,
		EnrollmentID:       doc.EnrollmentID,
		ManagedBy:          domain.ManagedBy(doc.ManagedBy),
		OwnerID:            doc.OwnerID,
		DesiredRevisionID:  doc.DesiredRevisionID,
		DesiredHash:        doc.DesiredHash,
		PreviousRevisionID: doc.PreviousRevisionID,
		ReportedHash:       doc.ReportedHash,
		EffectiveHash:      doc.EffectiveHash,
		State:              domain.AssignmentState(doc.State),
		LastError:          doc.LastError,
		UpdatedBy:          doc.UpdatedBy,
		UpdatedAt:          doc.UpdatedAt.UTC(),
		EffectiveAt:        effAt,
		DriftFailures:      int(doc.DriftFailures),
		LastDriftAt:        driftAt,
		Version:            doc.Version,
	}
}
