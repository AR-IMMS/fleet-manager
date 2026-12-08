package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const maxOptimisticRetries = 24

type deploymentDoc struct {
	DeploymentID   string                `bson:"_id"`
	IdempotencyKey string                `bson:"idempotency_key"`
	RequestHash    string                `bson:"request_hash"`
	RevisionID     string                `bson:"revision_id"`
	RevisionHash   string                `bson:"revision_hash"`
	ForceOverride  bool                  `bson:"force_override"`
	Status         string                `bson:"status"`
	Targets        []deploymentTargetDoc `bson:"targets"`
	Summary        deploymentSummaryDoc  `bson:"summary"`
	CreatedBy      string                `bson:"created_by"`
	CreatedAt      time.Time             `bson:"created_at"`
	UpdatedAt      time.Time             `bson:"updated_at"`
}

type deploymentTargetDoc struct {
	AgentID            string    `bson:"agent_id"`
	ManagedBy          string    `bson:"managed_by,omitempty"`
	State              string    `bson:"state"`
	SkipReason         string    `bson:"skip_reason,omitempty"`
	PreviousRevisionID string    `bson:"previous_revision_id,omitempty"`
	LastError          string    `bson:"last_error,omitempty"`
	UpdatedAt          time.Time `bson:"updated_at"`
}

type deploymentSummaryDoc struct {
	Total          int32 `bson:"total"`
	PendingOffline int32 `bson:"pending_offline"`
	InProgress     int32 `bson:"in_progress"`
	Effective      int32 `bson:"effective"`
	Failed         int32 `bson:"failed"`
	Skipped        int32 `bson:"skipped"`
}

// MongoDeploymentStore persists immutable-target bulk deployments in fleet_deployments.
type MongoDeploymentStore struct {
	col *mongo.Collection
}

// NewMongoDeploymentStore constructs a MongoDeploymentStore backed by fleet_deployments.
func NewMongoDeploymentStore(database *mongo.Database) (*MongoDeploymentStore, error) {
	if database == nil {
		return nil, errors.New("rollout mongodb database is required")
	}
	return &MongoDeploymentStore{col: database.Collection(deploymentsCollectionName)}, nil
}

// CreateOrGetByIdempotencyKey inserts a new Deployment or returns an existing one when
// both idempotency_key and canonical request_hash match (or ErrIdempotencyConflict on mismatch).
func (s *MongoDeploymentStore) CreateOrGetByIdempotencyKey(ctx context.Context, dep domain.Deployment) (domain.Deployment, bool, error) {
	if s == nil || s.col == nil {
		return domain.Deployment{}, false, domain.ErrStoreUnavailable
	}
	doc := toDeploymentDoc(dep)
	if _, err := s.col.InsertOne(ctx, doc); err != nil {
		if !mongo.IsDuplicateKeyError(err) {
			return domain.Deployment{}, false, fmt.Errorf("%w: insert deployment: %v", domain.ErrStoreUnavailable, err)
		}
		var existing deploymentDoc
		findErr := s.col.FindOne(ctx, bson.M{"idempotency_key": dep.IdempotencyKey}).Decode(&existing)
		if findErr != nil {
			if errors.Is(findErr, mongo.ErrNoDocuments) {
				return domain.Deployment{}, false, domain.ErrIdempotencyConflict
			}
			return domain.Deployment{}, false, fmt.Errorf("%w: fetch existing deployment: %v", domain.ErrStoreUnavailable, findErr)
		}
		if existing.RequestHash != dep.RequestHash {
			return domain.Deployment{}, false, domain.ErrIdempotencyConflict
		}
		return fromDeploymentDoc(existing), true, nil
	}
	return fromDeploymentDoc(doc), false, nil
}

// GetByID fetches one Deployment document by primary UUID key.
func (s *MongoDeploymentStore) GetByID(ctx context.Context, deploymentID string) (domain.Deployment, error) {
	if s == nil || s.col == nil {
		return domain.Deployment{}, domain.ErrStoreUnavailable
	}
	var doc deploymentDoc
	if err := s.col.FindOne(ctx, bson.M{"_id": deploymentID}).Decode(&doc); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Deployment{}, domain.ErrDeploymentNotFound
		}
		return domain.Deployment{}, fmt.Errorf("%w: get deployment: %v", domain.ErrStoreUnavailable, err)
	}
	return fromDeploymentDoc(doc), nil
}

