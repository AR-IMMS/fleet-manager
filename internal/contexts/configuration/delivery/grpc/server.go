// Package grpc exposes ConfigurationService over the private mTLS gRPC server.
package grpc

import (
	"context"
	"errors"
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	fleetconfigv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/config/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Dependencies holds the Configuration application use cases required by gRPC.
type Dependencies struct {
	Create   usecase.CreateRevisionUseCase
	Validate usecase.ValidateConfigUseCase
	Queries  usecase.QueryRevisionUseCase
}

// Handler implements fleetconfigv1.ConfigurationServiceServer.
type Handler struct {
	fleetconfigv1.UnimplementedConfigurationServiceServer
	create   usecase.CreateRevisionUseCase
	validate usecase.ValidateConfigUseCase
	queries  usecase.QueryRevisionUseCase
}

// NewHandler verifies required use-case dependencies before registration.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Create.Store == nil || deps.Create.Guard == nil || deps.Create.Extractor == nil || deps.Create.Validator == nil {
		return nil, fmt.Errorf("configuration CreateRevision dependencies are required")
	}
	if deps.Validate.Guard == nil || deps.Validate.Extractor == nil || deps.Validate.Validator == nil {
		return nil, fmt.Errorf("configuration ValidateConfig dependencies are required")
	}
	if deps.Queries.Store == nil {
		return nil, fmt.Errorf("configuration QueryRevision store is required")
	}
	return &Handler{
		create:   deps.Create,
		validate: deps.Validate,
		queries:  deps.Queries,
	}, nil
}

// Register binds ConfigurationService onto registrar.
func (h *Handler) Register(registrar grpc.ServiceRegistrar) {
	fleetconfigv1.RegisterConfigurationServiceServer(registrar, h)
}

