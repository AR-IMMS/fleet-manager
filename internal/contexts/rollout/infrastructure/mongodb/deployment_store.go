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

const deploymentTargetBatchSize = 500

type deploymentDoc struct {
	DeploymentID            string                `bson:"_id"`
	IdempotencyKey          string                `bson:"idempotency_key"`
	RequestHash             string                `bson:"request_hash"`
	ConfigID                string                `bson:"config_id,omitempty"`
	RevisionID              string                `bson:"revision_id"`
	RevisionVersion         int32                 `bson:"revision_version,omitempty"`
	RevisionHash            string                `bson:"revision_hash"`
	ForceOverride           bool                  `bson:"force_override"`
	Status                  string                `bson:"status"`
	Strategy                string                `bson:"strategy,omitempty"`
	CanaryPercent           uint32                `bson:"canary_percent,omitempty"`
	WaveSize                uint32                `bson:"wave_size,omitempty"`
	FailureThresholdPercent uint32                `bson:"failure_threshold_percent,omitempty"`
	AutoRollback            bool                  `bson:"auto_rollback,omitempty"`
	ScheduledAt             *time.Time            `bson:"scheduled_at,omitempty"`
	CurrentWave             int                   `bson:"current_wave,omitempty"`
	TotalWaves              int                   `bson:"total_waves,omitempty"`
	PausedReason            string                `bson:"paused_reason,omitempty"`
	Targets                 []deploymentTargetDoc `bson:"targets,omitempty"`
	Summary                 deploymentSummaryDoc  `bson:"summary"`
	CreatedBy               string                `bson:"created_by"`
	CreatedAt               time.Time             `bson:"created_at"`
	UpdatedAt               time.Time             `bson:"updated_at"`
}

type deploymentTargetDoc struct {
	ID                 string    `bson:"_id,omitempty"`
	DeploymentID       string    `bson:"deployment_id,omitempty"`
	AgentID            string    `bson:"agent_id"`
	ManagedBy          string    `bson:"managed_by,omitempty"`
	State              string    `bson:"state"`
	SkipReason         string    `bson:"skip_reason,omitempty"`
	PreviousRevisionID string    `bson:"previous_revision_id,omitempty"`
	LastError          string    `bson:"last_error,omitempty"`
	WaveIndex          int       `bson:"wave_index,omitempty"`
	UpdatedAt          time.Time `bson:"updated_at"`
}

type deploymentSummaryDoc struct {
	Total      int32 `bson:"total"`
	Queued     int32 `bson:"queued"`
	Dispatched int32 `bson:"dispatched"`
	Skipped    int32 `bson:"skipped"`
}

// MongoDeploymentStore persists bulk deployments in fleet_deployments and
// individual target states in fleet_deployment_targets for contention-free updates.
type MongoDeploymentStore struct {
	col        *mongo.Collection
	targetsCol *mongo.Collection
}

// NewMongoDeploymentStore constructs a MongoDeploymentStore backed by fleet_deployments
// and fleet_deployment_targets.
func NewMongoDeploymentStore(database *mongo.Database) (*MongoDeploymentStore, error) {
	if database == nil {
		return nil, errors.New("rollout mongodb database is required")
	}
	return &MongoDeploymentStore{
		col:        database.Collection(deploymentsCollectionName),
		targetsCol: database.Collection(deploymentTargetsCollectionName),
	}, nil
}

