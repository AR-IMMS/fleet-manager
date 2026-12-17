// Package mongodb persists durable restart operations, idempotency keys, and cooldown history.
package mongodb

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const restartOperationsCollection = "fleet_restart_operations"

// InitializeSchema creates fleet_restart_operations with strict indexes idempotently.
func InitializeSchema(ctx context.Context, database *mongo.Database) error {
	if ctx == nil {
		return errors.New("operations schema context is required")
	}
	if database == nil {
		return errors.New("operations schema database is required")
	}
	if err := database.CreateCollection(ctx, restartOperationsCollection); err != nil {
		var cmdErr mongo.CommandError
		if !errors.As(err, &cmdErr) || cmdErr.Code != 48 {
			return fmt.Errorf("create operations collection %q: %w", restartOperationsCollection, err)
		}
	}
	indexes := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "idempotency_key", Value: 1}},
			Options: options.Index().SetName("ux_restart_ops_idempotency").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "agent_id", Value: 1}, {Key: "requested_at", Value: -1}},
			Options: options.Index().SetName("ix_restart_ops_agent_requested"),
		},
		{
			Keys:    bson.D{{Key: "agent_id", Value: 1}, {Key: "status", Value: 1}},
			Options: options.Index().SetName("ix_restart_ops_agent_status"),
		},
	}
	if _, err := database.Collection(restartOperationsCollection).Indexes().CreateMany(ctx, indexes); err != nil {
		return fmt.Errorf("create operations %q indexes: %w", restartOperationsCollection, err)
	}
	if err := initializePackageSchemas(ctx, database); err != nil {
		return err
	}
	return nil
}

// MongoRestartOperationStore stores RestartOperation records in MongoDB.
type MongoRestartOperationStore struct {
	collection *mongo.Collection
}

type restartOperationDoc struct {
	OperationID               string     `bson:"_id"`
	OperationType             string     `bson:"operation_type,omitempty"`
	AgentID                   string     `bson:"agent_id"`
	IdempotencyKey            string     `bson:"idempotency_key"`
	ActorID                   string     `bson:"actor_id"`
	Status                    string     `bson:"status"`
	PreviousStartTimeUnixNano int64      `bson:"previous_start_time_unix_nano"`
	NewStartTimeUnixNano      int64      `bson:"new_start_time_unix_nano"`
	RequestedAt               time.Time  `bson:"requested_at"`
	VerifyDeadline            time.Time  `bson:"verify_deadline"`
	VerifiedAt                *time.Time `bson:"verified_at,omitempty"`
	LastError                 string     `bson:"last_error,omitempty"`
	PackageName               string     `bson:"package_name,omitempty"`
	PreviousVersion           string     `bson:"previous_version,omitempty"`
	TargetVersion             string     `bson:"target_version,omitempty"`
	NewVersion                string     `bson:"new_version,omitempty"`
	TargetSHA256              string     `bson:"target_sha256,omitempty"`
	PackageStatus             string     `bson:"package_status,omitempty"`
	RolledBack                bool       `bson:"rolled_back,omitempty"`
}

// NewMongoRestartOperationStore constructs a MongoDB-backed RestartOperationStore.
func NewMongoRestartOperationStore(database *mongo.Database) (*MongoRestartOperationStore, error) {
	if database == nil {
		return nil, errors.New("operations database handle is required")
	}
	return &MongoRestartOperationStore{
		collection: database.Collection(restartOperationsCollection),
	}, nil
}

