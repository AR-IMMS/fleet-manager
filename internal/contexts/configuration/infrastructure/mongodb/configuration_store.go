package mongodb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type configurationDoc struct {
	ID                       string         `bson:"_id"`
	Name                     string         `bson:"name"`
	NameNormalized           string         `bson:"name_normalized"`
	Description              string         `bson:"description,omitempty"`
	Platform                 string         `bson:"platform"`
	LatestVersion            int32          `bson:"latest_version"`
	LatestRevisionID         string         `bson:"latest_revision_id"`
	LatestRevisionSHA256     string         `bson:"latest_revision_sha256"`
	LatestSource             string         `bson:"latest_source"`
	LatestRequiredComponents []componentDoc `bson:"latest_required_components"`
	CreatedBy                string         `bson:"created_by"`
	CreatedAt                time.Time      `bson:"created_at"`
	UpdatedAt                time.Time      `bson:"updated_at"`
}

// MongoConfigurationStore persists 2-tier Configurations and versioned Revisions atomically.
type MongoConfigurationStore struct {
	client     *mongo.Client
	configsCol *mongo.Collection
	revsCol    *mongo.Collection
}

// NewMongoConfigurationStore constructs a MongoDB-backed ConfigurationStore.
func NewMongoConfigurationStore(database *mongo.Database) (*MongoConfigurationStore, error) {
	if database == nil {
		return nil, errors.New("configuration database handle is required")
	}
	return &MongoConfigurationStore{
		client:     database.Client(),
		configsCol: database.Collection(configurationsCollectionName),
		revsCol:    database.Collection(revisionsCollectionName),
	}, nil
}

// CreateWithInitialRevision inserts the Configuration and Revision v1 in a single transaction.
func (s *MongoConfigurationStore) CreateWithInitialRevision(
	ctx context.Context,
	cfg domain.Configuration,
	rev domain.Revision,
) (domain.Configuration, domain.Revision, error) {
	cfgDoc := toConfigurationDoc(cfg)
	rev.ConfigID = cfg.ConfigID
	rev.Version = 1
	revDoc := toRevisionDoc(rev)

	session, err := s.client.StartSession()
	if err != nil {
		return domain.Configuration{}, domain.Revision{}, fmt.Errorf("%w: start configuration session: %v", domain.ErrStoreUnavailable, err)
	}
	defer session.EndSession(ctx)

	_, err = session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		if _, err := s.configsCol.InsertOne(txCtx, cfgDoc); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return nil, domain.ErrConfigurationNameConflict
			}
			return nil, fmt.Errorf("%w: insert configuration: %v", domain.ErrStoreUnavailable, err)
		}
		if _, err := s.revsCol.InsertOne(txCtx, revDoc); err != nil {
			return nil, fmt.Errorf("%w: insert initial revision: %v", domain.ErrStoreUnavailable, err)
		}
		return nil, nil
	})
	if err != nil {
		return domain.Configuration{}, domain.Revision{}, err
	}
	return fromConfigurationDoc(cfgDoc), fromRevisionDoc(revDoc), nil
}

// GetByID fetches one Configuration metadata document by canonical UUID.
func (s *MongoConfigurationStore) GetByID(ctx context.Context, configID string) (domain.Configuration, error) {
	var doc configurationDoc
	err := s.configsCol.FindOne(ctx, bson.M{"_id": configID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Configuration{}, domain.ErrConfigurationNotFound
		}
		return domain.Configuration{}, fmt.Errorf("%w: read configuration: %v", domain.ErrStoreUnavailable, err)
	}
	return fromConfigurationDoc(doc), nil
}

