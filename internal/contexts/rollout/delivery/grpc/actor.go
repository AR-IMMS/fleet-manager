package grpc

import (
	"context"
	"strings"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	metadataActorIDKey        = "x-arimms-actor-id"
	metadataActorRoleKey      = "x-arimms-actor-role"
	metadataRequestIDKey      = "x-arimms-request-id"
	metadataIdempotencyKeyKey = "x-idempotency-key"
)

type callerContext struct {
	ActorID        string
	ActorRole      string
	RequestID      string
	IdempotencyKey string
}

func requireCallerContext(ctx context.Context, bodyIdempotencyKey string) (callerContext, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return callerContext{}, status.Error(codes.PermissionDenied, "x-arimms-actor-id metadata is required")
	}
	actors := md.Get(metadataActorIDKey)
	if len(actors) != 1 || domain.ValidateActorID(actors[0]) != nil {
		return callerContext{}, status.Error(codes.PermissionDenied, "valid x-arimms-actor-id metadata is required")
	}

	idem := strings.TrimSpace(bodyIdempotencyKey)
	if headerKeys := md.Get(metadataIdempotencyKeyKey); len(headerKeys) == 1 && strings.TrimSpace(headerKeys[0]) != "" {
		headerVal := strings.TrimSpace(headerKeys[0])
		if idem != "" && idem != headerVal {
			return callerContext{}, status.Error(codes.InvalidArgument, "conflicting x-idempotency-key metadata and request idempotency_key")
		}
		idem = headerVal
	}
	if idem != "" && (len(idem) < 16 || len(idem) > 128) {
		return callerContext{}, status.Error(codes.InvalidArgument, "idempotency_key must be between 16 and 128 characters")
	}

	var role string
	if roles := md.Get(metadataActorRoleKey); len(roles) > 0 {
		role = roles[0]
	}
	var reqID string
	if reqIDs := md.Get(metadataRequestIDKey); len(reqIDs) > 0 {
		reqID = reqIDs[0]
	}
	return callerContext{
		ActorID:        actors[0],
		ActorRole:      role,
		RequestID:      reqID,
		IdempotencyKey: idem,
	}, nil
}
