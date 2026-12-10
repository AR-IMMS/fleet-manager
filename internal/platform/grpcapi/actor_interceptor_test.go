package grpcapi

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestActorMetadataUnaryInterceptor(t *testing.T) {
	t.Parallel()

	interceptor := actorMetadataUnaryInterceptor(DefaultMutatingMethods())

	mutatingInfo := &grpc.UnaryServerInfo{FullMethod: "/arimms.fleet.rollout.v1.RolloutService/CreateDeployment"}
	readOnlyInfo := &grpc.UnaryServerInfo{FullMethod: "/arimms.fleet.identity.v1.AgentRuntimeService/GetAgentRuntime"}

	// Mutating RPC without x-arimms-actor-id fails closed with PermissionDenied.
	_, err := interceptor(context.Background(), struct{}{}, mutatingInfo, func(context.Context, any) (any, error) {
		t.Fatal("handler must not run without x-arimms-actor-id")
		return nil, nil
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code=%v, want PermissionDenied (err=%v)", status.Code(err), err)
	}

	// Mutating RPC with invalid/non-ASCII actor ID fails closed with PermissionDenied.
	badCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-arimms-actor-id", "bad\nactor"))
	_, err = interceptor(badCtx, struct{}{}, mutatingInfo, func(context.Context, any) (any, error) {
		t.Fatal("handler must not run with invalid actor metadata")
		return nil, nil
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code=%v, want PermissionDenied for invalid actor metadata", status.Code(err))
	}

	// Mutating RPC with valid actor metadata succeeds and exposes ActorContext.
	goodCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"x-arimms-actor-id", "user-42",
		"x-arimms-actor-role", "IT_ADMIN",
		"x-arimms-request-id", "req-99",
	))
	var captured ActorContext
	var ok bool
	_, err = interceptor(goodCtx, struct{}{}, mutatingInfo, func(ctx context.Context, _ any) (any, error) {
		captured, ok = ActorContextFromContext(ctx)
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok || captured.ActorID != "user-42" || captured.ActorRole != "IT_ADMIN" || captured.RequestID != "req-99" {
		t.Fatalf("unexpected ActorContext: %+v ok=%v", captured, ok)
	}

	// Read-only RPC succeeds without actor metadata.
	_, err = interceptor(context.Background(), struct{}{}, readOnlyInfo, func(context.Context, any) (any, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("read-only RPC failed without actor metadata: %v", err)
	}
}
