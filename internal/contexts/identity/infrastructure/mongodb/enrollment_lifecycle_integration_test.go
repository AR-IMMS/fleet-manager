//go:build integration

package mongodb

import (
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestEnrollmentGateCompensationIsVersionFenced(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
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
	invite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "op-compensate", CorePrincipalID: "core", IdempotencyKey: "key-compensate",
		ActorID: "operator", NodeID: "node-compensate",
	})
	if err != nil {
		t.Fatal(err)
	}
	agentID := uuid.NewString()
	enrolled, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-compensate", AgentID: agentID, InvitationToken: invite.Secret,
		RecoveryProof: "recovery-compensate-012345678901234567890123456789",
	})
	if err != nil {
		t.Fatal(err)
	}
	closed, err := store.CloseGate(ctx, "node-compensate", "lifecycle-op")
	if err != nil {
		t.Fatal(err)
	}
	if closed.PreviousState != domain.EnrollmentGateOpen || closed.Version != 1 || closed.ActiveInstallationID != agentID || closed.ActiveBindingID != enrolled.EnrollmentID {
		t.Fatalf("close transition = %+v", closed)
	}
	replay, err := store.CloseGate(ctx, "node-compensate", "lifecycle-op")
	if err != nil || replay.Version != closed.Version {
		t.Fatalf("close replay=%+v err=%v", replay, err)
	}
	if err := store.CompleteGate(ctx, "node-compensate", "other-op", closed.Version, domain.EnrollmentGateOpen); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("missing operation completion error=%v", err)
	}
	if err := store.CompleteGate(ctx, "node-compensate", "lifecycle-op", closed.Version+1, domain.EnrollmentGateOpen); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("wrong version completion error=%v", err)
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
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize identity schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, store.credentials, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	invitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-installation-read", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-installation-read",
		ActorID: "core-service", NodeID: "node-installation-read",
	})
	if err != nil {
		t.Fatal("create invitation", err)
	}
	result, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-installation-read", AgentID: uuid.NewString(),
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
	if byID.InstallationID != result.AgentID || byID.NodeID != result.NodeID || byID.Status != "ACTIVE" || byID.EnrollmentID != result.EnrollmentID || byNode != byID {
		t.Fatalf("installation lookup returned inconsistent binding: byID=%+v byNode=%+v", byID, byNode)
	}
	encoded, err := bson.Marshal(byID)
	if err != nil {
		t.Fatal("marshal secret-free installation", err)
	}
	if strings.Contains(string(encoded), result.Credential) || strings.Contains(string(encoded), invitation.Secret) {
		t.Fatal("installation lookup value contains a credential or invitation secret")
	}
	if err := store.credentials.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
		NodeID: result.NodeID, AgentID: result.AgentID, ExpectedBindingID: result.EnrollmentID,
	}); err != nil {
		t.Fatal("revoke credential", err)
	}
	revoked, err := useCases.Queries.GetInstallationByAgentID(ctx, result.AgentID)
	if err != nil || revoked.Status != "REVOKED" || revoked.EnrollmentID != result.EnrollmentID {
		t.Fatalf("installation lookup should reflect revocation: installation=%+v err=%v", revoked, err)
	}
	if _, err := useCases.Queries.GetActiveInstallationByNode(ctx, result.NodeID); !errors.Is(err, domain.ErrEnrollmentNotFound) {
		t.Fatalf("active Node lookup should exclude revoked installation, got %v", err)
	}
}