// CreateOrGetByIdempotencyKey inserts a new Deployment metadata record and its
// decoupled target documents, or returns an existing matching deployment.
func (s *MongoDeploymentStore) CreateOrGetByIdempotencyKey(ctx context.Context, dep domain.Deployment) (domain.Deployment, bool, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
		return domain.Deployment{}, false, domain.ErrStoreUnavailable
	}
	doc := toDeploymentHeaderDoc(dep)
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
		targets, loadErr := s.loadTargetsForDeployment(ctx, existing.DeploymentID, existing.Targets)
		if loadErr != nil {
			return domain.Deployment{}, false, loadErr
		}
		return fromDeploymentDocWithTargets(existing, targets), true, nil
	}

	if err := s.insertTargetsBatched(ctx, dep.DeploymentID, dep.Targets); err != nil {
		_, _ = s.targetsCol.DeleteMany(ctx, bson.M{"deployment_id": dep.DeploymentID})
		_, _ = s.col.DeleteOne(ctx, bson.M{"_id": dep.DeploymentID})
		return domain.Deployment{}, false, err
	}
	return dep, false, nil
}

// GetByID fetches one Deployment document and its decoupled targets.
func (s *MongoDeploymentStore) GetByID(ctx context.Context, deploymentID string) (domain.Deployment, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
		return domain.Deployment{}, domain.ErrStoreUnavailable
	}
	var doc deploymentDoc
	if err := s.col.FindOne(ctx, bson.M{"_id": deploymentID}).Decode(&doc); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Deployment{}, domain.ErrDeploymentNotFound
		}
		return domain.Deployment{}, fmt.Errorf("%w: get deployment: %v", domain.ErrStoreUnavailable, err)
	}
	targets, err := s.loadTargetsForDeployment(ctx, doc.DeploymentID, doc.Targets)
	if err != nil {
		return domain.Deployment{}, err
	}
	return fromDeploymentDocWithTargets(doc, targets), nil
}