// List returns cursor-paginated Configurations ordered by (updated_at DESC, _id DESC).
func (s *MongoConfigurationStore) List(ctx context.Context, query port.ConfigurationListQuery) (port.ConfigurationPage, error) {
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultConfigListLimit
	}
	if limit > domain.MaxConfigListLimit {
		return port.ConfigurationPage{}, fmt.Errorf("%w: list limit exceeds %d", domain.ErrInvalidRequest, domain.MaxConfigListLimit)
	}

	filter := bson.M{}
	if query.Platform != "" {
		filter["platform"] = query.Platform
	}
	if query.Source != "" {
		filter["latest_source"] = string(query.Source)
	}
	if query.Search != "" {
		pattern := regexp.QuoteMeta(query.Search)
		filter["$or"] = bson.A{
			bson.M{"name": bson.M{"$regex": pattern, "$options": "i"}},
			bson.M{"description": bson.M{"$regex": pattern, "$options": "i"}},
		}
	}
	if query.Cursor != "" {
		cursorTime, cursorID, err := decodeCursor(query.Cursor)
		if err != nil {
			return port.ConfigurationPage{}, fmt.Errorf("%w: invalid list cursor", domain.ErrInvalidRequest)
		}
		cursorCond := bson.M{
			"$or": bson.A{
				bson.M{"updated_at": bson.M{"$lt": cursorTime}},
				bson.M{"updated_at": cursorTime, "_id": bson.M{"$lt": cursorID}},
			},
		}
		if existingOr, hasOr := filter["$or"]; hasOr {
			delete(filter, "$or")
			filter["$and"] = bson.A{bson.M{"$or": existingOr}, cursorCond}
		} else {
			filter["$or"] = cursorCond["$or"]
		}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "updated_at", Value: -1}, {Key: "_id", Value: -1}}).
		SetLimit(int64(limit + 1))

	cursor, err := s.configsCol.Find(ctx, filter, opts)
	if err != nil {
		return port.ConfigurationPage{}, fmt.Errorf("%w: list configurations: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var rows []configurationDoc
	if err := cursor.All(ctx, &rows); err != nil {
		return port.ConfigurationPage{}, fmt.Errorf("%w: decode configurations: %v", domain.ErrStoreUnavailable, err)
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	items := make([]domain.Configuration, 0, len(rows))
	for _, row := range rows {
		items = append(items, fromConfigurationDoc(row))
	}
	var nextCursor string
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		nextCursor = encodeCursor(last.UpdatedAt, last.ConfigID)
	}
	return port.ConfigurationPage{Items: items, NextCursor: nextCursor}, nil
}

// UpdateMetadata updates name/description without altering version or platform.
func (s *MongoConfigurationStore) UpdateMetadata(
	ctx context.Context,
	configID string,
	patch port.ConfigurationUpdatePatch,
) (domain.Configuration, error) {
	ts := patch.UpdatedAt.UTC().Truncate(time.Millisecond)
	if ts.IsZero() {
		ts = time.Now().UTC().Truncate(time.Millisecond)
	}
	setFields := bson.M{"updated_at": ts}
	unsetFields := bson.M{}
	if patch.HasName {
		setFields["name"] = patch.Name
		setFields["name_normalized"] = patch.NameNormalized
	}
	if patch.ClearDescription {
		unsetFields["description"] = ""
	} else if patch.HasDescription {
		setFields["description"] = patch.Description
	}
	update := bson.M{"$set": setFields}
	if len(unsetFields) > 0 {
		update["$unset"] = unsetFields
	}

	var updated configurationDoc
	err := s.configsCol.FindOneAndUpdate(
		ctx,
		bson.M{"_id": configID},
		update,
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&updated)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.Configuration{}, domain.ErrConfigurationNotFound
		}
		if mongo.IsDuplicateKeyError(err) {
			return domain.Configuration{}, domain.ErrConfigurationNameConflict
		}
		return domain.Configuration{}, fmt.Errorf("%w: update configuration: %v", domain.ErrStoreUnavailable, err)
	}
	return fromConfigurationDoc(updated), nil
}