func TestRevokedAgentCanReEnrollWithoutLosingCredentialHistory(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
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
	firstEnrollmentID := lookupInvitationEnrollmentID(t, ctx, database, firstInvite.InvitationID)
	principal, err := domain.NewPrincipal(agentID, firstEnrollmentID, first.CredentialID)
	if err != nil {
		t.Fatal("create first principal", err)
	}
	uid := []byte("0123456789abcdef")
	if err := store.credentials.BindAndAuthorize(ctx, principal, uid); err != nil {
		t.Fatal("bind first Supervisor UID", err)
	}
	if err := useCases.Revoker.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
		NodeID: nodeID, AgentID: agentID, ExpectedBindingID: firstEnrollmentID,
	}); err != nil {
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
		ActorID: "operator", NodeID: nodeID, TargetAgentID: agentID,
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
	secondEnrollmentID := lookupInvitationEnrollmentID(t, ctx, database, secondInvite.InvitationID)
	secondPrincipal, err := domain.NewPrincipal(agentID, secondEnrollmentID, second.CredentialID)
	if err != nil {
		t.Fatal("create replacement principal", err)
	}
	if err := store.credentials.BindAndAuthorize(ctx, secondPrincipal, uid); err != nil {
		t.Fatalf("bind retained Supervisor UID: %v", err)
	}
	if count, err := database.Collection(attemptsCollectionName).CountDocuments(ctx, bson.M{"agent_id": agentID}); err != nil || count != 2 {
		t.Fatalf("retained attempts count=%d err=%v", count, err)
	}
	var credentials []credentialRecord
	cursor, err := database.Collection(credentialsCollectionName).Find(ctx, bson.M{"agent_id": agentID})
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
		case string(domain.CredentialActive):
			active++
		case string(domain.CredentialRevoked):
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
	if err := InitializeSchema(ctx, database); err != nil {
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
	if _, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "cancel-attempt", AgentID: uuid.NewString(), InvitationToken: invitation.Secret,
		RecoveryProof: "recovery-cancel-012345678901234567890123456789",
	}); !errors.Is(err, domain.ErrInvitationRejected) {
		t.Fatalf("cancelled exchange error=%v", err)
	}

	revokeInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "revoke-op", CorePrincipalID: "core", IdempotencyKey: "revoke-key", ActorID: "operator", NodeID: "node-revoke",
	})
	if err != nil {
		t.Fatal(err)
	}
	revokeAgentID := uuid.NewString()
	enrolled, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "revoke-attempt", AgentID: revokeAgentID, InvitationToken: revokeInvite.Secret,
		RecoveryProof: "recovery-revoke-012345678901234567890123456789",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, enrolled.OTLPCredential.Token); err != nil {
		t.Fatalf("OTLP token before revocation: %v", err)
	}
	revokeCmd := port.RevokeEnrollmentCommand{NodeID: "node-revoke", AgentID: revokeAgentID, ExpectedBindingID: enrolled.EnrollmentID}
	if err := useCases.Revoker.RevokeEnrollment(ctx, revokeCmd); err != nil {
		t.Fatal(err)
	}
	if err := useCases.Revoker.RevokeEnrollment(ctx, revokeCmd); err != nil {
		t.Fatalf("revoke replay: %v", err)
	}
	if _, err := store.credentials.Verify(ctx, enrolled.Credential); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked token verify error=%v", err)
	}
	if _, err := store.credentials.VerifyOTLP(ctx, enrolled.OTLPCredential.Token); !errors.Is(err, domain.ErrCredentialRejected) {
		t.Fatalf("revoked OTLP token verify error=%v", err)
	}
}