// List returns cursor-paginated Deployments sorted by (created_at DESC, _id DESC).
func (s *MongoDeploymentStore) List(ctx context.Context, query port.DeploymentListQuery) (port.DeploymentPage, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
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
	if query.ConfigID != "" {
		filter["config_id"] = query.ConfigID
	}
	if query.RevisionID != "" {
		filter["revision_id"] = query.RevisionID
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

	targetsByDep, err := s.loadTargetsForDeployments(ctx, docs)
	if err != nil {
		return port.DeploymentPage{}, err
	}

	items := make([]domain.Deployment, 0, len(docs))
	for _, doc := range docs {
		targets := targetsByDep[doc.DeploymentID]
		if len(targets) == 0 && len(doc.Targets) > 0 {
			targets = fromTargetDocs(doc.Targets)
		}
		items = append(items, fromDeploymentDocWithTargets(doc, targets))
	}
	return port.DeploymentPage{Items: items, NextCursor: nextCursor}, nil
}

// UpdateTarget atomically updates one target in fleet_deployment_targets and adjusts
// summary counters on fleet_deployments with $inc without rewriting target arrays.
func (s *MongoDeploymentStore) UpdateTarget(
	ctx context.Context,
	deploymentID, agentID string,
	update port.DeploymentTargetUpdate,
) (domain.Deployment, bool, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
		return domain.Deployment{}, false, domain.ErrStoreUnavailable
	}

	ts := update.UpdatedAt.UTC().Truncate(time.Millisecond)
	if ts.IsZero() {
		ts = time.Now().UTC().Truncate(time.Millisecond)
	}
	targetID := deploymentTargetKey(deploymentID, agentID)
	filter := bson.M{"_id": targetID}
	if update.OnlyIfCurrentState != "" {
		filter["state"] = string(update.OnlyIfCurrentState)
	}

	setFields := bson.M{
		"state":      string(update.State),
		"updated_at": ts,
	}
	unsetFields := bson.M{}
	if update.ManagedBy != "" {
		setFields["managed_by"] = string(update.ManagedBy)
	}
	if update.SkipReason != "" {
		setFields["skip_reason"] = update.SkipReason
	} else {
		unsetFields["skip_reason"] = ""
	}
	if update.PreviousRevisionID != "" {
		setFields["previous_revision_id"] = update.PreviousRevisionID
	}
	if update.LastError != "" {
		setFields["last_error"] = update.LastError
	} else {
		unsetFields["last_error"] = ""
	}
	updateDoc := bson.M{"$set": setFields}
	if len(unsetFields) > 0 {
		updateDoc["$unset"] = unsetFields
	}

	var prev deploymentTargetDoc
	err := s.targetsCol.FindOneAndUpdate(
		ctx,
		filter,
		updateDoc,
		options.FindOneAndUpdate().SetReturnDocument(options.Before),
	).Decode(&prev)
	if err != nil {
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Deployment{}, false, fmt.Errorf("%w: update deployment target: %v", domain.ErrStoreUnavailable, err)
		}
		var existing deploymentTargetDoc
		checkErr := s.targetsCol.FindOne(ctx, bson.M{"_id": targetID}).Decode(&existing)
		if checkErr == nil {
			dep, getErr := s.GetByID(ctx, deploymentID)
			if getErr != nil {
				return domain.Deployment{}, false, getErr
			}
			return dep, false, nil
		}
		if !errors.Is(checkErr, mongo.ErrNoDocuments) {
			return domain.Deployment{}, false, fmt.Errorf("%w: inspect deployment target: %v", domain.ErrStoreUnavailable, checkErr)
		}
		if count, countErr := s.col.CountDocuments(ctx, bson.M{"_id": deploymentID}); countErr == nil && count == 0 {
			return domain.Deployment{}, false, domain.ErrDeploymentNotFound
		}
		return domain.Deployment{}, false, domain.ErrDeploymentTargetNotFound
	}

	incFields := bson.M{}
	if prev.State != string(update.State) {
		if prevField := summaryStateField(domain.TargetState(prev.State)); prevField != "" {
			incFields[prevField] = int32(-1)
		}
		if nextField := summaryStateField(update.State); nextField != "" {
			incFields[nextField] = int32(1)
		}
	}
	headerUpdate := bson.M{"$max": bson.M{"updated_at": ts}}
	if len(incFields) > 0 {
		headerUpdate["$inc"] = incFields
	}

	var updatedHeader deploymentDoc
	if err := s.col.FindOneAndUpdate(
		ctx,
		bson.M{"_id": deploymentID},
		headerUpdate,
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&updatedHeader); err != nil {
		return domain.Deployment{}, false, fmt.Errorf("%w: update deployment summary: %v", domain.ErrStoreUnavailable, err)
	}

	if updatedHeader.Summary.Queued == 0 && updatedHeader.Status == string(domain.DeploymentStatusInProgress) {
		finalStatus := domain.DeploymentStatusCompleted
		if updatedHeader.Summary.Skipped > 0 {
			finalStatus = domain.DeploymentStatusCompletedWithFailures
		}
		updatedHeader.Status = string(finalStatus)
		_, _ = s.col.UpdateOne(
			ctx,
			bson.M{"_id": deploymentID, "summary.queued": int32(0)},
			bson.M{"$set": bson.M{"status": string(finalStatus)}},
		)
	}

	updatedTarget := deploymentTargetDoc{
		AgentID:            agentID,
		ManagedBy:          firstNonEmpty(string(update.ManagedBy), prev.ManagedBy),
		State:              string(update.State),
		SkipReason:         update.SkipReason,
		PreviousRevisionID: firstNonEmpty(update.PreviousRevisionID, prev.PreviousRevisionID),
		LastError:          update.LastError,
		WaveIndex:          prev.WaveIndex,
		UpdatedAt:          ts,
	}
	return fromDeploymentDocWithTargets(updatedHeader, fromTargetDocs([]deploymentTargetDoc{updatedTarget})), true, nil
}

