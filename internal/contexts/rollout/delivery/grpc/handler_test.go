package grpc

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
	fleetrolloutv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/rollout/v1"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	grpcAgentID = "11111111-1111-4111-8111-111111111111"
	grpcRev1ID  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	grpcRev2ID  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

type memRevReader struct {
	items map[string]port.RevisionSnapshot
}

func (m memRevReader) GetValidatedRevision(_ context.Context, id string) (port.RevisionSnapshot, error) {
	rev, ok := m.items[id]
	if !ok {
		return port.RevisionSnapshot{}, domain.ErrRevisionNotFound
	}
	return rev, nil
}

type memStore struct {
	byAgent map[string]domain.Assignment
}

func (s *memStore) GetByAgentID(_ context.Context, id string) (domain.Assignment, error) {
	a, ok := s.byAgent[id]
	if !ok {
		return domain.Assignment{}, domain.ErrAssignmentNotFound
	}
	return a, nil
}

func (s *memStore) Upsert(_ context.Context, a domain.Assignment) error {
	s.byAgent[a.AgentID] = a
	return nil
}

type stubDelivery struct {
	compat port.CompatibilityCheck
}

func (d stubDelivery) CheckLiveCompatibility(context.Context, string, []port.RevisionComponent) (port.CompatibilityCheck, error) {
	return d.compat, nil
}

func (d stubDelivery) PushRemoteConfig(context.Context, string, string, []byte, []byte) error {
	return nil
}

type memDepStore struct {
	mu     sync.Mutex
	byID   map[string]domain.Deployment
	byIdem map[string]string
}

func newMemDepStore() *memDepStore {
	return &memDepStore{byID: map[string]domain.Deployment{}, byIdem: map[string]string{}}
}

func (s *memDepStore) CreateOrGetByIdempotencyKey(_ context.Context, dep domain.Deployment) (domain.Deployment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byIdem[dep.IdempotencyKey]; ok {
		existing := s.byID[id]
		if existing.RequestHash != dep.RequestHash {
			return domain.Deployment{}, false, domain.ErrIdempotencyConflict
		}
		return existing.Clone(), true, nil
	}
	s.byID[dep.DeploymentID] = dep.Clone()
	s.byIdem[dep.IdempotencyKey] = dep.DeploymentID
	return dep.Clone(), false, nil
}

func (s *memDepStore) GetByID(_ context.Context, deploymentID string) (domain.Deployment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dep, ok := s.byID[deploymentID]
	if !ok {
		return domain.Deployment{}, domain.ErrDeploymentNotFound
	}
	return dep.Clone(), nil
}

func (s *memDepStore) List(_ context.Context, query port.DeploymentListQuery) (port.DeploymentPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []domain.Deployment
	for _, d := range s.byID {
		if query.Status != "" && d.Status != query.Status {
			continue
		}
		items = append(items, d.Clone())
	}
	slices.SortFunc(items, func(a, b domain.Deployment) int {
		return strings.Compare(b.DeploymentID, a.DeploymentID)
	})
	return port.DeploymentPage{Items: items}, nil
}

func (s *memDepStore) UpdateTarget(_ context.Context, deploymentID, agentID string, update port.DeploymentTargetUpdate) (domain.Deployment, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dep, ok := s.byID[deploymentID]
	if !ok {
		return domain.Deployment{}, false, domain.ErrDeploymentNotFound
	}
	for i := range dep.Targets {
		if dep.Targets[i].AgentID == agentID {
			if update.OnlyIfCurrentState != "" && dep.Targets[i].State != update.OnlyIfCurrentState {
				return dep.Clone(), false, nil
			}
			dep.Targets[i].State = update.State
			if update.ManagedBy != "" {
				dep.Targets[i].ManagedBy = update.ManagedBy
			}
			dep.Targets[i].SkipReason = update.SkipReason
			if update.PreviousRevisionID != "" {
				dep.Targets[i].PreviousRevisionID = update.PreviousRevisionID
			}
			dep.Targets[i].LastError = update.LastError
			dep.Targets[i].UpdatedAt = update.UpdatedAt
			dep.Summary, dep.Status = domain.ComputeDeploymentSummary(dep.Targets)
			s.byID[deploymentID] = dep
			return dep.Clone(), true, nil
		}
	}
	return domain.Deployment{}, false, domain.ErrDeploymentTargetNotFound
}

func (s *memDepStore) FindPendingOfflineByAgentID(_ context.Context, agentID string) ([]domain.Deployment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Deployment
	for _, d := range s.byID {
		for _, tgt := range d.Targets {
			if tgt.AgentID == agentID && tgt.State == domain.TargetStatePendingOffline {
				out = append(out, d.Clone())
				break
			}
		}
	}
	return out, nil
}

