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

// MongoPolicyStore persists Policy entities in fleet_policies.
type MongoPolicyStore struct {
	col *mongo.Collection
}

type policyDoc struct {
	PolicyID          string            `bson:"_id"`
	Name              string            `bson:"name"`
	Selector          map[string]string `bson:"selector"`
	SelectorCEL       string            `bson:"selector_cel,omitempty"`
	Priority          int32             `bson:"priority,omitempty"`
	DesiredRevisionID string            `bson:"desired_revision_id"`
	Enabled           bool              `bson:"enabled"`
	CreatedBy         string            `bson:"created_by"`
	CreatedAt         time.Time         `bson:"created_at"`
	UpdatedAt         time.Time         `bson:"updated_at"`
}

// NewMongoPolicyStore constructs a MongoDB-backed PolicyStore.
func NewMongoPolicyStore(database *mongo.Database) (*MongoPolicyStore, error) {
	if database == nil {
		return nil, errors.New("rollout database handle is required")
	}
	return &MongoPolicyStore{col: database.Collection(policiesCollectionName)}, nil
}

// Create inserts a new Policy document into fleet_policies.
func (s *MongoPolicyStore) Create(ctx context.Context, p domain.Policy) error {
	if _, err := s.col.InsertOne(ctx, toPolicyDoc(p)); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return domain.ErrPolicyNameConflict
		}
		return fmt.Errorf("%w: create policy: %v", domain.ErrStoreUnavailable, err)
	}
	return nil
}

// GetByID fetches one Policy by primary UUID key.
func (s *MongoPolicyStore) GetByID(ctx context.Context, policyID string) (domain.Policy, error) {
	var doc policyDoc
	if err := s.col.FindOne(ctx, bson.M{"_id": policyID}).Decode(&doc); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Policy{}, domain.ErrPolicyNotFound
		}
		return domain.Policy{}, fmt.Errorf("%w: get policy: %v", domain.ErrStoreUnavailable, err)
	}
	return fromPolicyDoc(doc), nil
}

// List returns cursor-paginated Policies sorted by (updated_at DESC, _id DESC).
func (s *MongoPolicyStore) List(ctx context.Context, query port.PolicyListQuery) (port.PolicyPage, error) {
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultDeploymentListLimit
	} else if limit > domain.MaxDeploymentListLimit {
		limit = domain.MaxDeploymentListLimit
	}

	filter := bson.M{}
	if query.HasEnabled {
		filter["enabled"] = query.Enabled
	}
	if query.Cursor != "" {
		cursorAt, cursorID, err := decodePolicyCursor(query.Cursor)
		if err != nil {
			return port.PolicyPage{}, err
		}
		filter["$or"] = bson.A{
			bson.M{"updated_at": bson.M{"$lt": cursorAt}},
			bson.M{"updated_at": cursorAt, "_id": bson.M{"$lt": cursorID}},
		}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "updated_at", Value: -1}, {Key: "_id", Value: -1}}).
		SetLimit(int64(limit + 1))

	cursor, err := s.col.Find(ctx, filter, opts)
	if err != nil {
		return port.PolicyPage{}, fmt.Errorf("%w: list policies: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []policyDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return port.PolicyPage{}, fmt.Errorf("%w: decode policies: %v", domain.ErrStoreUnavailable, err)
	}

	var nextCursor string
	if len(docs) > limit {
		docs = docs[:limit]
		last := docs[len(docs)-1]
		nextCursor = encodePolicyCursor(last.UpdatedAt, last.PolicyID)
	}
	items := make([]domain.Policy, 0, len(docs))
	for _, d := range docs {
		items = append(items, fromPolicyDoc(d))
	}
	return port.PolicyPage{Items: items, NextCursor: nextCursor}, nil
}

// ListEnabled returns all enabled Policies sorted deterministically by policy_id.
func (s *MongoPolicyStore) ListEnabled(ctx context.Context) ([]domain.Policy, error) {
	opts := options.Find().SetSort(bson.D{{Key: "_id", Value: 1}})
	cursor, err := s.col.Find(ctx, bson.M{"enabled": true}, opts)
	if err != nil {
		return nil, fmt.Errorf("%w: list enabled policies: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var docs []policyDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("%w: decode enabled policies: %v", domain.ErrStoreUnavailable, err)
	}
	out := make([]domain.Policy, 0, len(docs))
	for _, d := range docs {
		out = append(out, fromPolicyDoc(d))
	}
	return out, nil
}

// Update replaces mutable fields on an existing Policy document.
func (s *MongoPolicyStore) Update(ctx context.Context, p domain.Policy) error {
	doc := toPolicyDoc(p)
	res, err := s.col.ReplaceOne(ctx, bson.M{"_id": doc.PolicyID}, doc)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return domain.ErrPolicyNameConflict
		}
		return fmt.Errorf("%w: update policy: %v", domain.ErrStoreUnavailable, err)
	}
	if res.MatchedCount == 0 {
		return domain.ErrPolicyNotFound
	}
	return nil
}

// Delete removes one Policy document by policy_id.
func (s *MongoPolicyStore) Delete(ctx context.Context, policyID string) error {
	res, err := s.col.DeleteOne(ctx, bson.M{"_id": policyID})
	if err != nil {
		return fmt.Errorf("%w: delete policy: %v", domain.ErrStoreUnavailable, err)
	}
	if res.DeletedCount == 0 {
		return domain.ErrPolicyNotFound
	}
	return nil
}

func toPolicyDoc(p domain.Policy) policyDoc {
	sel := p.Selector
	if sel == nil {
		sel = map[string]string{}
	}
	return policyDoc{
		PolicyID:          p.PolicyID,
		Name:              p.Name,
		Selector:          sel,
		SelectorCEL:       p.SelectorCEL,
		Priority:          p.Priority,
		DesiredRevisionID: p.DesiredRevisionID,
		Enabled:           p.Enabled,
		CreatedBy:         p.CreatedBy,
		CreatedAt:         p.CreatedAt.UTC().Truncate(time.Millisecond),
		UpdatedAt:         p.UpdatedAt.UTC().Truncate(time.Millisecond),
	}
}

func fromPolicyDoc(d policyDoc) domain.Policy {
	return domain.Policy{
		PolicyID:          d.PolicyID,
		Name:              d.Name,
		Selector:          d.Selector,
		SelectorCEL:       d.SelectorCEL,
		Priority:          d.Priority,
		DesiredRevisionID: d.DesiredRevisionID,
		Enabled:           d.Enabled,
		CreatedBy:         d.CreatedBy,
		CreatedAt:         d.CreatedAt.UTC(),
		UpdatedAt:         d.UpdatedAt.UTC(),
	}
}

func encodePolicyCursor(updatedAt time.Time, policyID string) string {
	raw := strconv.FormatInt(updatedAt.UTC().UnixMilli(), 10) + "|" + policyID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodePolicyCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: invalid cursor", domain.ErrInvalidRequest)
	}
	millisStr, id, ok := strings.Cut(string(raw), "|")
	millis, pErr := strconv.ParseInt(millisStr, 10, 64)
	if !ok || pErr != nil || !domain.IsValidUUID(id) {
		return time.Time{}, "", fmt.Errorf("%w: malformed policy cursor", domain.ErrInvalidRequest)
	}
	return time.UnixMilli(millis).UTC(), id, nil
}
