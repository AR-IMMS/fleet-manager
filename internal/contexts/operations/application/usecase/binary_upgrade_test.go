package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

type fakeOpStore struct {
	ops map[string]domain.RestartOperation
}

func newFakeOpStore() *fakeOpStore {
	return &fakeOpStore{ops: map[string]domain.RestartOperation{}}
}

func (s *fakeOpStore) GetByID(_ context.Context, id string) (domain.RestartOperation, error) {
	op, ok := s.ops[id]
	if !ok {
		return domain.RestartOperation{}, domain.ErrOperationNotFound
	}
	return op, nil
}

func (s *fakeOpStore) GetByIdempotencyKey(_ context.Context, key string) (domain.RestartOperation, bool, error) {
	for _, op := range s.ops {
		if op.IdempotencyKey == key {
			return op, true, nil
		}
	}
	return domain.RestartOperation{}, false, nil
}

func (s *fakeOpStore) LatestForAgent(_ context.Context, agentID string) (domain.RestartOperation, bool, error) {
	var latest domain.RestartOperation
	var found bool
	for _, op := range s.ops {
		if op.AgentID != agentID {
			continue
		}
		if !found || op.RequestedAt.After(latest.RequestedAt) {
			latest = op
			found = true
		}
	}
	return latest, found, nil
}

func (s *fakeOpStore) CreatePending(_ context.Context, op domain.RestartOperation) error {
	if _, _, found := s.GetByIdempotencyKeyNoErr(op.IdempotencyKey); found {
		return domain.ErrIdempotencyConflict
	}
	s.ops[op.OperationID] = op
	return nil
}

func (s *fakeOpStore) GetByIdempotencyKeyNoErr(key string) (domain.RestartOperation, string, bool) {
	for id, op := range s.ops {
		if op.IdempotencyKey == key {
			return op, id, true
		}
	}
	return domain.RestartOperation{}, "", false
}

func (s *fakeOpStore) UpdateVerification(_ context.Context, op domain.RestartOperation) error {
	if _, ok := s.ops[op.OperationID]; !ok {
		return domain.ErrOperationNotFound
	}
	s.ops[op.OperationID] = op
	return nil
}

func (s *fakeOpStore) FindPendingByAgent(_ context.Context, agentID string) ([]domain.RestartOperation, error) {
	var out []domain.RestartOperation
	for _, op := range s.ops {
		if op.AgentID == agentID && op.Status == domain.RestartStatusPending {
			out = append(out, op)
		}
	}
	return out, nil
}

type fakeReleaseStore struct {
	rels map[string]domain.PackageRelease
}

func (s *fakeReleaseStore) Resolve(_ context.Context, pkg, ver, osName, arch string) (domain.PackageRelease, error) {
	rel, ok := s.rels[pkg+"|"+ver+"|"+osName+"|"+arch]
	if !ok {
		return domain.PackageRelease{}, domain.ErrPackageReleaseNotFound
	}
	return rel, nil
}

func (s *fakeReleaseStore) Upsert(_ context.Context, rel domain.PackageRelease) (domain.PackageRelease, error) {
	return rel, nil
}

type fakeDesiredStore struct {
	byAgent map[string]domain.AgentDesiredPackage
}

func (s *fakeDesiredStore) UpsertActive(_ context.Context, pkg domain.AgentDesiredPackage) error {
	if s.byAgent == nil {
		s.byAgent = map[string]domain.AgentDesiredPackage{}
	}
	s.byAgent[pkg.AgentID] = pkg
	return nil
}

func (s *fakeDesiredStore) GetActive(_ context.Context, agentID string) (domain.AgentDesiredPackage, bool, error) {
	pkg, ok := s.byAgent[agentID]
	if !ok || pkg.State != domain.DesiredPackageStateActive {
		return domain.AgentDesiredPackage{}, false, nil
	}
	return pkg, true, nil
}

func (s *fakeDesiredStore) MarkTerminal(_ context.Context, agentID, operationID string, state domain.DesiredPackageState, updatedAt time.Time) error {
	pkg, ok := s.byAgent[agentID]
	if ok && pkg.OperationID == operationID {
		pkg.State = state
		pkg.UpdatedAt = updatedAt
		s.byAgent[agentID] = pkg
	}
	return nil
}

type fakeControlClient struct {
	snap       port.AgentLiveHealth
	live       bool
	sendCalled bool
}

