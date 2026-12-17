package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	packageReleasesCollection      = "fleet_package_releases"
	agentDesiredPackagesCollection = "fleet_agent_desired_packages"
)

func initializePackageSchemas(ctx context.Context, database *mongo.Database) error {
	for _, col := range []string{packageReleasesCollection, agentDesiredPackagesCollection} {
		if err := database.CreateCollection(ctx, col); err != nil {
			var cmdErr mongo.CommandError
			if !errors.As(err, &cmdErr) || cmdErr.Code != 48 {
				return fmt.Errorf("create operations collection %q: %w", col, err)
			}
		}
	}
	relIdx := []mongo.IndexModel{
		{
			Keys: bson.D{
				{Key: "package_name", Value: 1},
				{Key: "version", Value: 1},
				{Key: "os", Value: 1},
				{Key: "arch", Value: 1},
			},
			Options: options.Index().SetName("ux_package_releases_key").SetUnique(true),
		},
	}
	if _, err := database.Collection(packageReleasesCollection).Indexes().CreateMany(ctx, relIdx); err != nil {
		return fmt.Errorf("create operations %q indexes: %w", packageReleasesCollection, err)
	}
	desIdx := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "operation_id", Value: 1}},
			Options: options.Index().SetName("ix_agent_desired_packages_op"),
		},
	}
	if _, err := database.Collection(agentDesiredPackagesCollection).Indexes().CreateMany(ctx, desIdx); err != nil {
		return fmt.Errorf("create operations %q indexes: %w", agentDesiredPackagesCollection, err)
	}
	return nil
}

type packageReleaseDoc struct {
	ReleaseID       string    `bson:"_id"`
	PackageName     string    `bson:"package_name"`
	Version         string    `bson:"version"`
	OS              string    `bson:"os"`
	Arch            string    `bson:"arch"`
	ObjectKey       string    `bson:"object_key,omitempty"`
	DownloadURL     string    `bson:"download_url,omitempty"`
	SHA256          string    `bson:"sha256"`
	SizeBytes       int64     `bson:"size_bytes,omitempty"`
	MinConfigCompat string    `bson:"min_config_compat,omitempty"`
	PublishedAt     time.Time `bson:"published_at"`
	Deprecated      bool      `bson:"deprecated,omitempty"`
}

// MongoPackageReleaseStore persists package release manifests for remote binary upgrades.
type MongoPackageReleaseStore struct {
	collection *mongo.Collection
}

// NewMongoPackageReleaseStore constructs a MongoDB-backed PackageReleaseStore.
func NewMongoPackageReleaseStore(database *mongo.Database) (*MongoPackageReleaseStore, error) {
	if database == nil {
		return nil, errors.New("operations database handle is required")
	}
	return &MongoPackageReleaseStore{collection: database.Collection(packageReleasesCollection)}, nil
}

// Resolve looks up a non-deprecated release for (packageName, version, osName, arch).
func (s *MongoPackageReleaseStore) Resolve(ctx context.Context, packageName, version, osName, arch string) (domain.PackageRelease, error) {
	filter := bson.M{
		"package_name": strings.TrimSpace(packageName),
		"version":      strings.TrimSpace(version),
		"os":           strings.ToLower(strings.TrimSpace(osName)),
		"arch":         strings.ToLower(strings.TrimSpace(arch)),
		"deprecated":   bson.M{"$ne": true},
	}
	var doc packageReleaseDoc
	err := s.collection.FindOne(ctx, filter).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.PackageRelease{}, domain.ErrPackageReleaseNotFound
		}
		return domain.PackageRelease{}, fmt.Errorf("%w: resolve package release: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return fromReleaseDoc(doc), nil
}

