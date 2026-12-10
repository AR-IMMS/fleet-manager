package grpc

import (
	"fmt"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	fleetv1 "github.com/AR-IMMS/fleet-manager/internal/gen/fleet/v1"
	"google.golang.org/grpc"
)

// Dependencies holds the existing Identity application use cases wired to the gRPC adapter.
type Dependencies struct {
	Create  usecase.CreateInvitationUseCase
	Cancel  usecase.CancelInvitationUseCase
	Gate    usecase.ManageEnrollmentGateUseCase
	Queries usecase.QueryEnrollmentUseCase
	Summary usecase.GetInventorySummaryUseCase
}

// Handler implements the generated arimms.fleet.v1.FleetServiceServer contract.
type Handler struct {
	fleetv1.UnimplementedFleetServiceServer
	create  usecase.CreateInvitationUseCase
	cancel  usecase.CancelInvitationUseCase
	gate    usecase.ManageEnrollmentGateUseCase
	queries usecase.QueryEnrollmentUseCase
	summary usecase.GetInventorySummaryUseCase
}

// NewHandler validates required Identity use-case stores before registration.
func NewHandler(deps Dependencies) (*Handler, error) {
	if deps.Create.Store == nil || deps.Cancel.Store == nil || deps.Gate.Store == nil || deps.Queries.Reader == nil || deps.Summary.Reader == nil {
		return nil, fmt.Errorf("identity gRPC handler stores are required")
	}
	return &Handler{
		create:  deps.Create,
		cancel:  deps.Cancel,
		gate:    deps.Gate,
		queries: deps.Queries,
		summary: deps.Summary,
	}, nil
}

// Register binds FleetService onto registrar.
func (h *Handler) Register(registrar grpc.ServiceRegistrar) {
	fleetv1.RegisterFleetServiceServer(registrar, h)
}