func (c *fakeControlClient) LiveHealth(string) (port.AgentLiveHealth, bool) {
	return c.snap, c.live
}

func (c *fakeControlClient) SendRestartCommand(context.Context, string) (uint64, error) {
	c.sendCalled = true
	return c.snap.StartTimeUnixNano, nil
}

type fakePresigner struct {
	prefix string
}

func (f fakePresigner) PresignGetObject(objectKey string, _ time.Time) (string, error) {
	return f.prefix + objectKey + "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Expires=900", nil
}

func TestBinaryUpgrade_HappyPathAndPresignedMinIO(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	agentID := "00000000-0000-4000-8000-000000000111"
	digest := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	opStore := newFakeOpStore()
	desiredStore := &fakeDesiredStore{}
	releaseStore := &fakeReleaseStore{
		rels: map[string]domain.PackageRelease{
			"ar-imms-otelcol|0.4.0|linux|amd64": {
				PackageName: domain.CollectorPackageName,
				Version:     "0.4.0",
				OS:          "linux",
				Arch:        "amd64",
				ObjectKey:   "releases/ar-imms-otelcol/0.4.0/linux/amd64/ar-imms-otelcol",
				SHA256:      digest,
				SizeBytes:   123456,
			},
		},
	}
	presigner := fakePresigner{prefix: "http://127.0.0.1:9000/ar-imms-artifacts/"}
	ctl := &fakeControlClient{
		live: true,
		snap: port.AgentLiveHealth{
			Live:              true,
			Healthy:           true,
			StartTimeUnixNano: 1000,
			OS:                "linux",
			Architecture:      "amd64",
			ServiceVersion:    "0.3.0",
		},
	}
	var audits []string
	uc := RestartCollectorUseCase{
		Control:   ctl,
		Store:     opStore,
		Releases:  releaseStore,
		Desired:   desiredStore,
		Presigner: presigner,
		Audit:     func(_ context.Context, action, _, _ string, _ map[string]string) { audits = append(audits, action) },
		Now:       func() time.Time { return now },
	}
	op, err := uc.Execute(context.Background(), RestartCollectorRequest{
		AgentID:        agentID,
		IdempotencyKey: "00000000-0000-4000-8000-000000000222",
		UpgradeBinary:  true,
		TargetVersion:  "0.4.0",
		ActorID:        "admin-1",
	})
	if err != nil {
		t.Fatalf("Execute upgrade: %v", err)
	}
	if ctl.sendCalled {
		t.Fatal("Mode B upgrade must not dispatch OpAMP CommandType_Restart directly")
	}
	if op.OperationType != domain.OperationTypeBinaryUpgrade || op.PreviousVersion != "0.3.0" || op.TargetVersion != "0.4.0" {
		t.Fatalf("unexpected op metadata: %+v", op)
	}
	active, ok, _ := desiredStore.GetActive(context.Background(), agentID)
	if !ok || active.OperationID != op.OperationID || active.SHA256 != digest || active.SizeBytes != 123456 {
		t.Fatalf("expected active desired package, got ok=%v pkg=%+v", ok, active)
	}

	// Idempotent replay returns exact same operation without failing cooldown.
	replay, err := uc.Execute(context.Background(), RestartCollectorRequest{
		AgentID:        agentID,
		IdempotencyKey: "00000000-0000-4000-8000-000000000222",
		UpgradeBinary:  true,
		TargetVersion:  "0.4.0",
		ActorID:        "admin-1",
	})
	if err != nil || replay.OperationID != op.OperationID {
		t.Fatalf("expected idempotent replay, got op=%+v err=%v", replay, err)
	}

	// Cooldown blocks a distinct idempotency key within 120s.
	if _, err := uc.Execute(context.Background(), RestartCollectorRequest{
		AgentID:        agentID,
		IdempotencyKey: "00000000-0000-4000-8000-000000000223",
		UpgradeBinary:  true,
		TargetVersion:  "0.4.0",
		ActorID:        "admin-1",
	}); !errors.Is(err, domain.ErrRestartCooldown) {
		t.Fatalf("expected ErrRestartCooldown, got %v", err)
	}

	// Status report phase transitions.
	statusUC := ReportPackageStatusUseCase{
		Store:   opStore,
		Desired: desiredStore,
		Now:     func() time.Time { return now.Add(5 * time.Second) },
	}
	if err := statusUC.Execute(context.Background(), domain.PackageStatusReport{
		AgentID:     agentID,
		OperationID: op.OperationID,
		PackageName: domain.CollectorPackageName,
		Status:      domain.PackageStatusDownloading,
	}); err != nil {
		t.Fatalf("status DOWNLOADING: %v", err)
	}

	// Reconciler sees new start time + healthy + new version 0.4.0.
	reconciler := RestartHealthReconciler{
		Store:   opStore,
		Desired: desiredStore,
		Audit:   func(_ context.Context, action, _, _ string, _ map[string]string) { audits = append(audits, action) },
	}
	if err := reconciler.OnHealthReportedWithVersion(context.Background(), agentID, true, 2000, "0.4.0", now.Add(20*time.Second)); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	finalOp, _ := opStore.GetByID(context.Background(), op.OperationID)
	if finalOp.Status != domain.RestartStatusVerifiedHealthy || finalOp.NewVersion != "0.4.0" || finalOp.NewStartTimeUnixNano != 2000 {
		t.Fatalf("expected VERIFIED_HEALTHY, got %+v", finalOp)
	}
	if _, stillActive, _ := desiredStore.GetActive(context.Background(), agentID); stillActive {
		t.Fatal("expected desired package to be marked terminal after VERIFIED_HEALTHY")
	}
	if len(audits) != 2 || audits[0] != "fleet.binary_upgrade.requested" || audits[1] != "fleet.binary_upgrade.completed" {
		t.Fatalf("unexpected audits: %v", audits)
	}
}