// Upsert inserts or replaces a validated PackageRelease keyed by (package_name, version, os, arch).
func (s *MongoPackageReleaseStore) Upsert(ctx context.Context, rel domain.PackageRelease) (domain.PackageRelease, error) {
	clean, err := rel.Validate()
	if err != nil {
		return domain.PackageRelease{}, err
	}
	if strings.TrimSpace(clean.ReleaseID) == "" {
		id, idErr := domain.NewSnapshotID()
		if idErr != nil {
			return domain.PackageRelease{}, idErr
		}
		clean.ReleaseID = id
	}
	if clean.PublishedAt.IsZero() {
		clean.PublishedAt = time.Now().UTC()
	}
	filter := bson.M{
		"package_name": clean.PackageName,
		"version":      clean.Version,
		"os":           clean.OS,
		"arch":         clean.Arch,
	}
	update := bson.M{
		"$set": bson.M{
			"object_key":        clean.ObjectKey,
			"download_url":      clean.DownloadURL,
			"sha256":            clean.SHA256,
			"size_bytes":        clean.SizeBytes,
			"min_config_compat": clean.MinConfigCompat,
			"published_at":      clean.PublishedAt.UTC().Truncate(time.Millisecond),
			"deprecated":        clean.Deprecated,
		},
		"$setOnInsert": bson.M{
			"_id": clean.ReleaseID,
		},
	}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)
	var saved packageReleaseDoc
	if err := s.collection.FindOneAndUpdate(ctx, filter, update, opts).Decode(&saved); err != nil {
		return domain.PackageRelease{}, fmt.Errorf("%w: upsert package release: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return fromReleaseDoc(saved), nil
}

// SeedReleaseEntry matches JSON entries in FLEET_PACKAGE_RELEASES_FILE / FLEET_PACKAGE_RELEASES_JSON.
type SeedReleaseEntry struct {
	PackageName     string `json:"package_name"`
	Version         string `json:"version"`
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	ObjectKey       string `json:"object_key"`
	DownloadURL     string `json:"download_url"`
	SHA256          string `json:"sha256"`
	SizeBytes       int64  `json:"size_bytes"`
	MinConfigCompat string `json:"min_config_compat"`
}

// SeedFromJSON reads release seed entries from inline JSON or a JSON file path and upserts them idempotently.
func (s *MongoPackageReleaseStore) SeedFromJSON(ctx context.Context, filePath, rawJSON string) error {
	raw := strings.TrimSpace(rawJSON)
	if raw == "" && strings.TrimSpace(filePath) != "" {
		data, err := os.ReadFile(strings.TrimSpace(filePath))
		if err != nil {
			return fmt.Errorf("read package releases seed file: %w", err)
		}
		raw = strings.TrimSpace(string(data))
	}
	if raw == "" {
		return nil
	}
	var entries []SeedReleaseEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return fmt.Errorf("parse package releases JSON: %w", err)
	}
	for i, entry := range entries {
		pkgName := strings.TrimSpace(entry.PackageName)
		if pkgName == "" {
			pkgName = domain.CollectorPackageName
		}
		if _, err := s.Upsert(ctx, domain.PackageRelease{
			PackageName:     pkgName,
			Version:         entry.Version,
			OS:              entry.OS,
			Arch:            entry.Arch,
			ObjectKey:       entry.ObjectKey,
			DownloadURL:     entry.DownloadURL,
			SHA256:          entry.SHA256,
			SizeBytes:       entry.SizeBytes,
			MinConfigCompat: entry.MinConfigCompat,
		}); err != nil {
			return fmt.Errorf("seed package release[%d]: %w", i, err)
		}
	}
	return nil
}

func fromReleaseDoc(doc packageReleaseDoc) domain.PackageRelease {
	return domain.PackageRelease{
		ReleaseID:       doc.ReleaseID,
		PackageName:     doc.PackageName,
		Version:         doc.Version,
		OS:              doc.OS,
		Arch:            doc.Arch,
		ObjectKey:       doc.ObjectKey,
		DownloadURL:     doc.DownloadURL,
		SHA256:          doc.SHA256,
		SizeBytes:       doc.SizeBytes,
		MinConfigCompat: doc.MinConfigCompat,
		PublishedAt:     doc.PublishedAt.UTC(),
		Deprecated:      doc.Deprecated,
	}
}