// AppendRevisionIfChanged atomically appends v(n+1) unless rev.SHA256 matches
// the Configuration's current latest_revision_sha256.
func (s *MongoConfigurationStore) AppendRevisionIfChanged(
	ctx context.Context,
	configID string,
	rev domain.Revision,
) (domain.Revision, bool, error) {
	session, err := s.client.StartSession()
	if err != nil {
		return domain.Revision{}, false, fmt.Errorf("%w: start revision session: %v", domain.ErrStoreUnavailable, err)
	}
	defer session.EndSession(ctx)

	type txOut struct {
		rev   domain.Revision
		dedup bool
	}

	result, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		var current configurationDoc
		if err := s.configsCol.FindOne(txCtx, bson.M{"_id": configID}).Decode(&current); err != nil {
			if errors.Is(err, mongo.ErrNoDocuments) {
				return nil, domain.ErrConfigurationNotFound
			}
			return nil, fmt.Errorf("%w: load configuration: %v", domain.ErrStoreUnavailable, err)
		}
		if current.LatestRevisionSHA256 == rev.SHA256 {
			var latestDoc revisionDoc
			if err := s.revsCol.FindOne(txCtx, bson.M{"_id": current.LatestRevisionID}).Decode(&latestDoc); err != nil {
				return nil, fmt.Errorf("%w: load latest deduplicated revision: %v", domain.ErrStoreUnavailable, err)
			}
			return txOut{rev: fromRevisionDoc(latestDoc), dedup: true}, nil
		}

		ts := rev.CreatedAt.UTC().Truncate(time.Millisecond)
		if ts.IsZero() {
			ts = time.Now().UTC().Truncate(time.Millisecond)
		}
		comps := toComponentDocs(rev.RequiredComponents)
		var updatedCfg configurationDoc
		err := s.configsCol.FindOneAndUpdate(
			txCtx,
			bson.M{"_id": configID, "latest_version": current.LatestVersion},
			bson.M{
				"$inc": bson.M{"latest_version": int32(1)},
				"$set": bson.M{
					"latest_revision_id":         rev.RevisionID,
					"latest_revision_sha256":     rev.SHA256,
					"latest_source":              string(rev.Source),
					"latest_required_components": comps,
					"updated_at":                 ts,
				},
			},
			options.FindOneAndUpdate().SetReturnDocument(options.After),
		).Decode(&updatedCfg)
		if err != nil {
			return nil, fmt.Errorf("%w: advance configuration version: %v", domain.ErrStoreUnavailable, err)
		}

		rev.ConfigID = configID
		rev.Version = uint32(updatedCfg.LatestVersion)
		rev.CreatedAt = ts
		revDoc := toRevisionDoc(rev)
		if _, err := s.revsCol.InsertOne(txCtx, revDoc); err != nil {
			return nil, fmt.Errorf("%w: insert configuration revision: %v", domain.ErrStoreUnavailable, err)
		}
		return txOut{rev: fromRevisionDoc(revDoc), dedup: false}, nil
	})
	if err != nil {
		return domain.Revision{}, false, err
	}
	out := result.(txOut)
	return out.rev, out.dedup, nil
}