// ListActiveStaged returns SCHEDULED deployments, multi-wave IN_PROGRESS deployments,
// and single-wave IN_PROGRESS deployments with auto_rollback enabled.
func (s *MongoDeploymentStore) ListActiveStaged(ctx context.Context) ([]domain.Deployment, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
		return nil, domain.ErrStoreUnavailable
	}
	filter := bson.M{
		"$or": bson.A{
			bson.M{"status": string(domain.DeploymentStatusScheduled)},
			bson.M{"status": string(domain.DeploymentStatusInProgress), "total_waves": bson.M{"$gt": 1}},
			bson.M{"status": string(domain.DeploymentStatusInProgress), "auto_rollback": true},
		},
	}
	cursor, err := s.col.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}}).SetLimit(100))
	if err != nil {
		return nil, fmt.Errorf("%w: list active staged deployments: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []deploymentDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("%w: decode staged deployments: %v", domain.ErrStoreUnavailable, err)
	}
	targetsByDep, err := s.loadTargetsForDeployments(ctx, docs)
	if err != nil {
		return nil, err
	}
	items := make([]domain.Deployment, 0, len(docs))
	for _, doc := range docs {
		targets := targetsByDep[doc.DeploymentID]
		if len(targets) == 0 && len(doc.Targets) > 0 {
			targets = fromTargetDocs(doc.Targets)
		}
		items = append(items, fromDeploymentDocWithTargets(doc, targets))
	}
	return items, nil
}

// UpdateDeploymentProgress persists status, wave pointer, and optional pause/rollback reason.
func (s *MongoDeploymentStore) UpdateDeploymentProgress(
	ctx context.Context,
	deploymentID string,
	status domain.DeploymentStatus,
	currentWave int,
	pausedReason string,
	updatedAt time.Time,
) error {
	if s == nil || s.col == nil {
		return domain.ErrStoreUnavailable
	}
	ts := updatedAt.UTC().Truncate(time.Millisecond)
	if ts.IsZero() {
		ts = time.Now().UTC().Truncate(time.Millisecond)
	}
	setFields := bson.M{
		"status":       string(status),
		"current_wave": currentWave,
		"updated_at":   ts,
	}
	update := bson.M{"$set": setFields}
	if pausedReason != "" {
		setFields["paused_reason"] = pausedReason
	} else {
		update["$unset"] = bson.M{"paused_reason": ""}
	}
	res, err := s.col.UpdateOne(ctx, bson.M{"_id": deploymentID}, update)
	if err != nil {
		return fmt.Errorf("%w: update deployment progress: %v", domain.ErrStoreUnavailable, err)
	}
	if res.MatchedCount == 0 {
		return domain.ErrDeploymentNotFound
	}
	return nil
}

// CompareAndUpdateProgress updates deployment status/current_wave only when expectedStatus
// and expectedWave match, preventing concurrent wave sweeps or operator cancels from racing.
func (s *MongoDeploymentStore) CompareAndUpdateProgress(
	ctx context.Context,
	deploymentID string,
	expectedStatus domain.DeploymentStatus,
	expectedWave int,
	status domain.DeploymentStatus,
	currentWave int,
	pausedReason string,
	updatedAt time.Time,
) (bool, error) {
	if s == nil || s.col == nil {
		return false, domain.ErrStoreUnavailable
	}
	ts := updatedAt.UTC().Truncate(time.Millisecond)
	if ts.IsZero() {
		ts = time.Now().UTC().Truncate(time.Millisecond)
	}
	setFields := bson.M{
		"status":       string(status),
		"current_wave": currentWave,
		"updated_at":   ts,
	}
	update := bson.M{"$set": setFields}
	if pausedReason != "" {
		setFields["paused_reason"] = pausedReason
	} else {
		update["$unset"] = bson.M{"paused_reason": ""}
	}
	filter := bson.M{
		"_id":          deploymentID,
		"status":       string(expectedStatus),
		"current_wave": expectedWave,
	}
	res, err := s.col.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, fmt.Errorf("%w: compare-and-update deployment progress: %v", domain.ErrStoreUnavailable, err)
	}
	return res.MatchedCount > 0, nil
}

