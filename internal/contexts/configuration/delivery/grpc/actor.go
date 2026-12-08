package grpc

import (
	"context"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	metadataActorIDKey   = "x-arimms-actor-id"
	metadataActorRoleKey = "x-arimms-actor-role"
	metadataRequestIDKey = "x-arimms-request-id"
)

type actorContext struct {
	ActorID   string
	ActorRole string
	RequestID string
}

func requireActorContext(ctx context.Context) (actorContext, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return actorContext{}, status.Error(codes.PermissionDenied, "x-arimms-actor-id metadata is required")
	}
	values := md.Get(metadataActorIDKey)
	if len(values) != 1 || domain.ValidateActorID(values[0]) != nil {
		return actorContext{}, status.Error(codes.PermissionDenied, "valid x-arimms-actor-id metadata is required")
	}
	var role string
	if roles := md.Get(metadataActorRoleKey); len(roles) > 0 {
		role = roles[0]
	}
	var reqID string
	if reqIDs := md.Get(metadataRequestIDKey); len(reqIDs) > 0 {
		reqID = reqIDs[0]
	}
	return actorContext{
		ActorID:   values[0],
		ActorRole: role,
		RequestID: reqID,
	}, nil
}