// List returns cursor-paginated Deployments sorted by (created_at DESC, _id DESC).
func (s *MongoDeploymentStore) List(ctx context.Context, query port.DeploymentListQuery) (port.DeploymentPage, error) {
	if s == nil || s.col == nil {
		return port.DeploymentPage{}, domain.ErrStoreUnavailable
	}
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultDeploymentListLimit
	} else if limit > domain.MaxDeploymentListLimit {
		limit = domain.MaxDeploymentListLimit
	}

	filter := bson.M{}
	if query.Status != "" {
		filter["status"] = string(query.Status)
	}
	if query.Cursor != "" {
		cursorAt, cursorID, err := decodeDeploymentCursor(query.Cursor)
		if err != nil {
			return port.DeploymentPage{}, err
		}
		filter["$or"] = bson.A{
			bson.M{"created_at": bson.M{"$lt": cursorAt}},
			bson.M{"created_at": cursorAt, "_id": bson.M{"$lt": cursorID}},
		}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}).
		SetLimit(int64(limit + 1))

	cursor, err := s.col.Find(ctx, filter, opts)
	if err != nil {
		return port.DeploymentPage{}, fmt.Errorf("%w: list deployments: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []deploymentDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return port.DeploymentPage{}, fmt.Errorf("%w: decode deployments: %v", domain.ErrStoreUnavailable, err)
	}

	var nextCursor string
	if len(docs) > limit {
		docs = docs[:limit]
		last := docs[len(docs)-1]
		nextCursor = encodeDeploymentCursor(last.CreatedAt, last.DeploymentID)
	}

	items := make([]domain.Deployment, 0, len(docs))
	for _, doc := range docs {
		items = append(items, fromDeploymentDoc(doc))
	}
	return port.DeploymentPage{Items: items, NextCursor: nextCursor}, nil
}

// UpdateTarget updates one target's state inside a Deployment and recomputes summary/status
// using bounded optimistic concurrency retries on updated_at so concurrent fan-out updates never lose counts.
func (s *MongoDeploymentStore) UpdateTarget(
	ctx context.Context,
	deploymentID, agentID string,
	update port.DeploymentTargetUpdate,
) (domain.Deployment, bool, error) {
	if s == nil || s.col == nil {
		return domain.Deployment{}, false, domain.ErrStoreUnavailable
	}

	for attempt := 0; attempt < maxOptimisticRetries; attempt++ {
		var doc deploymentDoc
		if err := s.col.FindOne(ctx, bson.M{"_id": deploymentID}).Decode(&doc); err != nil {
			if errors.Is(err, mongo.ErrNoDocuments) {
				return domain.Deployment{}, false, domain.ErrDeploymentNotFound
			}
			return domain.Deployment{}, false, fmt.Errorf("%w: read deployment for update: %v", domain.ErrStoreUnavailable, err)
		}
		if update.OnlyIfRevisionHash != "" && doc.RevisionHash != update.OnlyIfRevisionHash {
			return fromDeploymentDoc(doc), false, nil
		}

		dep := fromDeploymentDoc(doc)
		targetIdx := -1
		for i := range dep.Targets {
			if dep.Targets[i].AgentID == agentID {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 {
			return domain.Deployment{}, false, domain.ErrDeploymentTargetNotFound
		}
		if update.OnlyIfCurrentState != "" && dep.Targets[targetIdx].State != update.OnlyIfCurrentState {
			return dep, false, nil
		}

		ts := nextMonotonicBSONTime(update.UpdatedAt, doc.UpdatedAt)
		dep.Targets[targetIdx].State = update.State
		if update.ManagedBy != "" {
			dep.Targets[targetIdx].ManagedBy = update.ManagedBy
		}
		dep.Targets[targetIdx].SkipReason = update.SkipReason
		if update.PreviousRevisionID != "" {
			dep.Targets[targetIdx].PreviousRevisionID = update.PreviousRevisionID
		}
		dep.Targets[targetIdx].LastError = update.LastError
		dep.Targets[targetIdx].UpdatedAt = ts

		dep.Summary, dep.Status = domain.ComputeDeploymentSummary(dep.Targets)
		dep.UpdatedAt = ts

		nextDoc := toDeploymentDoc(dep)
		res, err := s.col.ReplaceOne(ctx, bson.M{"_id": deploymentID, "updated_at": doc.UpdatedAt}, nextDoc)
		if err != nil {
			return domain.Deployment{}, false, fmt.Errorf("%w: update deployment target: %v", domain.ErrStoreUnavailable, err)
		}
		if res.MatchedCount == 1 {
			return fromDeploymentDoc(nextDoc), true, nil
		}
	}
	return domain.Deployment{}, false, fmt.Errorf("%w: concurrent deployment update contention exceeded", domain.ErrStoreUnavailable)
}

// FindPendingOfflineByAgentID returns all deployments waiting for agentID (newest first).
func (s *MongoDeploymentStore) FindPendingOfflineByAgentID(ctx context.Context, agentID string) ([]domain.Deployment, error) {
	if s == nil || s.col == nil {
		return nil, domain.ErrStoreUnavailable
	}
	filter := bson.M{
		"targets": bson.M{
			"$elemMatch": bson.M{
				"agent_id": agentID,
				"state":    string(domain.TargetStatePendingOffline),
			},
		},
	}
	opts := options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}})
	cursor, err := s.col.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("%w: query pending-offline deployments: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []deploymentDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("%w: decode pending-offline deployments: %v", domain.ErrStoreUnavailable, err)
	}
	out := make([]domain.Deployment, 0, len(docs))
	for _, doc := range docs {
		out = append(out, fromDeploymentDoc(doc))
	}
	return out, nil
}