// CancelDeployment atomically transitions a non-terminal Deployment to CANCELLED and marks
// all QUEUED targets as SKIPPED (DEPLOYMENT_CANCELLED), preserving DISPATCHED targets.
func (s *MongoDeploymentStore) CancelDeployment(ctx context.Context, deploymentID string, updatedAt time.Time) (domain.Deployment, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
		return domain.Deployment{}, domain.ErrStoreUnavailable
	}
	ts := updatedAt.UTC().Truncate(time.Millisecond)
	if ts.IsZero() {
		ts = time.Now().UTC().Truncate(time.Millisecond)
	}
	var updatedHeader deploymentDoc
	err := s.col.FindOneAndUpdate(
		ctx,
		bson.M{
			"_id": deploymentID,
			"status": bson.M{
				"$in": bson.A{
					string(domain.DeploymentStatusScheduled),
					string(domain.DeploymentStatusPaused),
					string(domain.DeploymentStatusInProgress),
				},
			},
		},
		bson.M{
			"$set": bson.M{
				"status":     string(domain.DeploymentStatusCancelled),
				"updated_at": ts,
			},
			"$unset": bson.M{"paused_reason": ""},
		},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&updatedHeader)
	if err != nil {
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Deployment{}, fmt.Errorf("%w: cancel deployment: %v", domain.ErrStoreUnavailable, err)
		}
		var existing deploymentDoc
		if findErr := s.col.FindOne(ctx, bson.M{"_id": deploymentID}).Decode(&existing); findErr != nil {
			if errors.Is(findErr, mongo.ErrNoDocuments) {
				return domain.Deployment{}, domain.ErrDeploymentNotFound
			}
			return domain.Deployment{}, fmt.Errorf("%w: inspect deployment for cancel: %v", domain.ErrStoreUnavailable, findErr)
		}
		return domain.Deployment{}, domain.ErrDeploymentAlreadyTerminal
	}

	if _, err := s.targetsCol.UpdateMany(
		ctx,
		bson.M{"deployment_id": deploymentID, "state": string(domain.TargetStateQueued)},
		bson.M{
			"$set": bson.M{
				"state":       string(domain.TargetStateSkipped),
				"skip_reason": domain.SkipReasonDeploymentCancelled,
				"updated_at":  ts,
			},
		},
	); err != nil {
		return domain.Deployment{}, fmt.Errorf("%w: cancel queued deployment targets: %v", domain.ErrStoreUnavailable, err)
	}

	queuedCount, qErr := s.targetsCol.CountDocuments(ctx, bson.M{"deployment_id": deploymentID, "state": string(domain.TargetStateQueued)})
	dispatchedCount, dErr := s.targetsCol.CountDocuments(ctx, bson.M{"deployment_id": deploymentID, "state": string(domain.TargetStateDispatched)})
	skippedCount, sErr := s.targetsCol.CountDocuments(ctx, bson.M{"deployment_id": deploymentID, "state": string(domain.TargetStateSkipped)})
	if qErr == nil && dErr == nil && sErr == nil && (queuedCount+dispatchedCount+skippedCount > 0) {
		totalCount := queuedCount + dispatchedCount + skippedCount
		updatedHeader.Summary = deploymentSummaryDoc{
			Total:      int32(totalCount),
			Queued:     int32(queuedCount),
			Dispatched: int32(dispatchedCount),
			Skipped:    int32(skippedCount),
		}
		_, _ = s.col.UpdateOne(
			ctx,
			bson.M{"_id": deploymentID},
			bson.M{
				"$set": bson.M{
					"summary":    updatedHeader.Summary,
					"updated_at": ts,
				},
			},
		)
	}
	return fromDeploymentDocWithTargets(updatedHeader, nil), nil
}

