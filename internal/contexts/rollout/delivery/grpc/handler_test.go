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
	rolloutdispatcher "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/dispatcher"
	fleetrolloutv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/rollout/v1"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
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

func (s *memStore) ListPolicyManaged(context.Context) ([]domain.Assignment, error) {
	var out []domain.Assignment
	for _, a := range s.byAgent {
		if a.ManagedBy == domain.ManagedByPolicy {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *memStore) ListPending(context.Context) ([]domain.Assignment, error) {
	var out []domain.Assignment
	for _, a := range s.byAgent {
		if a.DeriveState() == domain.AssignmentStatePending {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *memStore) FindByAgentIDs(_ context.Context, agentIDs []string) (map[string]domain.Assignment, error) {
	out := make(map[string]domain.Assignment, len(agentIDs))
	for _, id := range agentIDs {
		if a, ok := s.byAgent[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

type memPolicyRepo struct {
	mu   sync.Mutex
	byID map[string]domain.Policy
}

func newMemPolicyRepo() *memPolicyRepo {
	return &memPolicyRepo{byID: map[string]domain.Policy{}}
}

func (r *memPolicyRepo) Create(_ context.Context, p domain.Policy) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.byID {
		if e.Name == p.Name {
			return domain.ErrPolicyNameConflict
		}
	}
	r.byID[p.PolicyID] = p.Clone()
	return nil
}

func (r *memPolicyRepo) GetByID(_ context.Context, id string) (domain.Policy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.byID[id]
	if !ok {
		return domain.Policy{}, domain.ErrPolicyNotFound
	}
	return p.Clone(), nil
}

func (r *memPolicyRepo) List(_ context.Context, q port.PolicyListQuery) (port.PolicyPage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var items []domain.Policy
	for _, p := range r.byID {
		if q.HasEnabled && p.Enabled != q.Enabled {
			continue
		}
		items = append(items, p.Clone())
	}
	return port.PolicyPage{Items: items}, nil
}

func (r *memPolicyRepo) ListEnabled(context.Context) ([]domain.Policy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.Policy
	for _, p := range r.byID {
		if p.Enabled {
			out = append(out, p.Clone())
		}
	}
	return out, nil
}

func (r *memPolicyRepo) Update(_ context.Context, p domain.Policy) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[p.PolicyID]; !ok {
		return domain.ErrPolicyNotFound
	}
	r.byID[p.PolicyID] = p.Clone()
	return nil
}

func (r *memPolicyRepo) Delete(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[id]; !ok {
		return domain.ErrPolicyNotFound
	}
	delete(r.byID, id)
	return nil
}

type memAgentDir struct {
	agents []port.LiveAgent
}

func (d memAgentDir) ListAgents() []port.LiveAgent { return d.agents }
func (d memAgentDir) GetAgent(id string) (port.LiveAgent, bool) {
	for _, a := range d.agents {
		if a.AgentID == id {
			return a, true
		}
	}
	return port.LiveAgent{}, false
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
			prevStatus := dep.Status
			dep.Summary, dep.Status = domain.ComputeDeploymentSummary(dep.Targets)
			if prevStatus == domain.DeploymentStatusScheduled || prevStatus == domain.DeploymentStatusPaused || prevStatus == domain.DeploymentStatusRolledBack || prevStatus == domain.DeploymentStatusCancelled {
				dep.Status = prevStatus
			}
			s.byID[deploymentID] = dep
			return dep.Clone(), true, nil
		}
	}
	return domain.Deployment{}, false, domain.ErrDeploymentTargetNotFound
}

func (s *memDepStore) ListActiveStaged(_ context.Context) ([]domain.Deployment, error) {
	return nil, nil
}

func (s *memDepStore) UpdateDeploymentProgress(_ context.Context, deploymentID string, status domain.DeploymentStatus, currentWave int, pausedReason string, updatedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dep, ok := s.byID[deploymentID]
	if !ok {
		return domain.ErrDeploymentNotFound
	}
	dep.Status = status
	dep.CurrentWave = currentWave
	dep.PausedReason = pausedReason
	dep.UpdatedAt = updatedAt
	s.byID[deploymentID] = dep
	return nil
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
		Revisions: revs,
		Delivery:  stubDelivery{compat: compat},
		Store:     store,
	}
	dispatcher, err := rolloutdispatcher.NewDirectDispatcher(uc)
	if err != nil {
		t.Fatalf("NewDirectDispatcher failed: %v", err)
	}
	directRunner, err := rolloutdispatcher.NewDirectDeploymentDispatcher(dispatcher, depStore)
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
			Assignments: store,
			Reconciler:  dispatcher,
			Runner:      directRunner,
		},
		Policies: usecase.PolicyUseCase{
			Policies:   newMemPolicyRepo(),
			Revisions:  revs,
			Agents:     memAgentDir{agents: []port.LiveAgent{{AgentID: grpcAgentID, EnrollmentID: "enroll-1", OS: "linux", Env: "prod", Online: true, ComponentsComplete: true}}},
			Store:      store,
			Reconciler: dispatcher,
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

	// Assign v1 -> PENDING.
	res1, err := client.AssignAgent(ctx, &fleetrolloutv1.AssignAgentRequest{
		AgentId:        grpcAgentID,
		RevisionId:     grpcRev1ID,
		IdempotencyKey: "idem-assign-v1-0001",
	})
	if err != nil || res1.GetAssignment().GetState() != fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_PENDING {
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
	if err != nil || got1.GetAssignment().GetState() != fleetrolloutv1.AssignmentState_ASSIGNMENT_STATE_CONVERGED {
		t.Fatalf("expected CONVERGED after split status+effective messages, got %+v err=%v", got1, err)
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
		OS:           "darwin",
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

	// Deferred branch check on CreateDeployment (TargetQuery remains deferred).
	_, err := client.CreateDeployment(ctx, &fleetrolloutv1.CreateDeploymentRequest{
		RevisionId:     grpcRev2ID,
		TargetAgentIds: []string{grpcAgentID},
		IdempotencyKey: "idem-query-000001",
		TargetQuery:    "env=prod",
	})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("expected Unimplemented for dynamic target_query rollout, got %v", err)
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

	// Wait for async DirectDeploymentDispatcher to transition target to DISPATCHED, then verify summary & RollbackTarget.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := client.GetDeployment(ctx, &fleetrolloutv1.GetDeploymentRequest{DeploymentId: depID})
		if err == nil && got.GetDeployment().GetSummary().GetDispatched() == 1 {
			tgts, tErr := client.ListDeploymentTargets(ctx, &fleetrolloutv1.ListDeploymentTargetsRequest{DeploymentId: depID, Limit: 10})
			if tErr == nil && len(tgts.GetItems()) == 1 && tgts.GetItems()[0].GetManagedBy() == fleetrolloutv1.ManagedBy_MANAGED_BY_MANUAL {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	listResp, err := client.ListDeployments(ctx, &fleetrolloutv1.ListDeploymentsRequest{Limit: 10})
	if err != nil || len(listResp.GetItems()) != 1 {
		t.Fatalf("ListDeployments unexpected: %+v err=%v", listResp, err)
	}

	canaryResp, err := client.CreateDeployment(ctx, &fleetrolloutv1.CreateDeploymentRequest{
		RevisionId:     grpcRev2ID,
		TargetAgentIds: []string{grpcAgentID},
		IdempotencyKey: "idem-canary-000002",
		CanaryPercent:  25,
		AutoRollback:   true,
	})
	if err != nil || canaryResp.GetDeployment().GetStrategy() != "canary" || canaryResp.GetDeployment().GetCanaryPercent() != 25 || !canaryResp.GetDeployment().GetAutoRollback() {
		t.Fatalf("unexpected canary CreateDeployment response: %+v err=%v", canaryResp, err)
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

func TestRolloutPolicyCRUDConflictAndBranchesGRPC(t *testing.T) {
	client, _ := dialRolloutBufConn(t, port.CompatibilityCheck{
		EnrollmentID: "enroll-1",
		Live:         true,
		OS:           "linux",
		Compatible:   true,
	})
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(metadataActorIDKey, "policy-admin"))

	if _, err := client.CreatePolicy(ctx, &fleetrolloutv1.CreatePolicyRequest{
		Name:              "remediation-bad",
		Selector:          map[string]string{"os": "linux"},
		DesiredRevisionId: grpcRev1ID,
		Enabled:           true,
		RemediationScript: "rm -rf /",
	}); status.Code(err) != codes.Unimplemented || extractBranchTag(err) != "BRANCH[G07-P02-CustomRemediationScripts]" {
		t.Fatalf("expected CustomRemediationScripts Unimplemented, got %v", err)
	}

	celCreated, err := client.CreatePolicy(ctx, &fleetrolloutv1.CreatePolicyRequest{
		Name:              "cel-priority-policy",
		DesiredRevisionId: grpcRev1ID,
		Enabled:           true,
		SelectorCel:       "os == 'linux' && tags['tier'] == 'prod'",
		Priority:          100,
	})
	if err != nil {
		t.Fatalf("CreatePolicy CEL+Priority: %v", err)
	}
	if celCreated.GetPolicy().GetSelectorCel() != "os == 'linux' && tags['tier'] == 'prod'" || celCreated.GetPolicy().GetPriority() != 100 {
		t.Fatalf("expected SelectorCel and Priority=100, got %+v", celCreated.GetPolicy())
	}
	if _, err := client.DeletePolicy(ctx, &fleetrolloutv1.DeletePolicyRequest{PolicyId: celCreated.GetPolicy().GetPolicyId()}); err != nil {
		t.Fatalf("DeletePolicy CEL+Priority: %v", err)
	}

	p1, err := client.CreatePolicy(ctx, &fleetrolloutv1.CreatePolicyRequest{
		Name:              "prod-policy-1",
		Selector:          map[string]string{"os": "linux", "env": "prod"},
		DesiredRevisionId: grpcRev1ID,
		Enabled:           true,
	})
	if err != nil || len(p1.GetMatchedAgents()) != 1 || p1.GetMatchedAgents()[0] != grpcAgentID {
		t.Fatalf("CreatePolicy p1 failed: %+v err=%v", p1, err)
	}

	// Overlapping less-specific policy targeting rev2 -> more-specific Policy 1 keeps ownership and OverriddenWarnings names Policy 1.
	p2, err := client.CreatePolicy(ctx, &fleetrolloutv1.CreatePolicyRequest{
		Name:              "prod-policy-2",
		Selector:          map[string]string{"env": "prod"},
		DesiredRevisionId: grpcRev2ID,
		Enabled:           true,
	})
	if err != nil || len(p2.GetMatchedAgents()) != 0 || len(p2.GetOverriddenWarnings()) != 1 || p2.GetOverriddenWarnings()[0].GetWinningPolicyId() != p1.GetPolicy().GetPolicyId() {
		t.Fatalf("CreatePolicy p2 override unexpected: %+v err=%v", p2, err)
	}

	listResp, err := client.ListPolicies(ctx, &fleetrolloutv1.ListPoliciesRequest{Limit: 10})
	if err != nil || len(listResp.GetItems()) != 2 {
		t.Fatalf("ListPolicies failed: %+v err=%v", listResp, err)
	}

	gotP1, err := client.GetPolicy(ctx, &fleetrolloutv1.GetPolicyRequest{PolicyId: p1.GetPolicy().GetPolicyId()})
	if err != nil || len(gotP1.GetMatchedAgents()) != 1 || gotP1.GetMatchedAgents()[0] != grpcAgentID || len(gotP1.GetOverriddenWarnings()) != 0 {
		t.Fatalf("GetPolicy failed: %+v err=%v", gotP1, err)
	}

	disabled := false
	updP2, err := client.UpdatePolicy(ctx, &fleetrolloutv1.UpdatePolicyRequest{
		PolicyId: p2.GetPolicy().GetPolicyId(),
		Enabled:  &disabled,
	})
	if err != nil || updP2.GetPolicy().GetEnabled() {
		t.Fatalf("UpdatePolicy disable failed: %+v err=%v", updP2, err)
	}

	if _, err := client.DeletePolicy(ctx, &fleetrolloutv1.DeletePolicyRequest{PolicyId: p2.GetPolicy().GetPolicyId()}); err != nil {
		t.Fatalf("DeletePolicy failed: %v", err)
	}
}

func extractBranchTag(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			return ei.GetMetadata()["branchTag"]
		}
	}
	return ""
}

func TestRolloutServiceDeploymentTargetsResumeAndCancel(t *testing.T) {
	client, _ := dialRolloutBufConn(t, port.CompatibilityCheck{
		EnrollmentID: "enroll-1",
		Live:         true,
		OS:           "linux",
		Compatible:   true,
	})

	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"x-arimms-actor-id", "operator-1",
		"x-idempotency-key", "grpc-dep-layer2a-1",
	))
	created, err := client.CreateDeployment(ctx, &fleetrolloutv1.CreateDeploymentRequest{
		RevisionId:     grpcRev1ID,
		TargetAgentIds: []string{grpcAgentID},
		IdempotencyKey: "grpc-dep-layer2a-1",
	})
	if err != nil {
		t.Fatalf("CreateDeployment: %v", err)
	}
	if len(created.GetDeployment().GetTargets()) != 0 {
		t.Fatalf("expected CreateDeployment not to embed targets, got %d", len(created.GetDeployment().GetTargets()))
	}
	depID := created.GetDeployment().GetDeploymentId()

	got, err := client.GetDeployment(ctx, &fleetrolloutv1.GetDeploymentRequest{DeploymentId: depID})
	if err != nil {
		t.Fatalf("GetDeployment: %v", err)
	}
	if len(got.GetDeployment().GetTargets()) != 0 {
		t.Fatalf("expected GetDeployment not to embed targets, got %d", len(got.GetDeployment().GetTargets()))
	}

	targetsResp, err := client.ListDeploymentTargets(ctx, &fleetrolloutv1.ListDeploymentTargetsRequest{
		DeploymentId: depID,
		Limit:        50,
	})
	if err != nil || len(targetsResp.GetItems()) != 1 || targetsResp.GetItems()[0].GetAgentId() != grpcAgentID {
		t.Fatalf("ListDeploymentTargets unexpected: %+v err=%v", targetsResp, err)
	}

	// Resume on non-PAUSED returns FailedPrecondition with DEPLOYMENT_NOT_PAUSED reason.
	resCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"x-arimms-actor-id", "operator-1",
		"x-idempotency-key", "grpc-res-bad-00001",
	))
	_, err = client.ResumeDeployment(resCtx, &fleetrolloutv1.ResumeDeploymentRequest{
		DeploymentId:   depID,
		IdempotencyKey: "grpc-res-bad-00001",
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition for ResumeDeployment, got %v", err)
	}
	if gotReason := extractErrorReason(err); gotReason != "DEPLOYMENT_NOT_PAUSED" {
		t.Fatalf("expected reason DEPLOYMENT_NOT_PAUSED, got %q", gotReason)
	}

	// Cancel succeeds and transitions to DEPLOYMENT_STATUS_CANCELLED.
	// Use a scheduled deployment so it is guaranteed non-terminal even if DirectDeploymentDispatcher finishes quickly.
	schedCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"x-arimms-actor-id", "operator-1",
		"x-idempotency-key", "grpc-dep-layer2a-sched",
	))
	schedAt := time.Now().UTC().Add(time.Hour)
	sched, err := client.CreateDeployment(schedCtx, &fleetrolloutv1.CreateDeploymentRequest{
		RevisionId:     grpcRev1ID,
		TargetAgentIds: []string{grpcAgentID},
		IdempotencyKey: "grpc-dep-layer2a-sched",
		ScheduledAt:    timestamppb.New(schedAt),
	})
	if err != nil {
		t.Fatalf("CreateDeployment(scheduled): %v", err)
	}
	schedID := sched.GetDeployment().GetDeploymentId()
	cancelCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"x-arimms-actor-id", "operator-1",
		"x-idempotency-key", "grpc-cancel-ok-001",
	))
	cancelled, err := client.CancelDeployment(cancelCtx, &fleetrolloutv1.CancelDeploymentRequest{
		DeploymentId:   schedID,
		IdempotencyKey: "grpc-cancel-ok-001",
	})
	if err != nil || cancelled.GetDeployment().GetStatus() != fleetrolloutv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELLED {
		t.Fatalf("CancelDeployment unexpected: %+v err=%v", cancelled, err)
	}

	// Cancel again returns FailedPrecondition with DEPLOYMENT_ALREADY_TERMINAL reason.
	cancelAgainCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"x-arimms-actor-id", "operator-1",
		"x-idempotency-key", "grpc-cancel-again-1",
	))
	_, err = client.CancelDeployment(cancelAgainCtx, &fleetrolloutv1.CancelDeploymentRequest{
		DeploymentId:   schedID,
		IdempotencyKey: "grpc-cancel-again-1",
	})
	if status.Code(err) != codes.FailedPrecondition || extractErrorReason(err) != "DEPLOYMENT_ALREADY_TERMINAL" {
		t.Fatalf("expected DEPLOYMENT_ALREADY_TERMINAL, got code=%v reason=%q", status.Code(err), extractErrorReason(err))
	}
}

func extractErrorReason(err error) string {
	for _, detail := range status.Convert(err).Details() {
		if ei, ok := detail.(*errdetails.ErrorInfo); ok {
			return ei.GetReason()
		}
	}
	return ""
}
