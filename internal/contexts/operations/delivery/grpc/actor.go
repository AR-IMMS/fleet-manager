package grpc

import (
	"context"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const metadataActorIDKey = "x-arimms-actor-id"

func requireActorID(ctx context.Context) (string, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", status.Error(codes.PermissionDenied, "actor metadata is required")
	}
	values := md.Get(metadataActorIDKey)
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" {
		return "", status.Error(codes.PermissionDenied, "single x-arimms-actor-id metadata value is required")
	}
	return values[0], nil
}