func TestRegistryReadsRepresentNodeLessAndRevokedOnlyAgents(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	agentRepo, err := NewMongoAgentRepository(database)
	if err != nil {
		t.Fatal("create agent repo", err)
	}
	useCases := newTestEnrollmentUseCases(store, store.credentials, usecase.EnrollmentLifetimes{
		DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour,
	}, "wss://fleet.example.test/v1/opamp")

	// Deterministic ascending UUIDs for cursor pagination verification.
	activeAgentID := "10000000-0000-4000-8000-000000000001"
	revokedAgentID := "20000000-0000-4000-8000-000000000002"
	nodeLessAgentID := "30000000-0000-4000-8000-000000000003"

	enrollAgent := func(suffix, nodeID, agentID string) domain.EnrollmentResult {
		t.Helper()
		inv, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
			OperationID: "op-reg-" + suffix, CorePrincipalID: "core", IdempotencyKey: "key-reg-" + suffix,
			ActorID: "operator", NodeID: nodeID,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
			AttemptID: "att-reg-" + suffix, AgentID: agentID, InvitationToken: inv.Secret,
			RecoveryProof: "recovery-reg-" + suffix + "-012345678901234567890123",
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	activeRes := enrollAgent("active", "node-reg-active", activeAgentID)
	revokedRes := enrollAgent("revoked", "node-reg-revoked", revokedAgentID)
	if err := useCases.Revoker.RevokeEnrollment(ctx, port.RevokeEnrollmentCommand{
		NodeID: "node-reg-revoked", AgentID: revokedAgentID, ExpectedBindingID: revokedRes.EnrollmentID,
	}); err != nil {
		t.Fatal(err)
	}

	// Create a valid Node-less active enrollment directly in the new collections.
	nodeLessRes := enrollAgent("nodeless", "node-reg-temp", nodeLessAgentID)
	if _, err := database.Collection(enrollmentsCollectionName).UpdateOne(ctx, bson.M{"agent_id": nodeLessAgentID}, bson.M{"$unset": bson.M{"node_id": ""}}); err != nil {
		t.Fatal("clear node_id for node-less registry fixture", err)
	}

	parsedRevoked, _ := domain.ParseAgentID(revokedAgentID)
	agentDoc, err := agentRepo.GetByID(ctx, parsedRevoked)
	if err != nil || agentDoc.ID != parsedRevoked || agentDoc.RegisteredAt.IsZero() {
		t.Fatalf("AgentRepository.GetByID failed for retained revoked agent: agent=%+v err=%v", agentDoc, err)
	}

	for _, tc := range []struct {
		agentID      string
		nodeID       string
		status       string
		enrollmentID string
	}{
		{activeAgentID, "node-reg-active", string(domain.EnrollmentActive), activeRes.EnrollmentID},
		{revokedAgentID, "node-reg-revoked", string(domain.EnrollmentRevoked), revokedRes.EnrollmentID},
		{nodeLessAgentID, "", string(domain.EnrollmentActive), nodeLessRes.EnrollmentID},
	} {
		got, lookupErr := store.GetInstallationByAgentID(ctx, tc.agentID)
		if lookupErr != nil {
			t.Fatalf("GetInstallationByAgentID(%s) err=%v", tc.agentID, lookupErr)
		}
		if got.InstallationID != tc.agentID || got.NodeID != tc.nodeID || got.Status != tc.status || got.EnrollmentID != tc.enrollmentID {
			t.Fatalf("GetInstallationByAgentID(%s) = %+v, want node=%q status=%q enrollment=%q", tc.agentID, got, tc.nodeID, tc.status, tc.enrollmentID)
		}
	}

	// Verify cursor pagination returns ascending canonical agent_id order.
	page1, err := store.ListInstallations(ctx, port.InstallationListQuery{Limit: 2})
	if err != nil || len(page1.Items) != 2 || page1.NextCursor != revokedAgentID {
		t.Fatalf("page1 = %+v, err=%v", page1, err)
	}
	page2, err := store.ListInstallations(ctx, port.InstallationListQuery{Limit: 2, After: page1.NextCursor})
	if err != nil || len(page2.Items) != 1 || page2.NextCursor != "" {
		t.Fatalf("page2 = %+v, err=%v", page2, err)
	}
	allIDs := []string{page1.Items[0].InstallationID, page1.Items[1].InstallationID, page2.Items[0].InstallationID}
	if !sort.StringsAreSorted(allIDs) {
		t.Fatalf("expected ascending agent_id cursor order, got %v", allIDs)
	}
	if page2.Items[0].NodeID != "" || page2.Items[0].Status != string(domain.EnrollmentActive) {
		t.Fatalf("expected Node-less active agent on page2, got %+v", page2.Items[0])
	}
}