func TestBinaryUpgrade_AgentRollbackFailureAndUnknownRelease(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	agentID := "00000000-0000-4000-8000-000000000333"
	opStore := newFakeOpStore()
	desiredStore := &fakeDesiredStore{}
	releaseStore := &fakeReleaseStore{rels: map[string]domain.PackageRelease{
		"ar-imms-otelcol|0.4.0|windows|amd64": {
			PackageName: domain.CollectorPackageName,
			Version:     "0.4.0",
			OS:          "windows",
			Arch:        "amd64",
			DownloadURL: "https://artifacts.example.com/otelcol.exe",
			SHA256:      "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		},
	}}
	ctl := &fakeControlClient{
		live: true,
		snap: port.AgentLiveHealth{Live: true, Healthy: true, StartTimeUnixNano: 500, OS: "windows", Architecture: "amd64", ServiceVersion: "0.3.0"},
	}
	uc := RestartCollectorUseCase{
		Control:  ctl,
		Store:    opStore,
		Releases: releaseStore,
		Desired:  desiredStore,
		Now:      func() time.Time { return now },
	}
	if _, err := uc.Execute(context.Background(), RestartCollectorRequest{
		AgentID: agentID, IdempotencyKey: "k-missing", UpgradeBinary: true, TargetVersion: "9.9.9", ActorID: "admin-1",
	}); !errors.Is(err, domain.ErrPackageReleaseNotFound) {
		t.Fatalf("expected ErrPackageReleaseNotFound, got %v", err)
	}
	if _, err := uc.Execute(context.Background(), RestartCollectorRequest{
		AgentID: agentID, IdempotencyKey: "k-badflag", UpgradeBinary: false, TargetVersion: "0.4.0", ActorID: "admin-1",
	}); !errors.Is(err, domain.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest, got %v", err)
	}

	op, err := uc.Execute(context.Background(), RestartCollectorRequest{
		AgentID: agentID, IdempotencyKey: "k-win-1", UpgradeBinary: true, TargetVersion: "0.4.0", ActorID: "admin-1",
	})
	if err != nil {
		t.Fatalf("execute win upgrade: %v", err)
	}
	statusUC := ReportPackageStatusUseCase{Store: opStore, Desired: desiredStore, Now: func() time.Time { return now.Add(10 * time.Second) }}
	if err := statusUC.Execute(context.Background(), domain.PackageStatusReport{
		AgentID:      agentID,
		OperationID:  op.OperationID,
		PackageName:  domain.CollectorPackageName,
		Status:       domain.PackageStatusInstallFailed,
		ErrorMessage: "collector exited early during health window",
		RolledBack:   true,
	}); err != nil {
		t.Fatalf("report failure: %v", err)
	}
	failed, _ := opStore.GetByID(context.Background(), op.OperationID)
	if failed.Status != domain.RestartStatusFailed || !failed.RolledBack || failed.PackageStatus != domain.PackageStatusInstallFailed {
		t.Fatalf("expected FAILED rolled_back=true, got %+v", failed)
	}
}
