package grpcapi

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	metadataActorIDKey   = "x-arimms-actor-id"
	metadataActorRoleKey = "x-arimms-actor-role"
	metadataRequestIDKey = "x-arimms-request-id"
	maxActorMetadataLen  = 128
)

// ActorContext holds authenticated Core actor metadata propagated over mTLS gRPC.
type ActorContext struct {
	ActorID   string
	ActorRole string
	RequestID string
}

type actorContextKey struct{}

// ActorContextFromContext extracts ActorContext attached by actorMetadataUnaryInterceptor.
func ActorContextFromContext(ctx context.Context) (ActorContext, bool) {
	if ctx == nil {
		return ActorContext{}, false
	}
	v, ok := ctx.Value(actorContextKey{}).(ActorContext)
	return v, ok && v.ActorID != ""
}

// DefaultMutatingMethods returns the full gRPC method names that fail closed without x-arimms-actor-id.
func DefaultMutatingMethods() map[string]struct{} {
	return map[string]struct{}{
		"/arimms.fleet.config.v1.ConfigurationService/CreateRevision":      {},
		"/arimms.fleet.config.v1.ConfigurationService/ValidateConfig":      {},
		"/arimms.fleet.config.v1.ConfigurationService/InstantiateTemplate": {},
		"/arimms.fleet.config.v1.ConfigurationService/ComposeRevision":     {},
		"/arimms.fleet.rollout.v1.RolloutService/AssignAgent":              {},
		"/arimms.fleet.rollout.v1.RolloutService/RollbackAgent":            {},
		"/arimms.fleet.rollout.v1.RolloutService/ReleaseManualOwnership":   {},
		"/arimms.fleet.rollout.v1.RolloutService/CreateDeployment":         {},
		"/arimms.fleet.rollout.v1.RolloutService/RollbackDeploymentTarget": {},
		"/arimms.fleet.rollout.v1.RolloutService/CreatePolicy":             {},
		"/arimms.fleet.rollout.v1.RolloutService/UpdatePolicy":             {},
		"/arimms.fleet.rollout.v1.RolloutService/DeletePolicy":             {},
		"/arimms.fleet.operations.v1.OperationsService/CaptureSnapshot":    {},
		"/arimms.fleet.operations.v1.OperationsService/PreviewProcessor":   {},
		"/arimms.fleet.operations.v1.OperationsService/RestartCollector":   {},
	}
}

func actorMetadataUnaryInterceptor(mutating map[string]struct{}) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		actors := md.Get(metadataActorIDKey)
		var actorID string
		valid := len(actors) == 1 && isValidActorMetadataValue(actors[0])
		if valid {
			actorID = actors[0]
		}
		if _, isMutating := mutating[info.FullMethod]; isMutating && !valid {
			return nil, status.Error(codes.PermissionDenied, "valid x-arimms-actor-id metadata is required")
		}
		var role string
		if roles := md.Get(metadataActorRoleKey); len(roles) > 0 && isValidActorMetadataValue(roles[0]) {
			role = roles[0]
		}
		var reqID string
		if reqIDs := md.Get(metadataRequestIDKey); len(reqIDs) > 0 && isValidActorMetadataValue(reqIDs[0]) {
			reqID = reqIDs[0]
		}
		if actorID != "" {
			ctx = context.WithValue(ctx, actorContextKey{}, ActorContext{
				ActorID:   actorID,
				ActorRole: role,
				RequestID: reqID,
			})
		}
		return next(ctx, req)
	}
}

func isValidActorMetadataValue(v string) bool {
	if v == "" || strings.TrimSpace(v) != v || len(v) > maxActorMetadataLen {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}
