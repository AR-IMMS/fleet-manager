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
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/dispatcher"
	rolloutmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/mongodb"
	rolloutnats "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/nats"
	"github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
)

type rolloutRuntimeDeps struct {
	grpcHandler  *rolloutgrpc.Handler
	reconcilerUC rolloutusecase.AgentReconcilerUseCase
	deploymentUC rolloutusecase.DeploymentUseCase
}

func wireRolloutRuntime(
	ctx context.Context,
	_ Config,
	db *mongodb.Database,
	configStore configport.RevisionStore,
	registry *session.Registry,
	observationStore identityport.AgentRuntimeReader,
	callbacks *identityopamp.CallbackAdapter,
	enrolledBridge *enrolledPolicyBridge,
	liveRouter identityport.LiveCommandRouter,
	natsClient *platformnats.Client,
	isLeader func() bool,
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
			Router:   liveRouter,
			Reader:   observationStore,
		},
		Store: rolloutStore,
	}
	rolloutDispatcher, err := dispatcher.NewDirectDispatcher(reconcilerUC)
	if err != nil {
		return rolloutRuntimeDeps{}, fmt.Errorf("initialize rollout direct dispatcher: %w", err)
	}

	var deploymentDispatcher rolloutport.DeploymentDispatcher
	if natsClient != nil {
		natsDepDispatcher, depDispErr := rolloutnats.NewDeploymentDispatcher(natsClient.JetStream())
		if depDispErr != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("initialize deployment NATS dispatcher: %w", depDispErr)
		}
		deploymentDispatcher = natsDepDispatcher

		workerPool, poolErr := rolloutnats.NewDeploymentWorkerPool(
			natsClient.JetStream(),
			rolloutDispatcher,
			deploymentStore,
			rolloutnats.DefaultWorkerCount,
			logger,
		)
		if poolErr != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("initialize rollout worker pool: %w", poolErr)
		}
		if err := workerPool.Start(ctx); err != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("start rollout worker pool: %w", err)
		}
		resources.add("rollout deployment worker pool", workerPool.Stop)
	} else {
		directDepDispatcher, depDispErr := dispatcher.NewDirectDeploymentDispatcher(rolloutDispatcher, deploymentStore)
		if depDispErr != nil {
			return rolloutRuntimeDeps{}, fmt.Errorf("initialize deployment direct dispatcher: %w", depDispErr)
		}
		deploymentDispatcher = directDepDispatcher
		resources.add("deployment dispatcher", directDepDispatcher.Stop)
	}

	agentDirectory := rolloutadapters.IdentityAgentDirectory{Registry: registry, Reader: observationStore}
	deploymentUC := rolloutusecase.DeploymentUseCase{
		Revisions:      revisionReader,
		Deployments:    deploymentStore,
		Assignments:    rolloutStore,
		Agents:         agentDirectory,
		Reconciler:     rolloutDispatcher,
		Runner:         deploymentDispatcher,
		MaxConcurrency: rolloutdomain.DefaultBulkFanOutConcurrency,
		Audit:          auditEmitFunc(natsClient, logger),
	}
	policyStore, policyStoreErr := rolloutmongo.NewMongoPolicyStore(db.Handle())
	if policyStoreErr != nil {
		return rolloutRuntimeDeps{}, fmt.Errorf("initialize policy store: %w", policyStoreErr)
	}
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
		Audit:      auditEmitFunc(natsClient, logger),
	}
	enrolledBridge.Bind(driftUC)
	if callbacks != nil {
		observer := newQueuedRemoteConfigObserver(rolloutDispatcher, driftUC, logger)
		registry.SetRemoteConfigObserver(observer)
		resources.add("remote config observer", observer.Stop)

		connObserver := newQueuedAgentConnectedObserver(rolloutDispatcher, driftUC, logger)
		registry.SetAgentConnectedObserver(connObserver)
		resources.add("agent connected observer", connObserver.Stop)

		sweeper := startPeriodicDriftSweeper(ctx, driftUC, deploymentUC.AdvanceScheduledAndWaves, rolloutdomain.DefaultDriftSweepInterval, isLeader, logger)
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