func nextMonotonicBSONTime(requested, prev time.Time) time.Time {
	t := requested.UTC()
	if t.IsZero() {
		t = time.Now().UTC()
	}
	t = t.Truncate(time.Millisecond)
	prevMS := prev.UTC().Truncate(time.Millisecond)
	if !t.After(prevMS) {
		t = prevMS.Add(time.Millisecond)
	}
	return t
}

func encodeDeploymentCursor(createdAt time.Time, deploymentID string) string {
	payload := strconv.FormatInt(createdAt.UTC().UnixMilli(), 10) + "|" + deploymentID
	return base64.RawURLEncoding.EncodeToString([]byte(payload))
}

func decodeDeploymentCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: invalid deployment cursor", domain.ErrInvalidRequest)
	}
	msPart, idPart, ok := strings.Cut(string(raw), "|")
	if !ok || !domain.IsValidUUID(idPart) {
		return time.Time{}, "", fmt.Errorf("%w: invalid deployment cursor", domain.ErrInvalidRequest)
	}
	ms, err := strconv.ParseInt(msPart, 10, 64)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: invalid deployment cursor timestamp", domain.ErrInvalidRequest)
	}
	return time.UnixMilli(ms).UTC(), idPart, nil
}

func toDeploymentDoc(d domain.Deployment) deploymentDoc {
	targets := make([]deploymentTargetDoc, 0, len(d.Targets))
	for _, t := range d.Targets {
		targets = append(targets, deploymentTargetDoc{
			AgentID:            t.AgentID,
			ManagedBy:          string(t.ManagedBy),
			State:              string(t.State),
			SkipReason:         t.SkipReason,
			PreviousRevisionID: t.PreviousRevisionID,
			LastError:          t.LastError,
			UpdatedAt:          t.UpdatedAt.UTC().Truncate(time.Millisecond),
		})
	}
	return deploymentDoc{
		DeploymentID:   d.DeploymentID,
		IdempotencyKey: d.IdempotencyKey,
		RequestHash:    d.RequestHash,
		RevisionID:     d.RevisionID,
		RevisionHash:   d.RevisionHash,
		ForceOverride:  d.ForceOverride,
		Status:         string(d.Status),
		Targets:        targets,
		Summary: deploymentSummaryDoc{
			Total:          int32(d.Summary.Total),
			PendingOffline: int32(d.Summary.PendingOffline),
			InProgress:     int32(d.Summary.InProgress),
			Effective:      int32(d.Summary.Effective),
			Failed:         int32(d.Summary.Failed),
			Skipped:        int32(d.Summary.Skipped),
		},
		CreatedBy: d.CreatedBy,
		CreatedAt: d.CreatedAt.UTC().Truncate(time.Millisecond),
		UpdatedAt: d.UpdatedAt.UTC().Truncate(time.Millisecond),
	}
}

func fromDeploymentDoc(doc deploymentDoc) domain.Deployment {
	targets := make([]domain.DeploymentTarget, 0, len(doc.Targets))
	for _, t := range doc.Targets {
		targets = append(targets, domain.DeploymentTarget{
			AgentID:            t.AgentID,
			ManagedBy:          domain.ManagedBy(t.ManagedBy),
			State:              domain.TargetState(t.State),
			SkipReason:         t.SkipReason,
			PreviousRevisionID: t.PreviousRevisionID,
			LastError:          t.LastError,
			UpdatedAt:          t.UpdatedAt.UTC(),
		})
	}
	return domain.Deployment{
		DeploymentID:   doc.DeploymentID,
		IdempotencyKey: doc.IdempotencyKey,
		RequestHash:    doc.RequestHash,
		RevisionID:     doc.RevisionID,
		RevisionHash:   doc.RevisionHash,
		ForceOverride:  doc.ForceOverride,
		Status:         domain.DeploymentStatus(doc.Status),
		Summary: domain.DeploymentSummary{
			Total:          int(doc.Summary.Total),
			PendingOffline: int(doc.Summary.PendingOffline),
			InProgress:     int(doc.Summary.InProgress),
			Effective:      int(doc.Summary.Effective),
			Failed:         int(doc.Summary.Failed),
			Skipped:        int(doc.Summary.Skipped),
		},
		Targets:   targets,
		CreatedBy: doc.CreatedBy,
		CreatedAt: doc.CreatedAt.UTC(),
		UpdatedAt: doc.UpdatedAt.UTC(),
	}
}
