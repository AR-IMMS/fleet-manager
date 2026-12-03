//go:build integration

package mongodb

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestEnrollmentGateCompensationIsVersionFenced(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	if err := EnsureIndexes(ctx, database); err != nil {
		t.Fatal(err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyTransactionSupport(ctx); err != nil {
		t.Fatal(err)
	}

	if err := store.credentials.storeCredentialForNode(ctx, "agent-compensate", "node-compensate", "credential-compensate", "token-compensate-012345678901234567890123456789"); err != nil {
		t.Fatal(err)
	}
	closed, err := store.CloseGate(ctx, "node-compensate", "lifecycle-op")
	if err != nil {
		t.Fatal(err)
	}
	if closed.PreviousState != domain.EnrollmentGateOpen || closed.Version != 1 || closed.ActiveInstallationID != "agent-compensate" || closed.ActiveBindingID != "credential-compensate" {
		t.Fatalf("close transition = %+v", closed)
	}
	replay, err := store.CloseGate(ctx, "node-compensate", "lifecycle-op")
	if err != nil || replay.Version != closed.Version {
		t.Fatalf("close replay=%+v err=%v", replay, err)
	}
	if _, err := store.ChangeGate(ctx, port.ChangeEnrollmentGateCommand{OperationID: "legacy-op", NodeID: "node-compensate", Status: domain.EnrollmentGateOpen}); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("legacy gate mutation during pending transition error=%v", err)
	}
	if err := store.CompleteGate(ctx, "node-compensate", "other-op", closed.Version, domain.EnrollmentGateOpen); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("wrong operation completion error=%v", err)
	}
	if err := store.CompleteGate(ctx, "node-compensate", "lifecycle-op", closed.Version, domain.EnrollmentGateOpen); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteGate(ctx, "node-compensate", "lifecycle-op", closed.Version, domain.EnrollmentGateOpen); err != nil {
		t.Fatalf("completion replay: %v", err)
	}

	var gate gateRecord
	if err := database.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": "node-compensate"}).Decode(&gate); err != nil {
		t.Fatal(err)
	}
	if gate.Status != string(domain.EnrollmentGateOpen) || gate.PendingOperationID != "" {
		t.Fatalf("compensated gate=%+v", gate)
	}
}

func TestInstallationLookupsAreSecretFreeAndReflectRevocation(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal("apply identity schema migration", err)
	}
	if err := EnsureIndexes(ctx, database); err != nil {
		t.Fatal("reconcile identity indexes", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	invitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-installation-read", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-installation-read",
		ActorID: "core-service", NodeID: "node-installation-read",
	})
	if err != nil {
		t.Fatal("create invitation", err)
	}
	result, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-installation-read", AgentID: "agent-installation-read",
		InvitationToken: invitation.Secret, RecoveryProof: "recovery-proof-installation-read-012345678901234567890",
	})
	if err != nil {
		t.Fatal("exchange invitation", err)
	}
	byID, err := useCases.Queries.GetInstallationByAgentID(ctx, result.AgentID)
	if err != nil {
		t.Fatal("get installation by agent ID", err)
	}
	byNode, err := useCases.Queries.GetActiveInstallationByNode(ctx, result.NodeID)
	if err != nil {
		t.Fatal("get active installation by Node ID", err)
	}
	if byID.InstallationID != result.AgentID || byID.NodeID != result.NodeID || byID.Status != "ACTIVE" || byID.CredentialID != result.CredentialID || byNode != byID {
		t.Fatalf("installation lookup returned inconsistent binding: byID=%+v byNode=%+v", byID, byNode)
	}
	encoded, err := bson.Marshal(byID)
	if err != nil {
		t.Fatal("marshal secret-free installation", err)
	}
	if strings.Contains(string(encoded), result.Credential) || strings.Contains(string(encoded), invitation.Secret) {
		t.Fatal("installation lookup value contains a credential or invitation secret")
	}
	if err := store.credentials.Revoke(ctx, result.CredentialID); err != nil {
		t.Fatal("revoke credential", err)
	}
	revoked, err := useCases.Queries.GetInstallationByAgentID(ctx, result.AgentID)
	if err != nil || revoked.Status != "REVOKED" || revoked.CredentialID != result.CredentialID {
		t.Fatalf("installation lookup should reflect revocation: installation=%+v err=%v", revoked, err)
	}
	if _, err := useCases.Queries.GetActiveInstallationByNode(ctx, result.NodeID); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("active Node lookup should exclude revoked installation, got %v", err)
	}
}