// ListRevisionsByConfig returns version DESC paginated summaries (without raw_yaml).
func (s *MongoConfigurationStore) ListRevisionsByConfig(
	ctx context.Context,
	query port.ConfigurationRevisionListQuery,
) (port.RevisionPage, error) {
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultListLimit
	}
	if limit > domain.MaxListLimit {
		return port.RevisionPage{}, fmt.Errorf("%w: list limit exceeds %d", domain.ErrInvalidRequest, domain.MaxListLimit)
	}
	filter := bson.M{"config_id": query.ConfigID}
	if query.Cursor != "" {
		ver, err := decodeVersionCursor(query.Cursor)
		if err != nil {
			return port.RevisionPage{}, fmt.Errorf("%w: invalid version cursor", domain.ErrInvalidRequest)
		}
		filter["version"] = bson.M{"$lt": int32(ver)}
	}
	opts := options.Find().
		SetSort(bson.D{{Key: "version", Value: -1}}).
		SetLimit(int64(limit + 1)).
		SetProjection(bson.M{"raw_yaml": 0})

	cursor, err := s.revsCol.Find(ctx, filter, opts)
	if err != nil {
		return port.RevisionPage{}, fmt.Errorf("%w: list configuration revisions: %v", domain.ErrStoreUnavailable, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var rows []revisionDoc
	if err := cursor.All(ctx, &rows); err != nil {
		return port.RevisionPage{}, fmt.Errorf("%w: decode configuration revisions: %v", domain.ErrStoreUnavailable, err)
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
		nextCursor = encodeVersionCursor(items[len(items)-1].Version)
	}
	return port.RevisionPage{Items: items, NextCursor: nextCursor}, nil
}

func toComponentDocs(refs []domain.ComponentRef) []componentDoc {
	out := make([]componentDoc, 0, len(refs))
	for _, c := range refs {
		out = append(out, componentDoc{Kind: c.Kind, Type: c.Type})
	}
	return out
}

func fromComponentDocs(docs []componentDoc) []domain.ComponentRef {
	out := make([]domain.ComponentRef, 0, len(docs))
	for _, c := range docs {
		out = append(out, domain.ComponentRef{Kind: c.Kind, Type: c.Type})
	}
	return out
}

func toConfigurationDoc(cfg domain.Configuration) configurationDoc {
	ver := int32(cfg.LatestVersion)
	if ver < 1 {
		ver = 1
	}
	return configurationDoc{
		ID:                       cfg.ConfigID,
		Name:                     cfg.Name,
		NameNormalized:           cfg.NameNormalized,
		Description:              cfg.Description,
		Platform:                 cfg.Platform,
		LatestVersion:            ver,
		LatestRevisionID:         cfg.LatestRevisionID,
		LatestRevisionSHA256:     cfg.LatestRevisionSHA256,
		LatestSource:             string(cfg.LatestSource),
		LatestRequiredComponents: toComponentDocs(cfg.LatestRequiredComponents),
		CreatedBy:                cfg.CreatedBy,
		CreatedAt:                cfg.CreatedAt.UTC().Truncate(time.Millisecond),
		UpdatedAt:                cfg.UpdatedAt.UTC().Truncate(time.Millisecond),
	}
}

func fromConfigurationDoc(doc configurationDoc) domain.Configuration {
	var ver uint32
	if doc.LatestVersion > 0 {
		ver = uint32(doc.LatestVersion)
	}
	return domain.Configuration{
		ConfigID:                 doc.ID,
		Name:                     doc.Name,
		NameNormalized:           doc.NameNormalized,
		Description:              doc.Description,
		Platform:                 doc.Platform,
		LatestVersion:            ver,
		LatestRevisionID:         doc.LatestRevisionID,
		LatestRevisionSHA256:     doc.LatestRevisionSHA256,
		LatestSource:             domain.RevisionSource(doc.LatestSource),
		LatestRequiredComponents: fromComponentDocs(doc.LatestRequiredComponents),
		CreatedBy:                doc.CreatedBy,
		CreatedAt:                doc.CreatedAt.UTC(),
		UpdatedAt:                doc.UpdatedAt.UTC(),
	}
}

func encodeVersionCursor(version uint32) string {
	return base64.RawURLEncoding.EncodeToString([]byte("v:" + strconv.FormatUint(uint64(version), 10)))
}

func decodeVersionCursor(token string) (uint32, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return 0, err
	}
	s := string(raw)
	if len(s) < 3 || s[:2] != "v:" {
		return 0, errors.New("malformed version cursor")
	}
	n, err := strconv.ParseUint(s[2:], 10, 32)
	if err != nil || n == 0 || n > math.MaxInt32 {
		return 0, errors.New("invalid version cursor")
	}
	return uint32(n), nil
}