// CreateRevision enforces actor metadata and runs offline validation before persisting.
func (h *Handler) CreateRevision(ctx context.Context, req *fleetconfigv1.CreateRevisionRequest) (*fleetconfigv1.CreateRevisionResponse, error) {
	actor, err := requireActorContext(ctx)
	if err != nil {
		return nil, err
	}
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	res, err := h.create.Execute(ctx, usecase.CreateRevisionRequest{
		RawYAML:     req.GetRawYaml(),
		Description: req.GetDescription(),
		ActorID:     actor.ActorID,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.CreateRevisionResponse{
		Revision:     toProtoRevision(res.Revision),
		Deduplicated: res.Deduplicated,
	}, nil
}

// GetRevision returns a single immutable revision by ID.
func (h *Handler) GetRevision(ctx context.Context, req *fleetconfigv1.GetRevisionRequest) (*fleetconfigv1.GetRevisionResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	rev, err := h.queries.Get(ctx, req.GetRevisionId())
	if err != nil {
		return nil, mapError(err)
	}
	return &fleetconfigv1.GetRevisionResponse{
		Revision: toProtoRevision(rev),
	}, nil
}

// ListRevisions returns descending cursor-paginated revision summaries.
func (h *Handler) ListRevisions(ctx context.Context, req *fleetconfigv1.ListRevisionsRequest) (*fleetconfigv1.ListRevisionsResponse, error) {
	if req == nil {
		req = &fleetconfigv1.ListRevisionsRequest{}
	}
	source, err := fromProtoSource(req.GetSource())
	if err != nil {
		return nil, mapError(err)
	}
	page, err := h.queries.List(ctx, port.RevisionListQuery{
		Cursor: req.GetCursor(),
		Limit:  int(req.GetLimit()),
		Source: source,
	})
	if err != nil {
		return nil, mapError(err)
	}
	items := make([]*fleetconfigv1.RevisionSummary, 0, len(page.Items))
	for _, rev := range page.Items {
		items = append(items, toProtoRevisionSummary(rev))
	}
	return &fleetconfigv1.ListRevisionsResponse{
		Items:      items,
		NextCursor: page.NextCursor,
	}, nil
}

// ValidateConfig performs dry-run validation without persisting a revision.
func (h *Handler) ValidateConfig(ctx context.Context, req *fleetconfigv1.ValidateConfigRequest) (*fleetconfigv1.ValidateConfigResponse, error) {
	if req == nil {
		return nil, mapError(fmt.Errorf("%w: request is required", domain.ErrInvalidRequest))
	}
	report, err := h.validate.Execute(ctx, req.GetRawYaml())
	if err != nil {
		if errors.Is(err, domain.ErrInvalidConfig) && !errors.Is(err, domain.ErrUnsupportedConfmapScheme) {
			var asBranch error
			if !isSecretBranchError(err, &asBranch) {
				return &fleetconfigv1.ValidateConfigResponse{
					Valid:       false,
					Diagnostics: []string{err.Error()},
				}, nil
			}
		}
		return nil, mapError(err)
	}
	return &fleetconfigv1.ValidateConfigResponse{
		Valid:              report.Valid,
		RequiredComponents: toProtoComponents(report.RequiredComponents),
		Diagnostics:        report.Diagnostics,
	}, nil
}

func isSecretBranchError(err error, _ *error) bool {
	return err != nil && errors.Is(err, domain.ErrSecretLiteralDetected(""))
}

func toProtoRevision(rev domain.Revision) *fleetconfigv1.Revision {
	return &fleetconfigv1.Revision{
		RevisionId:         rev.RevisionID,
		Sha256:             rev.SHA256,
		RawYaml:            rev.RawYAML,
		RequiredComponents: toProtoComponents(rev.RequiredComponents),
		Source:             toProtoSource(rev.Source),
		Status:             toProtoStatus(rev.Status),
		Description:        rev.Description,
		CreatedBy:          rev.CreatedBy,
		CreatedAt:          timestamppb.New(rev.CreatedAt),
	}
}

func toProtoRevisionSummary(rev domain.Revision) *fleetconfigv1.RevisionSummary {
	return &fleetconfigv1.RevisionSummary{
		RevisionId:         rev.RevisionID,
		Sha256:             rev.SHA256,
		RequiredComponents: toProtoComponents(rev.RequiredComponents),
		Source:             toProtoSource(rev.Source),
		Status:             toProtoStatus(rev.Status),
		Description:        rev.Description,
		CreatedBy:          rev.CreatedBy,
		CreatedAt:          timestamppb.New(rev.CreatedAt),
	}
}

func toProtoComponents(items []domain.ComponentRef) []*fleetconfigv1.ComponentRef {
	out := make([]*fleetconfigv1.ComponentRef, 0, len(items))
	for _, c := range items {
		out = append(out, &fleetconfigv1.ComponentRef{
			Kind: c.Kind,
			Type: c.Type,
		})
	}
	return out
}

func toProtoSource(src domain.RevisionSource) fleetconfigv1.RevisionSource {
	switch src {
	case domain.RevisionSourceRawYAML:
		return fleetconfigv1.RevisionSource_REVISION_SOURCE_RAW_YAML
	case domain.RevisionSourceComposer:
		return fleetconfigv1.RevisionSource_REVISION_SOURCE_COMPOSER
	default:
		return fleetconfigv1.RevisionSource_REVISION_SOURCE_UNSPECIFIED
	}
}

func fromProtoSource(src fleetconfigv1.RevisionSource) (domain.RevisionSource, error) {
	switch src {
	case fleetconfigv1.RevisionSource_REVISION_SOURCE_UNSPECIFIED:
		return "", nil
	case fleetconfigv1.RevisionSource_REVISION_SOURCE_RAW_YAML:
		return domain.RevisionSourceRawYAML, nil
	case fleetconfigv1.RevisionSource_REVISION_SOURCE_COMPOSER:
		return domain.RevisionSourceComposer, nil
	default:
		return "", fmt.Errorf("%w: unsupported revision source", domain.ErrInvalidRequest)
	}
}

func toProtoStatus(st domain.RevisionStatus) fleetconfigv1.RevisionStatus {
	if st == domain.RevisionStatusValidated {
		return fleetconfigv1.RevisionStatus_REVISION_STATUS_VALIDATED
	}
	return fleetconfigv1.RevisionStatus_REVISION_STATUS_UNSPECIFIED
}