type agentDesiredPackageDoc struct {
	AgentID     string    `bson:"_id"`
	OperationID string    `bson:"operation_id"`
	PackageName string    `bson:"package_name"`
	Version     string    `bson:"version"`
	DownloadURL string    `bson:"download_url"`
	SHA256      string    `bson:"sha256"`
	SizeBytes   int64     `bson:"size_bytes,omitempty"`
	State       string    `bson:"state"`
	UpdatedAt   time.Time `bson:"updated_at"`
}

// MongoAgentDesiredPackageStore persists Mode B per-agent active upgrade directives.
type MongoAgentDesiredPackageStore struct {
	collection *mongo.Collection
}

// NewMongoAgentDesiredPackageStore constructs a MongoDB-backed AgentDesiredPackageStore.
func NewMongoAgentDesiredPackageStore(database *mongo.Database) (*MongoAgentDesiredPackageStore, error) {
	if database == nil {
		return nil, errors.New("operations database handle is required")
	}
	return &MongoAgentDesiredPackageStore{collection: database.Collection(agentDesiredPackagesCollection)}, nil
}

// UpsertActive sets the active desired upgrade directive for one agent.
func (s *MongoAgentDesiredPackageStore) UpsertActive(ctx context.Context, pkg domain.AgentDesiredPackage) error {
	update := bson.M{"$set": agentDesiredPackageDoc{
		AgentID:     pkg.AgentID,
		OperationID: pkg.OperationID,
		PackageName: pkg.PackageName,
		Version:     pkg.Version,
		DownloadURL: pkg.DownloadURL,
		SHA256:      pkg.SHA256,
		SizeBytes:   pkg.SizeBytes,
		State:       string(domain.DesiredPackageStateActive),
		UpdatedAt:   pkg.UpdatedAt.UTC().Truncate(time.Millisecond),
	}}
	if _, err := s.collection.UpdateByID(ctx, pkg.AgentID, update, options.UpdateOne().SetUpsert(true)); err != nil {
		return fmt.Errorf("%w: upsert desired package: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return nil
}

// GetActive fetches an ACTIVE desired package directive for agentID if present.
func (s *MongoAgentDesiredPackageStore) GetActive(ctx context.Context, agentID string) (domain.AgentDesiredPackage, bool, error) {
	var doc agentDesiredPackageDoc
	err := s.collection.FindOne(ctx, bson.M{
		"_id":   strings.TrimSpace(agentID),
		"state": string(domain.DesiredPackageStateActive),
	}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return domain.AgentDesiredPackage{}, false, nil
		}
		return domain.AgentDesiredPackage{}, false, fmt.Errorf("%w: get desired package: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return domain.AgentDesiredPackage{
		AgentID:     doc.AgentID,
		OperationID: doc.OperationID,
		PackageName: doc.PackageName,
		Version:     doc.Version,
		DownloadURL: doc.DownloadURL,
		SHA256:      doc.SHA256,
		SizeBytes:   doc.SizeBytes,
		State:       domain.DesiredPackageState(doc.State),
		UpdatedAt:   doc.UpdatedAt.UTC(),
	}, true, nil
}

// MarkTerminal updates a matching operation's desired package to COMPLETED or FAILED.
func (s *MongoAgentDesiredPackageStore) MarkTerminal(ctx context.Context, agentID, operationID string, state domain.DesiredPackageState, updatedAt time.Time) error {
	_, err := s.collection.UpdateOne(ctx,
		bson.M{"_id": strings.TrimSpace(agentID), "operation_id": strings.TrimSpace(operationID)},
		bson.M{"$set": bson.M{"state": string(state), "updated_at": updatedAt.UTC().Truncate(time.Millisecond)}},
	)
	if err != nil {
		return fmt.Errorf("%w: mark desired package terminal: %v", domain.ErrOperationsStoreUnavailable, err)
	}
	return nil
}