func dialRolloutBufConn(t *testing.T, compat port.CompatibilityCheck) (fleetrolloutv1.RolloutServiceClient, port.ReconcilerDispatcher) {
	t.Helper()
	h1 := strings.Repeat("1", 64)
	h2 := strings.Repeat("2", 64)
	store := &memStore{byAgent: map[string]domain.Assignment{}}
	depStore := newMemDepStore()
	revs := memRevReader{items: map[string]port.RevisionSnapshot{
		grpcRev1ID: {RevisionID: grpcRev1ID, SHA256: h1, RawYAML: "receivers:\n  otlp:\n"},
		grpcRev2ID: {RevisionID: grpcRev2ID, SHA256: h2, RawYAML: "receivers:\n  nop:\n"},
	}}
	uc := usecase.AgentReconcilerUseCase{
		Revisions:   revs,
		Delivery:    stubDelivery{compat: compat},
		Store:       store,
		Deployments: depStore,
	}
	dispatcher, err := restateclient.NewDirectDispatcher(uc)
	if err != nil {
		t.Fatalf("NewDirectDispatcher failed: %v", err)
	}
	directRunner, err := restateclient.NewDirectDeploymentDispatcher(dispatcher, depStore)
	if err != nil {
		t.Fatalf("NewDirectDeploymentDispatcher failed: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = directRunner.Stop(stopCtx)
	})
	handler, err := NewHandler(Dependencies{
		Dispatcher: dispatcher,
		Deployments: usecase.DeploymentUseCase{
			Revisions:   revs,
			Deployments: depStore,
			Reconciler:  dispatcher,
			Runner:      directRunner,
		},
	})
	if err != nil {
		t.Fatalf("NewHandler failed: %v", err)
	}
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	handler.Register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	conn, err := grpc.NewClient(
		"passthrough:///bufconn",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return fleetrolloutv1.NewRolloutServiceClient(conn), dispatcher
}

func TestRolloutServiceAssignConvergeFailAndRollback(t *testing.T) {
	client, dispatcher := dialRolloutBufConn(t, port.CompatibilityCheck{
		EnrollmentID: "enroll-1",
		Live:         true,
		OS:           "linux",
		Compatible:   true,
	})

	// Missing actor metadata fails closed.
	if _, err := client.AssignAgent(context.Background(), &fleetrolloutv1.AssignAgentRequest{
		AgentId:    grpcAgentID,
		RevisionId: grpcRev1ID,
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied without x-arimms-actor-id, got %v", err)
	}

	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "operator-1"))

	// Assign v1 -> RECEIVED.
	res1, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{
		AgentId:        grpcAgentID,
		RevisionId:     grpcRev1ID,
		IdempotencyKey: "idem-assign-v1-0001",
	})
	if err != nil || res1.GetAssignment().GetState() != fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_RECEIVED {
		t.Fatalf("Assign v1 unexpected: res=%+v err=%v", res1, err)
	}

	// Edge-case: Message N = APPLIED, Message N+1 = EffectiveConfig + Healthy -> EFFECTIVE.
	h1 := strings.Repeat("1", 64)
	if err := dispatcher.NotifyStatus(ctx, port.StatusNotification{
		AgentID: grpcAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", HasRemoteConfigStatus: true, ReportedHashHex: h1, Status: "APPLIED", ReportedAt: time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.NotifyStatus(ctx, port.StatusNotification{
		AgentID: grpcAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", EffectiveConfigPresent: true, EffectiveConfigHashHex: strings.Repeat("e", 64), CurrentHealthy: true, ReportedAt: time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}

	got1, err := client.GetAssignment(ctx, &fleetrolloutv1.GetAssignmentRequest{AgentId: grpcAgentID})
	if err != nil || got1.GetAssignment().GetState() != fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_EFFECTIVE {
		t.Fatalf("expected EFFECTIVE after split status+effective messages, got %+v err=%v", got1, err)
	}

	// Assign v2 -> FAIL -> Rollback -> ReleaseManual.
	if _, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{AgentId: grpcAgentID, RevisionId: grpcRev2ID}); err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.NotifyStatus(ctx, port.StatusNotification{
		AgentID: grpcAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", HasRemoteConfigStatus: true, ReportedHashHex: strings.Repeat("2", 64), Status: "FAILED", ErrorMessage: "bad port"},
	}); err != nil {
		t.Fatal(err)
	}
	rb, err := client.RollbackAgent(ctx, &fleetrolloutv1.RollbackAgentRequest{AgentId: grpcAgentID, IdempotencyKey: "idem-rollback-0001"})
	if err != nil || rb.GetAssignment().GetDesiredRevisionId() != grpcRev1ID {
		t.Fatalf("Rollback failed: %+v err=%v", rb, err)
	}

	rel, err := client.ReleaseManualOwnership(ctx, &fleetrolloutv1.ReleaseManualOwnershipRequest{AgentId: grpcAgentID})
	if err != nil || rel.GetAssignment().GetManagedBy() != fleetrolloutv1.ManagedBy_MANAGED_BY_POLICY {
		t.Fatalf("ReleaseManualOwnership failed: %+v err=%v", rel, err)
	}
}