// GetByID fetches a restart operation by operation_id.
func (s *MongoRestartOperationStore) GetByID(ctx context.Context, operationID string) (domain.RestartOperation, error) {
	var doc restartOperationDoc
	err := s.collection.FindOne(ctx, bson.M{"_id": operationID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.RestartOperation{}, domain.ErrOperationNotFound
		}
		return domain.RestartOperation{}, fmt.Errorf("%w: get restart operation: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return fromRestartDoc(doc), nil
}

// GetByIdempotencyKey finds an existing operation for Idempotency-Key deduplication.
func (s *MongoRestartOperationStore) GetByIdempotencyKey(ctx context.Context, idempotencyKey string) (domain.RestartOperation, bool, error) {
	var doc restartOperationDoc
	err := s.collection.FindOne(ctx, bson.M{"idempotency_key": idempotencyKey}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.RestartOperation{}, false, nil
		}
		return domain.RestartOperation{}, false, fmt.Errorf("%w: lookup idempotency key: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return fromRestartDoc(doc), true, nil
}

// LatestForAgent returns the most recently requested RestartOperation for cooldown evaluation.
func (s *MongoRestartOperationStore) LatestForAgent(ctx context.Context, agentID string) (domain.RestartOperation, bool, error) {
	opts := options.FindOne().SetSort(bson.D{{Key: "requested_at", Value: -1}})
	var doc restartOperationDoc
	err := s.collection.FindOne(ctx, bson.M{"agent_id": agentID}, opts).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.RestartOperation{}, false, nil
		}
		return domain.RestartOperation{}, false, fmt.Errorf("%w: lookup latest agent restart: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return fromRestartDoc(doc), true, nil
}

// CreatePending inserts a new PENDING RestartOperation.
func (s *MongoRestartOperationStore) CreatePending(ctx context.Context, op domain.RestartOperation) error {
	doc := toRestartDoc(op)
	if _, err := s.collection.InsertOne(ctx, doc); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return domain.ErrIdempotencyConflict
		}
		return fmt.Errorf("%w: insert restart operation: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return nil
}

// UpdateVerification updates verification status and timestamps on an existing operation.
func (s *MongoRestartOperationStore) UpdateVerification(ctx context.Context, op domain.RestartOperation) error {
	doc := toRestartDoc(op)
	update := bson.M{"$set": bson.M{
		"status":                        doc.Status,
		"previous_start_time_unix_nano": doc.PreviousStartTimeUnixNano,
		"new_start_time_unix_nano":      doc.NewStartTimeUnixNano,
		"verified_at":                   doc.VerifiedAt,
		"last_error":                    doc.LastError,
		"new_version":                   doc.NewVersion,
		"package_status":                doc.PackageStatus,
		"rolled_back":                   doc.RolledBack,
	}}
	res, err := s.collection.UpdateByID(ctx, doc.OperationID, update)
	if err != nil {
		return fmt.Errorf("%w: update restart operation: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	if res.MatchedCount == 0 {
		return domain.ErrOperationNotFound
	}
	return nil
}

// FindPendingByAgent returns PENDING restart operations for an agent.
func (s *MongoRestartOperationStore) FindPendingByAgent(ctx context.Context, agentID string) ([]domain.RestartOperation, error) {
	cursor, err := s.collection.Find(ctx, bson.M{"agent_id": agentID, "status": string(domain.RestartStatusPending)})
	if err != nil {
		return nil, fmt.Errorf("%w: find pending restart operations: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var out []domain.RestartOperation
	for cursor.Next(ctx) {
		var doc restartOperationDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("%w: decode pending restart operation: %v", domain.ErrOperationsStoreUnavailable, err)
		}
		out = append(out, fromRestartDoc(doc))
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate pending restart operations: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return out, nil
}

func safeNanoToInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

func safeInt64ToNano(v int64) uint64 {
	if v <= 0 {
		return 0
	}
	return uint64(v)
}

func toRestartDoc(op domain.RestartOperation) restartOperationDoc {
	var verified *time.Time
	if !op.VerifiedAt.IsZero() {
		t := op.VerifiedAt.UTC().Truncate(time.Millisecond)
		verified = &t
	}
	return restartOperationDoc{
		OperationID:               op.OperationID,
		OperationType:             string(op.EffectiveType()),
		AgentID:                   op.AgentID,
		IdempotencyKey:            op.IdempotencyKey,
		ActorID:                   op.ActorID,
		Status:                    string(op.Status),
		PreviousStartTimeUnixNano: safeNanoToInt64(op.PreviousStartTimeUnixNano),
		NewStartTimeUnixNano:      safeNanoToInt64(op.NewStartTimeUnixNano),
		RequestedAt:               op.RequestedAt.UTC().Truncate(time.Millisecond),
		VerifyDeadline:            op.VerifyDeadline.UTC().Truncate(time.Millisecond),
		VerifiedAt:                verified,
		LastError:                 domain.RedactText(op.LastError),
		PackageName:               op.PackageName,
		PreviousVersion:           op.PreviousVersion,
		TargetVersion:             op.TargetVersion,
		NewVersion:                op.NewVersion,
		TargetSHA256:              op.TargetSHA256,
		PackageStatus:             string(op.PackageStatus),
		RolledBack:                op.RolledBack,
	}
}

func fromRestartDoc(doc restartOperationDoc) domain.RestartOperation {
	var verified time.Time
	if doc.VerifiedAt != nil {
		verified = doc.VerifiedAt.UTC()
	}
	opType := domain.OperationType(doc.OperationType)
	if opType == "" {
		opType = domain.OperationTypeCollectorRestart
	}
	return domain.RestartOperation{
		OperationID:               doc.OperationID,
		OperationType:             opType,
		AgentID:                   doc.AgentID,
		IdempotencyKey:            doc.IdempotencyKey,
		ActorID:                   doc.ActorID,
		Status:                    domain.RestartStatus(doc.Status),
		PreviousStartTimeUnixNano: safeInt64ToNano(doc.PreviousStartTimeUnixNano),
		NewStartTimeUnixNano:      safeInt64ToNano(doc.NewStartTimeUnixNano),
		RequestedAt:               doc.RequestedAt.UTC(),
		VerifyDeadline:            doc.VerifyDeadline.UTC(),
		VerifiedAt:                verified,
		LastError:                 doc.LastError,
		PackageName:               doc.PackageName,
		PreviousVersion:           doc.PreviousVersion,
		TargetVersion:             doc.TargetVersion,
		NewVersion:                doc.NewVersion,
		TargetSHA256:              doc.TargetSHA256,
		PackageStatus:             domain.PackageStatus(doc.PackageStatus),
		RolledBack:                doc.RolledBack,
	}
}
