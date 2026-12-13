package app

import (
	"context"
	"fmt"
	"log/slog"

	configport "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/port"
	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	identityopamp "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/opamp"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutgrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/delivery/grpc"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	rolloutadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/adapters"
	rolloutmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/mongodb"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
	"github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
)

type rolloutRuntimeDeps struct {
	grpcHandler  *rolloutgrpc.Handler
	reconcilerUC rolloutusecase.AgentReconcilerUseCase
	deploymentUC rolloutusecase.DeploymentUseCase
}

func wireRolloutRuntime(
	ctx context.Context,
	cfg Config,
	db *mongodb.Database,
	configStore configport.RevisionStore,
	registry *session.Registry,
	observationStore identityport.AgentRuntimeReader,
	callbacks *identityopamp.CallbackAdapter,
	enrolledBridge *enrolledPolicyBridge,
	logger *slog.Logger,
	resources *lifecycle,
) (rolloutRuntimeDeps, error) {
	rolloutStore, rolloutStoreErr := rolloutmongo.NewMongoAssignmentStore(db.Handle())
	if rolloutStoreErr != nil {
		return rolloutRuntimeDeps{}, fmt.Errorf("initialize rollout store: %w", rolloutStoreErr)
	}
	deploymentStore, depStoreErr := rolloutmongo.NewMongoDeploymentStore(db.Handle())
	if depStoreErr != nil {
		return rolloutRuntimeDeps{}, fmt.Errorf("initialize deployment store: %w", depStoreErr)
	}
	revisionReader := rolloutadapters.ConfigurationRevisionReader{Store: configStore}
	reconcilerUC := rolloutusecase.AgentReconcilerUseCase{
		Revisions: revisionReader,
		Delivery: rolloutadapters.IdentityAgentDelivery{
			Registry: registry,
			Router:   session.LocalCommandRouter{Hub: registry},
			Reader:   observationStore,
		},
		Store:       rolloutStore,
		Deployments: deploymentStore,
	}
	var rolloutDispatcher rolloutport.ReconcilerDispatcher
	var deploymentDispatcher rolloutport.DeploymentDispatcher
	var err error
	if cfg.Restate.Enabled && cfg.Restate.IngressURL != "" {
		rolloutDispatcher, err = restateclient.NewRestateDispatcher(cfg.Restate.IngressURL, cfg.Restate.IngressAuthKey, reconcilerUC)
		if err != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("initialize rollout Restate dispatcher: %w", err)
		}
		deploymentDispatcher, err = restateclient.NewRestateDeploymentDispatcher(cfg.Restate.IngressURL, cfg.Restate.IngressAuthKey)
		if err != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("initialize deployment Restate dispatcher: %w", err)
		}
	} else {
		rolloutDispatcher, err = restateclient.NewDirectDispatcher(reconcilerUC)
		if err != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("initialize rollout direct dispatcher: %w", err)
		}
		directDepDispatcher, depDispErr := restateclient.NewDirectDeploymentDispatcher(rolloutDispatcher, deploymentStore)
		if depDispErr != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("initialize deployment direct dispatcher: %w", depDispErr)
		}
		deploymentDispatcher = directDepDispatcher
		resources.add("deployment dispatcher", directDepDispatcher.Stop)
	}
	deploymentUC := rolloutusecase.DeploymentUseCase{
		Revisions:      revisionReader,
		Deployments:    deploymentStore,
		Reconciler:     rolloutDispatcher,
		Runner:         deploymentDispatcher,
		MaxConcurrency: rolloutdomain.DefaultBulkFanOutConcurrency,
	}
	policyStore, policyStoreErr := rolloutmongo.NewMongoPolicyStore(db.Handle())
	if policyStoreErr != nil {
		return rolloutRuntimeDeps{}, fmt.Errorf("initialize policy store: %w", policyStoreErr)
	}
	agentDirectory := rolloutadapters.IdentityAgentDirectory{Registry: registry, Reader: observationStore}
	policyUC := rolloutusecase.PolicyUseCase{
		Policies:   policyStore,
		Revisions:  revisionReader,
		Agents:     agentDirectory,
		Store:      rolloutStore,
		Reconciler: rolloutDispatcher,
	}
	driftUC := rolloutusecase.DriftReconcilerUseCase{
		Store:      rolloutStore,
		Agents:     agentDirectory,
		Reconciler: rolloutDispatcher,
		Policies:   policyUC,
	}
	enrolledBridge.Bind(driftUC)
	if callbacks != nil {
		observer := newQueuedRemoteConfigObserver(rolloutDispatcher, driftUC, logger)
		registry.SetRemoteConfigObserver(observer)
		resources.add("remote config observer", observer.Stop)

		connObserver := newQueuedAgentConnectedObserver(rolloutDispatcher, driftUC, logger)
		registry.SetAgentConnectedObserver(connObserver)
		resources.add("agent connected observer", connObserver.Stop)

		sweeper := startPeriodicDriftSweeper(ctx, driftUC, rolloutdomain.DefaultDriftSweepInterval, logger)
		resources.add("policy drift sweeper", sweeper.Stop)
	}
	rolloutGRPCHandler, rolloutGRPCErr := rolloutgrpc.NewHandler(rolloutgrpc.Dependencies{
		Dispatcher:  rolloutDispatcher,
		Deployments: deploymentUC,
		Policies:    policyUC,
	})
	if rolloutGRPCErr != nil {
		return rolloutRuntimeDeps{}, fmt.Errorf("initialize rollout gRPC adapter: %w", rolloutGRPCErr)
	}
	return rolloutRuntimeDeps{
		grpcHandler:  rolloutGRPCHandler,
		reconcilerUC: reconcilerUC,
		deploymentUC: deploymentUC,
	}, nil
}