// ResumeDeployment atomically transitions a PAUSED Deployment back to IN_PROGRESS.
func (s *MongoDeploymentStore) ResumeDeployment(ctx context.Context, deploymentID string, updatedAt time.Time) (domain.Deployment, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
		return domain.Deployment{}, domain.ErrStoreUnavailable
	}
	ts := updatedAt.UTC().Truncate(time.Millisecond)
	if ts.IsZero() {
		ts = time.Now().UTC().Truncate(time.Millisecond)
	}
	var updatedHeader deploymentDoc
	err := s.col.FindOneAndUpdate(
		ctx,
		bson.M{
			"_id":    deploymentID,
			"status": string(domain.DeploymentStatusPaused),
		},
		bson.M{
			"$set": bson.M{
				"status":     string(domain.DeploymentStatusInProgress),
				"updated_at": ts,
			},
			"$unset": bson.M{"paused_reason": ""},
		},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&updatedHeader)
	if err != nil {
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Deployment{}, fmt.Errorf("%w: resume deployment: %v", domain.ErrStoreUnavailable, err)
		}
		var existing deploymentDoc
		if findErr := s.col.FindOne(ctx, bson.M{"_id": deploymentID}).Decode(&existing); findErr != nil {
			if errors.Is(findErr, mongo.ErrNoDocuments) {
				return domain.Deployment{}, domain.ErrDeploymentNotFound
			}
			return domain.Deployment{}, fmt.Errorf("%w: inspect deployment for resume: %v", domain.ErrStoreUnavailable, findErr)
		}
		return domain.Deployment{}, domain.ErrDeploymentNotPaused
	}
	targets, loadErr := s.loadTargetsForDeployment(ctx, updatedHeader.DeploymentID, updatedHeader.Targets)
	if loadErr != nil {
		return domain.Deployment{}, loadErr
	}
	return fromDeploymentDocWithTargets(updatedHeader, targets), nil
}

// ListTargets returns ascending agent_id cursor-paginated targets for one Deployment.
func (s *MongoDeploymentStore) ListTargets(ctx context.Context, query port.DeploymentTargetListQuery) (port.DeploymentTargetPage, error) {
	if s == nil || s.col == nil || s.targetsCol == nil {
		return port.DeploymentTargetPage{}, domain.ErrStoreUnavailable
	}
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultDeploymentTargetListLim
	} else if limit > domain.MaxDeploymentTargetListLimit {
		limit = domain.MaxDeploymentTargetListLimit
	}
	filter := bson.M{"deployment_id": query.DeploymentID}
	if query.HasWaveIndex {
		filter["wave_index"] = query.WaveIndex
	}
	if query.State != "" {
		filter["state"] = string(query.State)
	}
	if query.Cursor != "" {
		if !domain.IsValidUUID(query.Cursor) {
			return port.DeploymentTargetPage{}, fmt.Errorf("%w: invalid deployment target cursor", domain.ErrInvalidRequest)
		}
		filter["agent_id"] = bson.M{"$gt": query.Cursor}
	}
	opts := options.Find().
		SetSort(bson.D{{Key: "agent_id", Value: 1}}).
		SetLimit(int64(limit + 1))

	cursor, err := s.targetsCol.Find(ctx, filter, opts)
	if err != nil {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: list deployment targets: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []deploymentTargetDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return port.DeploymentTargetPage{}, fmt.Errorf("%w: decode deployment targets: %v", domain.ErrStoreUnavailable, err)
	}
	var nextCursor string
	if len(docs) > limit {
		docs = docs[:limit]
		nextCursor = docs[len(docs)-1].AgentID
	}
	return port.DeploymentTargetPage{
		Items:      fromTargetDocs(docs),
		NextCursor: nextCursor,
	}, nil
}

