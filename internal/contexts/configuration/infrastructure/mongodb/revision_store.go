package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MongoRevisionStore persists and queries immutable configuration revisions.
type MongoRevisionStore struct {
	collection *mongo.Collection
}

type componentDoc struct {
	Kind string `bson:"kind"`
	Type string `bson:"type"`
}

type revisionDoc struct {
	ID                 string         `bson:"_id"`
	ConfigID           string         `bson:"config_id"`
	Version            int32          `bson:"version"`
	Name               string         `bson:"name,omitempty"`
	SHA256             string         `bson:"sha256"`
	RawYAML            string         `bson:"raw_yaml"`
	RequiredComponents []componentDoc `bson:"required_components"`
	Source             string         `bson:"source"`
	Status             string         `bson:"status"`
	Description        string         `bson:"description,omitempty"`
	ChangeNote         string         `bson:"change_note,omitempty"`
	CreatedBy          string         `bson:"created_by"`
	CreatedAt          time.Time      `bson:"created_at"`
}

// NewMongoRevisionStore constructs a MongoDB-backed immutable RevisionStore.
func NewMongoRevisionStore(database *mongo.Database) (*MongoRevisionStore, error) {
	if database == nil {
		return nil, errors.New("configuration database handle is required")
	}
	return &MongoRevisionStore{
		collection: database.Collection(revisionsCollectionName),
	}, nil
}

// CreateOrGetBySHA256 inserts a new revision or returns the existing immutable
// revision sharing the same SHA-256 without overwriting any fields.
func (s *MongoRevisionStore) CreateOrGetBySHA256(ctx context.Context, rev domain.Revision) (domain.Revision, bool, error) {
	doc := toRevisionDoc(rev)
	if _, err := s.collection.InsertOne(ctx, doc); err != nil {
		if !mongo.IsDuplicateKeyError(err) {
			return domain.Revision{}, false, fmt.Errorf("%w: insert configuration revision: %v", domain.ErrStoreUnavailable, err)
		}
		var existing revisionDoc
		findErr := s.collection.FindOne(ctx, bson.M{"sha256": rev.SHA256}).Decode(&existing)
		if findErr != nil {
			if errors.Is(findErr, mongo.ErrNoDocuments) {
				return domain.Revision{}, false, fmt.Errorf("%w: concurrent duplicate revision disappeared", domain.ErrStoreUnavailable)
			}
			return domain.Revision{}, false, fmt.Errorf("%w: read deduplicated revision: %v", domain.ErrStoreUnavailable, findErr)
		}
		return fromRevisionDoc(existing), true, nil
	}
	return fromRevisionDoc(doc), false, nil
}

// FindBySHA256 returns the oldest immutable revision matching SHA-256 if any exists.
func (s *MongoRevisionStore) FindBySHA256(ctx context.Context, sha256 string) (domain.Revision, bool, error) {
	var doc revisionDoc
	err := s.collection.FindOne(
		ctx,
		bson.M{"sha256": sha256},
		options.FindOne().SetSort(bson.D{{Key: "created_at", Value: 1}, {Key: "_id", Value: 1}}),
	).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Revision{}, false, nil
		}
		return domain.Revision{}, false, fmt.Errorf("%w: find revision by sha256: %v", domain.ErrStoreUnavailable, err)
	}
	return fromRevisionDoc(doc), true, nil
}

// GetByID fetches one immutable revision by UUID.
func (s *MongoRevisionStore) GetByID(ctx context.Context, revisionID string) (domain.Revision, error) {
	var doc revisionDoc
	err := s.collection.FindOne(ctx, bson.M{"_id": revisionID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Revision{}, domain.ErrRevisionNotFound
		}
		return domain.Revision{}, fmt.Errorf("%w: read configuration revision: %v", domain.ErrStoreUnavailable, err)
	}
	return fromRevisionDoc(doc), nil
}

