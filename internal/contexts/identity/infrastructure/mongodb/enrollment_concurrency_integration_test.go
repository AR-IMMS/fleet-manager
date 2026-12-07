//go:build integration

package mongodb

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestConcurrentCreateInvitationReplaysCanonicalResult(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize identity schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	command := usecase.CreateInvitationCommand{
		OperationID: "operation-concurrent-invitation", CorePrincipalID: "core-service-concurrent",
		IdempotencyKey: "idempotency-concurrent-invitation", ActorID: "human-concurrent",
		NodeID: "node-concurrent-invitation",
	}
	const callers = 12
	var results [callers]usecase.InvitationResult
	var errorsByCaller [callers]error
	start := make(chan struct{})
	var wait sync.WaitGroup
	for index := range results {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			results[index], errorsByCaller[index] = useCases.Create.Execute(ctx, command)
		}(index)
	}
	close(start)
	wait.Wait()

	canonicalID, canonicalSecret := results[0].InvitationID, results[0].Secret
	if canonicalID == "" || canonicalSecret == "" {
		t.Fatal("concurrent calls did not return a canonical invitation")
	}
	createdCount := 0
	for index, result := range results {
		if errorsByCaller[index] != nil {
			t.Fatalf("concurrent identical invitation %d failed: %v", index, errorsByCaller[index])
		}
		if result.InvitationID != canonicalID || result.Secret != canonicalSecret || result.OperationID != command.OperationID {
			t.Fatalf("concurrent invitation %d did not replay canonical result: got=%+v", index, result)
		}
		if !result.Replayed {
			createdCount++
		}
	}
	if createdCount != 1 {
		t.Fatalf("non-replayed create count=%d, want exactly one", createdCount)
	}

	changedFingerprint := command
	changedFingerprint.NodeID = "different-node-concurrent"
	if _, err := useCases.Create.Execute(ctx, changedFingerprint); !errors.Is(err, domain.ErrEnrollmentConflict) {
		t.Fatalf("changed fingerprint should conflict after concurrent create, got %v", err)
	}
}

func TestInvitationExpiringBeforeConditionalConsumeDoesNotEnroll(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	invitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-expiry-race", CorePrincipalID: "core-service",
		IdempotencyKey: "idempotency-expiry-race", ActorID: "core-service", NodeID: "node-expiry-race",
	})
	if err != nil {
		t.Fatal("create invitation", err)
	}
	clockCalls := 0
	store.clock = func() time.Time {
		clockCalls++
		if clockCalls >= 3 {
			return invitation.ExpiresAt.Add(time.Second)
		}
		return invitation.ExpiresAt.Add(-time.Second)
	}
	agentID := uuid.NewString()
	_, err = useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-expiry-race", AgentID: agentID,
		InvitationToken: invitation.Secret,
		RecoveryProof:   "recovery-proof-expiry-race-012345678901234567890123",
	})
	if !errors.Is(err, domain.ErrInvitationExpired) {
		t.Fatalf("invitation expiring before conditional consume should be rejected as expired, got %v", err)
	}
	if clockCalls < 3 {
		t.Fatalf("test did not advance the clock before conditional consume: calls=%d", clockCalls)
	}
	if count, err := database.Collection(credentialsCollectionName).CountDocuments(ctx, bson.M{"agent_id": agentID}); err != nil || count != 0 {
		t.Fatalf("expired invitation must not create an identity credential: count=%d err=%v", count, err)
	}
	if count, err := database.Collection(attemptsCollectionName).CountDocuments(ctx, bson.M{"attempt_id": "attempt-expiry-race"}); err != nil || count != 0 {
		t.Fatalf("expired invitation must not persist an exchange attempt: count=%d err=%v", count, err)
	}
	var persisted invitationRecord
	if err := database.Collection(invitationsCollectionName).FindOne(ctx, bson.M{"operation_id": invitation.OperationID}).Decode(&persisted); err != nil {
		t.Fatal("read invitation after rejected exchange", err)
	}
	if persisted.Status != string(domain.InvitationPending) {
		t.Fatalf("rejected exchange must leave invitation pending: status=%q", persisted.Status)
	}
	if count, err := database.Collection(invitationEscrowName).CountDocuments(ctx, bson.M{"_id": invitation.InvitationID}); err != nil || count != 1 {
		t.Fatalf("rejected exchange must retain invitation escrow: count=%d err=%v", count, err)
	}
}

func TestConcurrentExchangeReplaysOneCredential(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	command := usecase.CreateInvitationCommand{
		OperationID: "operation-concurrent", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-concurrent",
		ActorID: "core-service", NodeID: "node-concurrent",
	}
	var invitations [2]usecase.InvitationResult
	var inviteErrors [2]error
	start := make(chan struct{})
	var wait sync.WaitGroup
	for index := range invitations {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			invitations[index], inviteErrors[index] = useCases.Create.Execute(ctx, command)
		}(index)
	}
	close(start)
	wait.Wait()
	for _, err := range inviteErrors {
		if err != nil {
			t.Fatalf("concurrent idempotent invitation failed: %v", err)
		}
	}
	if invitations[0].InvitationID != invitations[1].InvitationID || invitations[0].Secret != invitations[1].Secret {
		t.Fatal("concurrent idempotent invitation requests must return one canonical result")
	}
	exchange := usecase.ExchangeInvitationCommand{
		AttemptID: "attempt-concurrent", AgentID: uuid.NewString(), InvitationToken: invitations[0].Secret,
		RecoveryProof: "recovery-proof-concurrent-012345678901234567890123456789",
	}
	var results [2]domain.EnrollmentResult
	var exchangeErrors [2]error
	start = make(chan struct{})
	for index := range results {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			results[index], exchangeErrors[index] = useCases.Exchange.Execute(ctx, exchange)
		}(index)
	}
	close(start)
	wait.Wait()
	for _, err := range exchangeErrors {
		if err != nil {
			t.Fatalf("concurrent same-attempt exchange failed: %v", err)
		}
	}
	if results[0].CredentialID != results[1].CredentialID || results[0].Credential != results[1].Credential {
		t.Fatal("concurrent same-attempt exchanges must return one canonical credential")
	}
}

