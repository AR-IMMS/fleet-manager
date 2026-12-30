package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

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
		Store:               rolloutStore,
		OnAssignmentUpdated: assignmentUpdatedEmitFunc(natsClient, logger),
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
		OnUpdated:      deploymentUpdatedEmitFunc(natsClient, logger),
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
		waveTrigger := startWaveProgressionTrigger(ctx, deploymentUC.AdvanceScheduledAndWaves, isLeader, defaultWaveTriggerDebounce, logger)
		resources.add("rollout wave trigger", waveTrigger.Stop)

		observer := newQueuedRemoteConfigObserver(rolloutDispatcher, driftUC, logger, waveTrigger.Signal)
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

func deploymentUpdatedEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(context.Context, rolloutdomain.Deployment) {
	if natsClient == nil {
		return nil
	}
	return func(ctx context.Context, dep rolloutdomain.Deployment) {
		summary := dep.Summary
		now := dep.UpdatedAt.UTC()
		if now.IsZero() {
			now = time.Now().UTC()
		}
		payload, err := json.Marshal(map[string]any{
			"event_id":      fmt.Sprintf("dep-%s-%d-%s", dep.DeploymentID, now.UnixMilli(), dep.Status),
			"event_type":    platformnats.SubjectDeploymentUpdated,
			"occurred_at":   now.Format(time.RFC3339Nano),
			"deployment_id": dep.DeploymentID,
			"data": map[string]any{
				"deployment_id": dep.DeploymentID,
				"config_id":     dep.ConfigID,
				"revision_id":   dep.RevisionID,
				"status":        dep.Status,
				"strategy":      dep.Strategy,
				"current_wave":  dep.CurrentWave,
				"total_waves":   dep.TotalWaves,
				"paused_reason": dep.PausedReason,
				"auto_rollback": dep.AutoRollback,
				"summary":       summary,
				"updated_at":    now.Format(time.RFC3339Nano),
			},
		})
		if err != nil {
			if logger != nil {
				logger.Warn("marshal deployment updated event failed", "deployment_id", dep.DeploymentID, "error", err)
			}
			return
		}
		if _, err := natsClient.JetStream().Publish(ctx, platformnats.SubjectDeploymentUpdated, payload); err != nil {
			if logger != nil {
				logger.Warn("publish deployment updated event failed", "deployment_id", dep.DeploymentID, "error", err)
			}
		}
	}
}