// List returns descending cursor-paginated revision summaries (excluding raw_yaml).
func (s *MongoRevisionStore) List(ctx context.Context, query port.RevisionListQuery) (port.RevisionPage, error) {
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultListLimit
	}
	if limit > domain.MaxListLimit {
		return port.RevisionPage{}, fmt.Errorf("%w: list limit exceeds %d", domain.ErrInvalidRequest, domain.MaxListLimit)
	}

	filter := bson.M{}
	if query.Source != "" {
		filter["source"] = string(query.Source)
	}
	if query.Cursor != "" {
		cursorTime, cursorID, err := decodeCursor(query.Cursor)
		if err != nil {
			return port.RevisionPage{}, fmt.Errorf("%w: invalid list cursor", domain.ErrInvalidRequest)
		}
		filter["$or"] = bson.A{
			bson.M{"created_at": bson.M{"$lt": cursorTime}},
			bson.M{"created_at": cursorTime, "_id": bson.M{"$lt": cursorID}},
		}
	}

	findOpts := options.Find().
		SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}).
		SetLimit(int64(limit + 1)).
		SetProjection(bson.M{"raw_yaml": 0})

	cursor, err := s.collection.Find(ctx, filter, findOpts)
	if err != nil {
		return port.RevisionPage{}, fmt.Errorf("%w: list configuration revisions: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var rows []revisionDoc
	if err := cursor.All(ctx, &rows); err != nil {
		return port.RevisionPage{}, fmt.Errorf("%w: decode configuration revision list: %v", domain.ErrStoreUnavailable, err)
	}

	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}

	items := make([]domain.Revision, 0, len(rows))
	for _, row := range rows {
		items = append(items, fromRevisionDoc(row))
	}

	var nextCursor string
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		nextCursor = encodeCursor(last.CreatedAt, last.RevisionID)
	}
	return port.RevisionPage{Items: items, NextCursor: nextCursor}, nil
}

func toRevisionDoc(rev domain.Revision) revisionDoc {
	components := make([]componentDoc, 0, len(rev.RequiredComponents))
	for _, c := range rev.RequiredComponents {
		components = append(components, componentDoc{Kind: c.Kind, Type: c.Type})
	}
	version := int32(rev.Version)
	if version < 1 {
		version = 1
	}
	return revisionDoc{
		ID:                 rev.RevisionID,
		ConfigID:           rev.ConfigID,
		Version:            version,
		Name:               rev.Name,
		SHA256:             rev.SHA256,
		RawYAML:            rev.RawYAML,
		RequiredComponents: components,
		Source:             string(rev.Source),
		Status:             string(rev.Status),
		Description:        rev.Description,
		ChangeNote:         rev.ChangeNote,
		CreatedBy:          rev.CreatedBy,
		CreatedAt:          rev.CreatedAt.UTC().Truncate(time.Millisecond),
	}
}

func fromRevisionDoc(doc revisionDoc) domain.Revision {
	components := make([]domain.ComponentRef, 0, len(doc.RequiredComponents))
	for _, c := range doc.RequiredComponents {
		components = append(components, domain.ComponentRef{Kind: c.Kind, Type: c.Type})
	}
	changeNote := doc.ChangeNote
	if changeNote == "" {
		changeNote = doc.Description
	}
	var version uint32
	if doc.Version > 0 {
		version = uint32(doc.Version)
	}
	return domain.Revision{
		RevisionID:         doc.ID,
		ConfigID:           doc.ConfigID,
		Version:            version,
		Name:               doc.Name,
		SHA256:             doc.SHA256,
		RawYAML:            doc.RawYAML,
		RequiredComponents: components,
		Source:             domain.RevisionSource(doc.Source),
		Status:             domain.RevisionStatus(doc.Status),
		Description:        doc.Description,
		ChangeNote:         changeNote,
		CreatedBy:          doc.CreatedBy,
		CreatedAt:          doc.CreatedAt.UTC(),
	}
}

func encodeCursor(createdAt time.Time, id string) string {
	raw := fmt.Sprintf("%d|%s", createdAt.UTC().UnixMilli(), id)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(token string) (time.Time, string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return time.Time{}, "", err
	}
	msText, id, ok := strings.Cut(string(decoded), "|")
	if !ok || !domain.IsValidUUID(id) {
		return time.Time{}, "", errors.New("malformed cursor")
	}
	ms, err := strconv.ParseInt(msText, 10, 64)
	if err != nil {
		return time.Time{}, "", err
	}
	return time.UnixMilli(ms).UTC(), id, nil
}