func (s *MongoDeploymentStore) insertTargetsBatched(ctx context.Context, deploymentID string, targets []domain.DeploymentTarget) error {
	for start := 0; start < len(targets); start += deploymentTargetBatchSize {
		end := start + deploymentTargetBatchSize
		if end > len(targets) {
			end = len(targets)
		}
		batch := make([]any, 0, end-start)
		for _, t := range targets[start:end] {
			batch = append(batch, deploymentTargetDoc{
				ID:                 deploymentTargetKey(deploymentID, t.AgentID),
				DeploymentID:       deploymentID,
				AgentID:            t.AgentID,
				ManagedBy:          string(t.ManagedBy),
				State:              string(t.State),
				SkipReason:         t.SkipReason,
				PreviousRevisionID: t.PreviousRevisionID,
				LastError:          t.LastError,
				WaveIndex:          t.WaveIndex,
				UpdatedAt:          t.UpdatedAt.UTC().Truncate(time.Millisecond),
			})
		}
		if _, err := s.targetsCol.InsertMany(ctx, batch); err != nil {
			return fmt.Errorf("%w: insert deployment targets: %v", domain.ErrStoreUnavailable, err)
		}
	}
	return nil
}

func (s *MongoDeploymentStore) loadTargetsForDeployment(ctx context.Context, deploymentID string, legacy []deploymentTargetDoc) ([]domain.DeploymentTarget, error) {
	cursor, err := s.targetsCol.Find(
		ctx,
		bson.M{"deployment_id": deploymentID},
		options.Find().SetSort(bson.D{{Key: "agent_id", Value: 1}}),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: load deployment targets: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []deploymentTargetDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("%w: decode deployment targets: %v", domain.ErrStoreUnavailable, err)
	}
	if len(docs) == 0 && len(legacy) > 0 {
		return fromTargetDocs(legacy), nil
	}
	return fromTargetDocs(docs), nil
}

func (s *MongoDeploymentStore) loadTargetsForDeployments(ctx context.Context, docs []deploymentDoc) (map[string][]domain.DeploymentTarget, error) {
	out := make(map[string][]domain.DeploymentTarget, len(docs))
	if len(docs) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(docs))
	for _, doc := range docs {
		ids = append(ids, doc.DeploymentID)
	}
	cursor, err := s.targetsCol.Find(
		ctx,
		bson.M{"deployment_id": bson.M{"$in": ids}},
		options.Find().SetSort(bson.D{{Key: "deployment_id", Value: 1}, {Key: "agent_id", Value: 1}}),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: batch load deployment targets: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var targetDocs []deploymentTargetDoc
	if err := cursor.All(ctx, &targetDocs); err != nil {
		return nil, fmt.Errorf("%w: decode batch deployment targets: %v", domain.ErrStoreUnavailable, err)
	}
	for _, td := range targetDocs {
		out[td.DeploymentID] = append(out[td.DeploymentID], fromTargetDoc(td))
	}
	return out, nil
}

func deploymentTargetKey(deploymentID, agentID string) string {
	return deploymentID + ":" + agentID
}