func TestRolloutServiceNonLinuxBranchErrorInfo(t *testing.T) {
	client, _ := dialRolloutBufConn(t, port.CompatibilityCheck{
		EnrollmentID: "enroll-1",
		Live:         true,
		OS:           "windows",
	})
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "operator-1"))
	_, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{AgentId: grpcAgentID, RevisionId: grpcRev1ID})
	st := status.Convert(err)
	if st.Code() != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition for non-Linux target, got %s (%v)", st.Code(), err)
	}
	var info *errdetails.ErrorInfo
	for _, d := range st.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			info = ei
		}
	}
	if info == nil || info.Metadata["branchTag"] != "BRANCH[G02-P05-NonLinuxRemoteConfig]" {
		t.Fatalf("expected NonLinux branchTag in ErrorInfo, got %+v", info)
	}
	if !errors.Is(brancherr.NewDeferred("X", "BRANCH[G02-P05-ConfigFragmentComposition]", "x"), brancherr.ErrBranchDeferred) {
		t.Fatal("expected deferred branch check")
	}
}

func TestRolloutServiceDeploymentsAndRollbackTargetE2E(t *testing.T) {
	client, dispatcher := dialRolloutBufConn(t, port.CompatibilityCheck{
		EnrollmentID: "enroll-1",
		Live:         true,
		OS:           "linux",
		Compatible:   true,
	})
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "deploy-operator"))

	// Seed v1 effective on grpcAgentID so previous_revision_id is recorded when deployment applies v2.
	if _, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{
		AgentId:    grpcAgentID,
		RevisionId: grpcRev1ID,
	}); err != nil {
		t.Fatal(err)
	}
	h1 := strings.Repeat("1", 64)
	_ = dispatcher.NotifyStatus(ctx, port.StatusNotification{
		AgentID: grpcAgentID,
		Report:  domain.StatusReport{EnrollmentID: "enroll-1", HasRemoteConfigStatus: true, ReportedHashHex: h1, Status: "APPLIED", EffectiveConfigPresent: true, EffectiveConfigHashHex: h1, CurrentHealthy: true, ReportedAt: time.Now().UTC()},
	})
	if _, err := client.ReleaseManualOwnership(ctx, &fleetrolloutv1.ReleaseManualOwnershipRequest{AgentId: grpcAgentID}); err != nil {
		t.Fatal(err)
	}

	// Deferred branch checks on CreateDeployment.
	_, err := client.CreateDeployment(ctx, &fleetrolloutv1.CreateDeploymentRequest{
		RevisionId:     grpcRev2ID,
		TargetAgentIds: []string{grpcAgentID},
		IdempotencyKey: "idem-canary-000001",
		CanaryPercent:  25,
	})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for canary rollout, got %v", err)
	}

	// CreateDeployment -> wait for fan-out -> verify GetDeployment + ListDeployments -> RollbackDeploymentTarget.
	depResp, err := client.CreateDeployment(ctx, &fleetrolloutv1.CreateDeploymentRequest{
		RevisionId:     grpcRev2ID,
		TargetAgentIds: []string{grpcAgentID},
		IdempotencyKey: "dep-e2e-key-000001",
	})
	if err != nil || depResp.GetDeduplicated() {
		t.Fatalf("CreateDeployment failed: %+v err=%v", depResp, err)
	}
	depID := depResp.GetDeployment().GetDeploymentId()

	// Different payload on same IdempotencyKey -> AlreadyExists.
	if _, err := client.CreateDeployment(ctx, &fleetrolloutv1.CreateDeploymentRequest{
		RevisionId:     grpcRev1ID,
		TargetAgentIds: []string{grpcAgentID},
		IdempotencyKey: "dep-e2e-key-000001",
	}); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("expected AlreadyExists on idempotency conflict, got %v", err)
	}

	// Wait for async DirectDeploymentDispatcher to transition target to IN_PROGRESS, then converge via NotifyStatus.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := client.GetDeployment(ctx, &fleetrolloutv1.GetDeploymentRequest{DeploymentId: depID})
		if err == nil && got.GetDeployment().GetSummary().GetInProgress() == 1 && got.GetDeployment().GetTargets()[0].GetManagedBy() == fleetrolloutv1.ManagedBy_MANAGED_BY_DEPLOYMENT {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	listResp, err := client.ListDeployments(ctx, &fleetrolloutv1.ListDeploymentsRequest{Limit: 10})
	if err != nil || len(listResp.GetItems()) != 1 {
		t.Fatalf("ListDeployments unexpected: %+v err=%v", listResp, err)
	}

	rbResp, err := client.RollbackDeploymentTarget(ctx, &fleetrolloutv1.RollbackDeploymentTargetRequest{
		DeploymentId:   depID,
		AgentId:        grpcAgentID,
		IdempotencyKey: "rb-target-key-0001",
	})
	if err != nil || rbResp.GetAssignment().GetDesiredRevisionId() != grpcRev1ID {
		t.Fatalf("RollbackDeploymentTarget failed: %+v err=%v", rbResp, err)
	}
}
