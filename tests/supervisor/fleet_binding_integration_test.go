//go:build supervisor && integration

package supervisor_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	identityusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	identitymongo "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/infrastructure/mongodb"
	"github.com/google/uuid"
	driver "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestSupervisorFleetUIDBindingAndFreshStateConflict(t *testing.T) {
	uri := os.Getenv("FLEET_MONGODB_URI")
	if uri == "" {
		requireIntegrationDependency(t, "FLEET_MONGODB_URI is required for live Fleet/Mongo Supervisor acceptance")
	}
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	client, err := driver.Connect(options.Client().ApplyURI(uri).SetTimeout(5 * time.Second))
	if err != nil {
		t.Fatal("connect MongoDB", err)
	}
	databaseName := "fleet_supervisor_test_" + uuid.NewString()
	database := client.Database(databaseName)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if err := database.Drop(cleanupCtx); err != nil {
			t.Errorf("drop dedicated Fleet integration database: %v", err)
		}
		if err := client.Disconnect(cleanupCtx); err != nil {
			t.Errorf("disconnect MongoDB test client: %v", err)
		}
	})
	if err := identitymongo.InitializeSchema(ctx, database); err != nil {
		t.Fatal("initialize test identity database", err)
	}
	store, err := identitymongo.NewMongoEnrollmentStore(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal("create enrollment store", err)
	}
	if err := store.VerifyTransactionSupport(ctx); err != nil {
		t.Fatal("verify enrollment transaction support", err)
	}
	lifetimes := identityusecase.EnrollmentLifetimes{
		DefaultInviteTTL: 10 * time.Minute, MaximumInviteTTL: time.Hour, RecoveryTTL: 24 * time.Hour,
	}
	invitation, err := (identityusecase.CreateInvitationUseCase{Store: store, Lifetimes: lifetimes}).Execute(ctx, identityusecase.CreateInvitationCommand{
		OperationID:     "supervisor-binding-op-" + uuid.NewString(),
		CorePrincipalID: "fleet-binding-integration",
		IdempotencyKey:  "supervisor-binding-key-" + uuid.NewString(),
		ActorID:         "core-service",
		NodeID:          "supervisor-binding-node-" + uuid.NewString(),
	})
	if err != nil {
		t.Fatal("create test enrollment invitation", err)
	}
	issued, err := (identityusecase.ExchangeInvitationUseCase{
		Store: store, Lifetimes: lifetimes, OpAMPEndpoint: "wss://fleet.example.test/v1/opamp",
	}).Execute(ctx, identityusecase.ExchangeInvitationCommand{
		AttemptID:       "supervisor-binding-attempt-" + uuid.NewString(),
		AgentID:         testAgentID,
		InvitationToken: invitation.Secret,
		RecoveryProof:   "supervisor-binding-recovery-proof-01234567890123456789",
	})
	if err != nil {
		t.Fatal("exchange test enrollment invitation", err)
	}
	verifier, err := identitymongo.NewMongoCredentialStore(database)
	if err != nil {
		t.Fatal("create Mongo identity verifier", err)
	}
	principal, err := verifier.Verify(ctx, issued.Credential)
	if err != nil {
		t.Fatal("verify enrolled Fleet credential", err)
	}
	server, events := h.serverWithVerifier(t, verifier, verifier)
	retainedDir := filepath.Join(h.root, "fleet-retained-state")
	firstProcess := h.startWithCredential(t, h.endpoint(server), retainedDir, issued.Credential)
	first := h.waitUID(events)
	if first.err != nil {
		t.Fatalf("Fleet rejected first authenticated UID: %v", first.err)
	}
	firstProcess.stop()
	drainUIDEvents(events)

	secondProcess := h.startWithCredential(t, h.endpoint(server), retainedDir, issued.Credential)
	second := h.waitUID(events)
	if second.err != nil || !bytes.Equal(first.uid, second.uid) {
		t.Fatalf("Fleet did not accept same-state reconnect (first=%x second=%x error=%v)", first.uid, second.uid, second.err)
	}
	secondProcess.stop()
	drainUIDEvents(events)

	thirdProcess := h.startWithCredential(t, h.endpoint(server), filepath.Join(h.root, "fleet-fresh-state"), issued.Credential)
	third := h.waitUID(events)
	if bytes.Equal(first.uid, third.uid) {
		t.Fatalf("fresh Supervisor state did not produce a new UID: %x", first.uid)
	}
	if !errors.Is(third.err, domain.ErrUIDConflict) {
		t.Fatalf("Fleet should reject a new UID without remapping; got %v", third.err)
	}
	thirdProcess.stop()
	if err := verifier.BindAndAuthorize(ctx, principal, first.uid); err != nil {
		t.Fatalf("original binding was overwritten after fresh-state reconnect: %v", err)
	}
	if err := verifier.BindAndAuthorize(ctx, principal, third.uid); !errors.Is(err, domain.ErrUIDConflict) {
		t.Fatalf("fresh-state UID should remain conflicting, got %v", err)
	}
	t.Logf("Fleet/Mongo binding accepted reconnect uid=%x and rejected fresh-state uid=%x", first.uid, third.uid)
}