func TestRevokedAgentCanReEnrollWithoutLosingCredentialHistory(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal("apply enrollment schema migration", err)
	}
	if err := EnsureIndexes(ctx, database); err != nil {
		t.Fatal("reconcile enrollment indexes", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	if err := store.VerifyTransactionSupport(ctx); err != nil {
		t.Fatal("verify transaction support", err)
	}
	useCases := newTestEnrollmentUseCases(store, store.credentials, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	const agentID = "550e8400-e29b-41d4-a716-446655440001"
	const nodeID = "node-reenroll"
	firstInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-reenroll-1", CorePrincipalID: "core", IdempotencyKey: "key-reenroll-1",
		ActorID: "operator", NodeID: nodeID,
	})
	if err != nil {
		t.Fatal("create first invitation", err)
	}
	first, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-reenroll-1", AgentID: agentID, InvitationToken: firstInvite.Secret,
		RecoveryProof: "recovery-proof-reenroll-1-012345678901234567890123",
	})
	if err != nil {
		t.Fatal("first enrollment", err)
	}
	principal, err := domain.NewPrincipal(agentID, first.CredentialID)
	if err != nil {
		t.Fatal("create first principal", err)
	}
	uid := []byte("0123456789abcdef")
	if err := store.credentials.BindAndAuthorize(ctx, principal, uid); err != nil {
		t.Fatal("bind first Supervisor UID", err)
	}
	if err := useCases.Revoke.Execute(ctx, agentID); err != nil {
		t.Fatal("revoke first credentials", err)
	}
	if _, err := store.credentials.Verify(ctx, first.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("old OpAMP credential after revoke = %v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, first.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("old OTLP credential after revoke = %v", err)
	}
	secondInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-reenroll-2", CorePrincipalID: "core", IdempotencyKey: "key-reenroll-2",
		ActorID: "operator", NodeID: nodeID,
	})
	if err != nil {
		t.Fatal("create replacement invitation", err)
	}
	second, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-reenroll-2", AgentID: agentID, InvitationToken: secondInvite.Secret,
		RecoveryProof: "recovery-proof-reenroll-2-012345678901234567890123",
	})
	if err != nil {
		t.Fatalf("same-Agent re-enrollment: %v", err)
	}
	if second.AgentID != first.AgentID || second.NodeID != first.NodeID || second.CredentialID == first.CredentialID {
		t.Fatalf("replacement enrollment identity/history = first:%+v second:%+v", first, second)
	}
	if _, err := store.credentials.Verify(ctx, first.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("old OpAMP credential after replacement = %v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, first.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("old OTLP credential after replacement = %v", err)
	}
	if _, err := store.credentials.Verify(ctx, second.Credential); err != nil {
		t.Fatalf("replacement OpAMP credential: %v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, second.OTLPCredential.Token); err != nil {
		t.Fatalf("replacement OTLP credential: %v", err)
	}
	secondPrincipal, err := domain.NewPrincipal(agentID, second.CredentialID)
	if err != nil {
		t.Fatal("create replacement principal", err)
	}
	if err := store.credentials.BindAndAuthorize(ctx, secondPrincipal, uid); err != nil {
		t.Fatalf("bind retained Supervisor UID: %v", err)
	}
	if count, err := database.Collection(attemptsCollectionName).CountDocuments(ctx, bson.M{"agent_id": agentID}); err != nil || count != 2 {
		t.Fatalf("retained attempts count=%d err=%v", count, err)
	}
	var credentials []record
	cursor, err := database.Collection(collectionName).Find(ctx, bson.M{"agent_id": agentID})
	if err != nil {
		t.Fatal("query credential history", err)
	}
	defer func() { _ = cursor.Close(ctx) }()
	if err := cursor.All(ctx, &credentials); err != nil {
		t.Fatal("read credential history", err)
	}
	if len(credentials) != 4 {
		t.Fatalf("credential history count=%d want 4", len(credentials))
	}
	active, revoked := 0, 0
	for _, credential := range credentials {
		switch credential.Status {
		case "ACTIVE":
			active++
		case "REVOKED":
			revoked++
		default:
			t.Fatalf("unexpected credential status %q", credential.Status)
		}
	}
	if active != 2 || revoked != 2 {
		t.Fatalf("active/revoked credential history=%d/%d want 2/2", active, revoked)
	}
}
func TestEnrollmentCancellationAndAgentCredentialRevocation(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	if err := EnsureIndexes(ctx, database); err != nil {
		t.Fatal(err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyTransactionSupport(ctx); err != nil {
		t.Fatal(err)
	}
	useCases := newTestEnrollmentUseCases(store, store.credentials, usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: time.Hour}, "wss://fleet.example.test/v1/opamp")

	invitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{OperationID: "cancel-op", CorePrincipalID: "core", IdempotencyKey: "cancel-key", ActorID: "operator", NodeID: "node-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	if err := useCases.Cancel.Execute(ctx, invitation.InvitationID, "cancel-op"); err != nil {
		t.Fatal(err)
	}
	if err := useCases.Cancel.Execute(ctx, invitation.InvitationID, "cancel-op"); err != nil {
		t.Fatalf("cancel replay: %v", err)
	}
	status, err := useCases.Queries.GetStatus(ctx, "cancel-op")
	if err != nil || status.Status != string(domain.InvitationCancelled) {
		t.Fatalf("cancelled status=%+v err=%v", status, err)
	}
	if _, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{AttemptID: "cancel-attempt", AgentID: "agent-cancel", InvitationToken: invitation.Secret, RecoveryProof: "recovery-cancel-012345678901234567890123456789"}); !errors.Is(err, domain.ErrInvitationRejected) {
		t.Fatalf("cancelled exchange error=%v", err)
	}

	if err := store.credentials.StoreActiveCredential(ctx, "agent-revoke", "credential-revoke", "token-revoke-012345678901234567890123456789"); err != nil {
		t.Fatal(err)
	}
	otlpToken := "otlp-revoke-012345678901234567890123456789" // gitleaks:allow - synthetic test fixture
	if err := store.credentials.storeScopedCredentialForNode(ctx, "agent-revoke", "", "otlp-credential-revoke", otlpToken, "otlp.write"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, otlpToken); err != nil {
		t.Fatalf("OTLP token before revocation: %v", err)
	}
	if err := useCases.Revoke.Execute(ctx, "agent-revoke"); err != nil {
		t.Fatal(err)
	}
	if err := useCases.Revoke.Execute(ctx, "agent-revoke"); err != nil {
		t.Fatalf("revoke replay: %v", err)
	}
	if _, err := store.credentials.Verify(ctx, "token-revoke-012345678901234567890123456789"); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked token verify error=%v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, otlpToken); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked OTLP token verify error=%v", err)
	}
}