func summaryStateField(state domain.TargetState) string {
	switch state {
	case domain.TargetStateQueued:
		return "summary.queued"
	case domain.TargetStateDispatched:
		return "summary.dispatched"
	case domain.TargetStateSkipped:
		return "summary.skipped"
	default:
		return ""
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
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

func toDeploymentHeaderDoc(d domain.Deployment) deploymentDoc {
	var schedAt *time.Time
	if d.ScheduledAt != nil && !d.ScheduledAt.IsZero() {
		cp := d.ScheduledAt.UTC().Truncate(time.Millisecond)
		schedAt = &cp
	}
	totalWaves := d.TotalWaves
	if totalWaves <= 0 {
		totalWaves = 1
	}
	return deploymentDoc{
		DeploymentID:            d.DeploymentID,
		IdempotencyKey:          d.IdempotencyKey,
		RequestHash:             d.RequestHash,
		ConfigID:                d.ConfigID,
		RevisionID:              d.RevisionID,
		RevisionVersion:         int32(d.RevisionVersion),
		RevisionHash:            d.RevisionHash,
		ForceOverride:           d.ForceOverride,
		Status:                  string(d.Status),
		Strategy:                d.Strategy,
		CanaryPercent:           d.CanaryPercent,
		WaveSize:                d.WaveSize,
		FailureThresholdPercent: d.FailureThresholdPercent,
		AutoRollback:            d.AutoRollback,
		ScheduledAt:             schedAt,
		CurrentWave:             d.CurrentWave,
		TotalWaves:              totalWaves,
		PausedReason:            d.PausedReason,
		Summary: deploymentSummaryDoc{
			Total:      int32(d.Summary.Total),
			Queued:     int32(d.Summary.Queued),
			Dispatched: int32(d.Summary.Dispatched),
			Skipped:    int32(d.Summary.Skipped),
		},
		CreatedBy: d.CreatedBy,
		CreatedAt: d.CreatedAt.UTC().Truncate(time.Millisecond),
		UpdatedAt: d.UpdatedAt.UTC().Truncate(time.Millisecond),
	}
}

func fromTargetDoc(t deploymentTargetDoc) domain.DeploymentTarget {
	return domain.DeploymentTarget{
		AgentID:            t.AgentID,
		ManagedBy:          domain.ManagedBy(t.ManagedBy),
		State:              domain.TargetState(t.State),
		SkipReason:         t.SkipReason,
		PreviousRevisionID: t.PreviousRevisionID,
		LastError:          t.LastError,
		WaveIndex:          t.WaveIndex,
		UpdatedAt:          t.UpdatedAt.UTC(),
	}
}

func fromTargetDocs(docs []deploymentTargetDoc) []domain.DeploymentTarget {
	out := make([]domain.DeploymentTarget, 0, len(docs))
	for _, t := range docs {
		out = append(out, fromTargetDoc(t))
	}
	return out
}

func fromDeploymentDocWithTargets(doc deploymentDoc, targets []domain.DeploymentTarget) domain.Deployment {
	var schedAt *time.Time
	if doc.ScheduledAt != nil && !doc.ScheduledAt.IsZero() {
		cp := doc.ScheduledAt.UTC()
		schedAt = &cp
	}
	totalWaves := doc.TotalWaves
	if totalWaves <= 0 {
		totalWaves = 1
	}
	strategy := doc.Strategy
	if strategy == "" {
		strategy = domain.StrategyImmediate
	}
	var revVersion uint32
	if doc.RevisionVersion > 0 {
		revVersion = uint32(doc.RevisionVersion)
	}
	return domain.Deployment{
		DeploymentID:            doc.DeploymentID,
		IdempotencyKey:          doc.IdempotencyKey,
		RequestHash:             doc.RequestHash,
		ConfigID:                doc.ConfigID,
		RevisionID:              doc.RevisionID,
		RevisionVersion:         revVersion,
		RevisionHash:            doc.RevisionHash,
		ForceOverride:           doc.ForceOverride,
		Status:                  domain.DeploymentStatus(doc.Status),
		Strategy:                strategy,
		CanaryPercent:           doc.CanaryPercent,
		WaveSize:                doc.WaveSize,
		FailureThresholdPercent: doc.FailureThresholdPercent,
		AutoRollback:            doc.AutoRollback,
		ScheduledAt:             schedAt,
		CurrentWave:             doc.CurrentWave,
		TotalWaves:              totalWaves,
		PausedReason:            doc.PausedReason,
		Summary: domain.DeploymentSummary{
			Total:      int(doc.Summary.Total),
			Queued:     int(doc.Summary.Queued),
			Dispatched: int(doc.Summary.Dispatched),
			Skipped:    int(doc.Summary.Skipped),
		},
		Targets:   targets,
		CreatedBy: doc.CreatedBy,
		CreatedAt: doc.CreatedAt.UTC(),
		UpdatedAt: doc.UpdatedAt.UTC(),
	}
}