// TestFencedGateCloseRacingExchangeReportsWinningBinding exercises the actual
// ownership-acquiring transition against an invitation exchange.
func TestFencedGateCloseRacingExchangeReportsWinningBinding(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	invitation, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-race", CorePrincipalID: "core-service", IdempotencyKey: "idempotency-race", ActorID: "core-service", NodeID: "node-race",
	})
	if err != nil {
		t.Fatal("create invitation before race", err)
	}
	start := make(chan struct{})
	var wait sync.WaitGroup
	var exchangeResult domain.EnrollmentResult
	var exchangeErr error
	var gate port.EnrollmentGateTransition
	var gateErr error
	wait.Add(2)
	go func() {
		defer wait.Done()
		<-start
		exchangeResult, exchangeErr = useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
			AttemptID: "attempt-race", AgentID: uuid.NewString(), InvitationToken: invitation.Secret,
			RecoveryProof: "recovery-proof-race-012345678901234567890123456789",
		})
	}()
	go func() {
		defer wait.Done()
		<-start
		gate, gateErr = useCases.Gate.Close(ctx, "node-race", "gate-close-race")
	}()
	close(start)
	wait.Wait()
	if gateErr != nil {
		t.Fatal("close racing gate", gateErr)
	}
	if exchangeErr == nil {
		if gate.ActiveInstallationID == exchangeResult.AgentID && gate.ActiveBindingID == exchangeResult.CredentialID {
			return
		}
		t.Fatalf("gate close missed exchange that committed first: gate=%+v", gate)
	}
	if gate.ActiveInstallationID != "" || gate.ActiveBindingID != "" {
		t.Fatalf("rejected exchange produced a binding: %+v", gate)
	}
	if !errors.Is(exchangeErr, domain.ErrInvitationRejected) {
		t.Fatalf("exchange lost race with closed gate for unexpected reason: %v", exchangeErr)
	}
}

func TestConcurrentOrdinaryExchangesRejectDuplicateAgentID(t *testing.T) {
	ctx, database := newMigrationTestDatabase(t)
	if err := InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize enrollment schema", err)
	}
	store, err := NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	useCases := newTestEnrollmentUseCases(store, nil, usecase.EnrollmentLifetimes{DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour}, "wss://fleet.example.test/v1/opamp")
	firstInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-dup-1", CorePrincipalID: "core-service",
		IdempotencyKey: "idempotency-dup-1", ActorID: "core-service", NodeID: "node-dup-1",
	})
	if err != nil {
		t.Fatal("create first invitation", err)
	}
	secondInvite, err := useCases.Create.Execute(ctx, usecase.CreateInvitationCommand{
		OperationID: "operation-dup-2", CorePrincipalID: "core-service",
		IdempotencyKey: "idempotency-dup-2", ActorID: "core-service", NodeID: "node-dup-2",
	})
	if err != nil {
		t.Fatal("create second invitation", err)
	}
	sharedAgentID := uuid.NewString()
	start := make(chan struct{})
	var wait sync.WaitGroup
	var errs [2]error
	var results [2]domain.EnrollmentResult
	invites := [2]usecase.InvitationResult{firstInvite, secondInvite}
	for index := range invites {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			results[index], errs[index] = useCases.Exchange.Execute(ctx, usecase.ExchangeInvitationCommand{
				AttemptID:       uuid.NewString(),
				AgentID:         sharedAgentID,
				InvitationToken: invites[index].Secret,
				RecoveryProof:   "recovery-proof-dup-" + uuid.NewString(),
			})
		}(index)
	}
	close(start)
	wait.Wait()

	successCount := 0
	conflictCount := 0
	for index, err := range errs {
		if err == nil {
			successCount++
			if results[index].AgentID != sharedAgentID {
				t.Fatalf("winner agent_id mismatch: %+v", results[index])
			}
			continue
		}
		if errors.Is(err, domain.ErrEnrollmentConflict) {
			conflictCount++
			continue
		}
		t.Fatalf("unexpected error from duplicate agent_id race [%d]: %v", index, err)
	}
	if successCount != 1 || conflictCount != 1 {
		t.Fatalf("expected 1 winner and 1 conflict, got success=%d conflict=%d errs=%v", successCount, conflictCount, errs)
	}
	agentCount, err := database.Collection(agentsCollectionName).CountDocuments(ctx, bson.M{"_id": sharedAgentID})
	if err != nil || agentCount != 1 {
		t.Fatalf("expected exactly one agent document, got %d: %v", agentCount, err)
	}
	activeCount, err := database.Collection(enrollmentsCollectionName).CountDocuments(ctx, bson.M{"agent_id": sharedAgentID, "status": string(domain.EnrollmentActive)})
	if err != nil || activeCount != 1 {
		t.Fatalf("expected exactly one active enrollment, got %d: %v", activeCount, err)
	}
}
