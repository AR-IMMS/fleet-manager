package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"

	configusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/usecase"
	configgrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/delivery/grpc"
	configcatalog "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/catalog"
	configmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/mongodb"
	configvalidator "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/validator"
	configyaml "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/yamlparse"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	identitygrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/grpc"
	identityhttp "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/http"
	identityopamp "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/opamp"
	identitymongo "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/infrastructure/mongodb"
	identitynats "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/infrastructure/nats"
	opsport "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	opsgrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/delivery/grpc"
	opsdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
	opsadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/adapters"
	opsmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/mongodb"
	opspreview "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/preview"
	rolloutmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/mongodb"
	"github.com/AR-IMMS/fleet-manager/internal/platform/grpcapi"
	httpserver "github.com/AR-IMMS/fleet-manager/internal/platform/httpserver"
	"github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
	platformnats "github.com/AR-IMMS/fleet-manager/internal/platform/nats"
	"github.com/AR-IMMS/fleet-manager/internal/platform/s3presign"
)

func operationUpdatedEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(context.Context, opsdomain.RestartOperation) {
	if natsClient == nil {
		return nil
	}
	return func(ctx context.Context, op opsdomain.RestartOperation) {
		occurredAt := op.VerifiedAt.UTC()
		if occurredAt.IsZero() {
			occurredAt = op.RequestedAt.UTC()
		}
		if occurredAt.IsZero() {
			occurredAt = time.Now().UTC()
		}
		payload, err := json.Marshal(map[string]any{
			"event_id":     fmt.Sprintf("op-%s-%d-%s", op.OperationID, occurredAt.UnixMilli(), op.Status),
			"event_type":   platformnats.SubjectOperationUpdated,
			"occurred_at":  occurredAt.Format(time.RFC3339Nano),
			"operation_id": op.OperationID,
			"agent_id":     op.AgentID,
			"data": map[string]any{
				"operation_id":   op.OperationID,
				"operation_type": op.EffectiveType(),
				"agent_id":       op.AgentID,
				"status":         op.Status,
				"package_status": op.PackageStatus,
				"target_version": op.TargetVersion,
				"new_version":    op.NewVersion,
				"rolled_back":    op.RolledBack,
				"last_error":     op.LastError,
				"updated_at":     occurredAt.Format(time.RFC3339Nano),
			},
		})
		if err != nil {
			if logger != nil {
				logger.Warn("marshal operation updated event failed", "operation_id", op.OperationID, "error", err)
			}
			return
		}
		if _, err := natsClient.JetStream().Publish(ctx, platformnats.SubjectOperationUpdated, payload); err != nil {
			if logger != nil {
				logger.Warn("publish operation updated event failed", "operation_id", op.OperationID, "error", err)
			}
		}
	}
}

func otlpRotatedEmitFunc(natsClient *platformnats.Client, logger *slog.Logger) func(context.Context, string) {
	if natsClient == nil {
		return nil
	}
	return func(ctx context.Context, agentID string) {
		payload, err := json.Marshal(map[string]string{
			"agent_id": agentID,
			"reason":   "otlp_credential_rotated",
		})
		if err != nil {
			if logger != nil {
				logger.Warn("marshal OTLP credential rotated event failed", "agent_id", agentID, "error", err)
			}
			return
		}
		if _, err := natsClient.JetStream().Publish(ctx, platformnats.SubjectOTLPCredentialRotated, payload); err != nil {
			if logger != nil {
				logger.Warn("publish OTLP credential rotated event failed", "agent_id", agentID, "error", err)
			}
		}
	}
}

// runtimeState holds the components needed by application orchestration.
//
// Concrete persistence adapters stay inside composition and are not exposed
// to the application lifecycle.
type runtimeState struct {
	natsClient      *platformnats.Client
	readiness       *FleetReadiness
	http            *httpserver.Server
	grpc            *grpcapi.Server
	opamp           *identityopamp.OpAMPServer
	authenticator   *usecase.AuthenticateCredentialUseCase
	credentialStore *identitymongo.MongoCredentialStore
}

// wireRuntime constructs and starts runtime dependencies.
//
// Resources are registered immediately after successful acquisition.
// A partial runtime is returned on failure so shutdown can mark readiness
// as draining before releasing any acquired resources.
func wireRuntime(
	ctx context.Context,
	cfg Config,
	logger *slog.Logger,
	resources *lifecycle,
) (*runtimeState, error) {
	runtime := &runtimeState{}
	if err := validateDurabilityBuild(cfg); err != nil {
		return runtime, err
	}

	db, err := mongodb.Open(ctx, mongodb.Options{
		URI:              cfg.Mongo.URI,
		Database:         cfg.Mongo.Database,
		AppName:          cfg.Mongo.AppName,
		ConnectTimeout:   cfg.Mongo.ConnectTimeout,
		OperationTimeout: cfg.Mongo.OperationTimeout,
	})
	if err != nil {
		return runtime, err
	}

	resources.add("storage", db.Close)

	var isLeader func() bool
	if cfg.NATS.URL != "" {
		runtime.natsClient, err = platformnats.Connect(ctx, platformnats.Options{
			URL:            cfg.NATS.URL,
			Name:           "fleet-manager",
			ConnectTimeout: cfg.NATS.ConnectTimeout,
			StreamReplicas: cfg.NATS.StreamReplicas,
		})
		if err != nil {
			return runtime, fmt.Errorf("initialize NATS client: %w", err)
		}
		resources.add("nats", runtime.natsClient.Close)
		logger.InfoContext(ctx, "NATS JetStream connected and streams reconciled")

		leaderElector, leaderErr := platformnats.NewLeaderElector(ctx, runtime.natsClient.JetStream(), platformnats.LeaderElectorOptions{
			Replicas: runtime.natsClient.StreamReplicas(),
		}, logger)
		if leaderErr != nil {
			return runtime, fmt.Errorf("initialize NATS leader elector: %w", leaderErr)
		}
		leaderElector.Start(ctx)
		resources.add("leader elector", leaderElector.Stop)
		isLeader = leaderElector.IsLeader
	}

	if err := identitymongo.InitializeSchema(ctx, db.Handle()); err != nil {
		return runtime, fmt.Errorf("initialize identity schema: %w", err)
	}
	if err := configmongo.InitializeSchema(ctx, db.Handle()); err != nil {
		return runtime, fmt.Errorf("initialize configuration schema: %w", err)
	}
	if err := rolloutmongo.InitializeSchema(ctx, db.Handle()); err != nil {
		return runtime, fmt.Errorf("initialize rollout schema: %w", err)
	}
	if err := opsmongo.InitializeSchema(ctx, db.Handle()); err != nil {
		return runtime, fmt.Errorf("initialize operations schema: %w", err)
	}
	runtime.credentialStore, err = identitymongo.NewMongoCredentialStore(db.Handle())
	if err != nil {
		return runtime, fmt.Errorf("initialize identity store: %w", err)
	}
	runtime.authenticator, err = usecase.NewAuthenticateCredentialUseCase(
		runtime.credentialStore,
		cfg.AuthTimeout,
	)
	if err != nil {
		return runtime, fmt.Errorf("initialize identity authenticator: %w", err)
	}
	registry := session.NewRegistry()
	var callbacks *identityopamp.CallbackAdapter
	if cfg.Enabled {
		var callbackErr error
		callbacks, callbackErr = identityopamp.NewCallbackAdapter(
			runtime.authenticator,
			usecase.AuthorizeSupervisorSessionUseCase{Authorizer: runtime.credentialStore},
			logger,
		)
		if callbackErr != nil {
			return runtime, fmt.Errorf("initialize OpAMP callbacks: %w", callbackErr)
		}
		registry = callbacks.Sessions()
	}
	observationStore := identitymongo.NewMongoObservationStore(db.Handle())
	registry.SetObservationStore(observationStore)
	if runtime.natsClient != nil {
		hwObserver := newAsyncHardwareObserver(ctx, runtime.natsClient, logger)
		registry.SetHardwareObserver(hwObserver)
		resources.add("hardware observer", hwObserver.Stop)
	}
	if cfg.Enabled {
		if err := registry.StartObservationPersistence(4, logger); err != nil {
			return runtime, fmt.Errorf("start observation persistence: %w", err)
		}
		resources.add("observation persistence", registry.StopObservationPersistence)
	}
	var enrollmentRoutes []*identityhttp.EnrollmentRoutes
	enrolledBridge := newEnrolledPolicyBridge(logger)
	if cfg.Enrollment.Enabled {
		enrollmentStore, storeErr := identitymongo.NewMongoEnrollmentStore(db.Handle(), cfg.Enrollment.EncryptionKey)
		if storeErr != nil {
			return runtime, fmt.Errorf("initialize enrollment store: %w", storeErr)
		}
		if transactionErr := enrollmentStore.VerifyTransactionSupport(ctx); transactionErr != nil {
			return runtime, fmt.Errorf("verify Mongo transaction support for enrollment: %w", transactionErr)
		}
		lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: cfg.Enrollment.DefaultInviteTTL, MaximumInviteTTL: cfg.Enrollment.MaximumInviteTTL, RecoveryTTL: cfg.Enrollment.RecoveryTTL}
		localRouter := session.LocalCommandRouter{Hub: registry}
		var router port.LiveCommandRouter = localRouter
		var sharedRoutes identitynats.RouteDirectory
		if runtime.natsClient != nil {
			var liveRouter *identitynats.LiveConnRouter
			if kv, kvErr := runtime.natsClient.EnsureAgentRoutesBucket(ctx); kvErr == nil {
				host, _ := os.Hostname()
				safeHost := regexp.MustCompile(`[^a-zA-Z0-9_-]`).ReplaceAllString(host, "-")
				if safeHost == "" {
					safeHost = "replica"
				}
				var suffix [4]byte
				_, _ = rand.Read(suffix[:])
				replicaID := fmt.Sprintf("%s-%s", safeHost, hex.EncodeToString(suffix[:]))
				kvDir := identitynats.NewNATSKVRouteDirectory(kv)
				if sharded, shardErr := identitynats.NewShardedLiveConnRouter(
					localRouter,
					registry,
					runtime.natsClient.Conn(),
					kvDir,
					replicaID,
					cfg.NATS.RequestTimeout,
					logger,
				); shardErr == nil {
					liveRouter = sharded
					sharedRoutes = kvDir
					sharded.StartAsyncRouteWriter(ctx)
					refreshCtx, cancelRefresh := context.WithCancel(ctx)
					refreshDone := make(chan struct{})
					go func() {
						defer close(refreshDone)
						ticker := time.NewTicker(90 * time.Second)
						defer ticker.Stop()
						for {
							select {
							case <-refreshCtx.Done():
								return
							case <-ticker.C:
								live := registry.ListLiveAgents()
								ids := make([]domain.AgentID, 0, len(live))
								for _, a := range live {
									ids = append(ids, a.AgentID)
								}
								sharded.RefreshLiveRoutes(refreshCtx, ids)
							}
						}
					}()
					resources.add("sharded route refresh", func(stopCtx context.Context) error {
						cancelRefresh()
						select {
						case <-refreshDone:
							return nil
						case <-stopCtx.Done():
							return stopCtx.Err()
						}
					})
					logger.InfoContext(ctx, "sharded NATS KV live conn router enabled", "replica_id", replicaID)
				} else {
					logger.WarnContext(ctx, "sharded live conn router init failed; falling back to legacy per-agent routing", "error", shardErr)
				}
			} else {
				logger.WarnContext(ctx, "NATS KV agent routes bucket unavailable; falling back to legacy per-agent routing", "error", kvErr)
			}
			if liveRouter == nil {
				liveRouter = identitynats.NewLiveConnRouter(localRouter, registry, runtime.natsClient.Conn(), cfg.NATS.RequestTimeout, logger)
			}
			resources.add("live conn router", liveRouter.Close)
			router = liveRouter
		}
		var eventPub port.EnrollmentEventPublisher
		if runtime.natsClient != nil {
			eventPub = identitynats.NewEnrollmentPublisher(runtime.natsClient.JetStream())
		}
		registry.SetConnectivityObserver(connectivityChangedEmitFunc(runtime.natsClient, logger))
		invChangedEmit := invitationChangedEmitFunc(runtime.natsClient, logger)
		createUseCase := usecase.CreateInvitationUseCase{Store: enrollmentStore, Lifetimes: lifetimes, OnInvitationChanged: invChangedEmit}
		cancelUseCase := usecase.CancelInvitationUseCase{Store: enrollmentStore, Lifetimes: lifetimes, OnInvitationChanged: invChangedEmit}
		revokeUseCase := usecase.RevokeAgentUseCase{Store: enrollmentStore, Router: router}
		queriesUseCase := usecase.QueryEnrollmentUseCase{Reader: enrollmentStore, Lifetimes: lifetimes}
		summaryUseCase := usecase.GetInventorySummaryUseCase{
			Reader:   enrollmentStore,
			Sessions: registry,
			Cache:    usecase.NewInventorySummaryCache(10 * time.Second),
		}
		desiredPackages, pkgErr := identityhttp.LoadDesiredPackageCatalog(cfg.Enrollment.DesiredPackageFile, cfg.Enrollment.DesiredPackageJSON)
		if pkgErr != nil {
			return runtime, fmt.Errorf("load desired package catalog: %w", pkgErr)
		}
		opsStore, opsStoreErr := opsmongo.NewMongoRestartOperationStore(db.Handle())
		if opsStoreErr != nil {
			return runtime, fmt.Errorf("initialize operations store: %w", opsStoreErr)
		}
		opsReleaseStore, relStoreErr := opsmongo.NewMongoPackageReleaseStore(db.Handle())
		if relStoreErr != nil {
			return runtime, fmt.Errorf("initialize package release store: %w", relStoreErr)
		}
		if err := opsReleaseStore.SeedFromJSON(ctx, cfg.Artifacts.PackageReleasesFile, cfg.Artifacts.PackageReleasesJSON); err != nil {
			return runtime, fmt.Errorf("seed package releases: %w", err)
		}
		opsDesiredStore, desStoreErr := opsmongo.NewMongoAgentDesiredPackageStore(db.Handle())
		if desStoreErr != nil {
			return runtime, fmt.Errorf("initialize desired package store: %w", desStoreErr)
		}
		var opsPresigner opsport.ArtifactPresigner
		if cfg.Artifacts.Enabled() {
			signer, signErr := s3presign.NewPresigner(s3presign.Options{
				Endpoint:        cfg.Artifacts.S3Endpoint,
				PublicEndpoint:  cfg.Artifacts.PublicEndpoint,
				Region:          cfg.Artifacts.S3Region,
				Bucket:          cfg.Artifacts.S3Bucket,
				UsePathStyle:    cfg.Artifacts.S3UsePathStyle,
				AccessKeyID:     cfg.Artifacts.S3AccessKeyID,
				SecretAccessKey: cfg.Artifacts.S3SecretAccessKey,
				PresignTTL:      cfg.Artifacts.PresignTTL,
			})
			if signErr != nil {
				return runtime, fmt.Errorf("initialize artifact presigner: %w", signErr)
			}
			if signer != nil {
				opsPresigner = signer
			}
		}
		opsAudit := auditEmitFunc(runtime.natsClient, logger)
		configCatalog, catalogErr := configcatalog.NewEmbeddedRepository()
		if catalogErr != nil {
			return runtime, fmt.Errorf("initialize configuration catalog: %w", catalogErr)
		}
		discoveryStore := identitymongo.NewMongoDiscoveryStore(db.Handle())
		var selfUninstallAudit func(context.Context, string, string, string, string)
		if opsAudit != nil {
			selfUninstallAudit = func(aCtx context.Context, action, resourceType, resourceID, detail string) {
				opsAudit(aCtx, action, resourceType, resourceID, map[string]string{"reason": detail})
			}
		}
		routes, handlerErr := identityhttp.NewEnrollmentRoutes(&identityhttp.EnrollmentUseCases{
			Exchange: usecase.ExchangeInvitationUseCase{
				Store:            enrollmentStore,
				Lifetimes:        lifetimes,
				OpAMPEndpoint:    cfg.Enrollment.OpAMPEndpoint,
				EnrolledObserver: enrolledBridge,
				EventPublisher:   eventPub,
				EventStore:       enrollmentStore,
			},
			Recover: usecase.RecoverEnrollmentUseCase{Store: enrollmentStore, Lifetimes: lifetimes},
			RotateOTLP: &usecase.RotateOTLPCredentialUseCase{
				Verifier:  runtime.credentialStore,
				Rotator:   runtime.credentialStore,
				Audit:     opsAudit,
				OnRotated: otlpRotatedEmitFunc(runtime.natsClient, logger),
			},
			Verifier:                runtime.credentialStore,
			DesiredPackages:         desiredPackages,
			PerAgentDesiredPackages: desiredPackageBridge{store: opsDesiredStore},
			PackageStatusRecorder: packageStatusBridge{
				uc: opsusecase.ReportPackageStatusUseCase{
					Store:   opsStore,
					Desired: opsDesiredStore,
					Audit:   opsAudit,
				},
			},
			SelfUninstall: &usecase.SelfUninstallAgentUseCase{
				Revoke:      revokeUseCase,
				NodeLookup:  discoveryStore,
				OutboxStore: enrollmentStore,
				Publisher:   natsUninstallEventPublisher{natsClient: runtime.natsClient},
				Audit:       selfUninstallAudit,
				Logger:      logger,
			},
			RecordDiscovery: &usecase.RecordDiscoveryUseCase{
				Store:       discoveryStore,
				Recommender: catalogTemplateRecommender{catalog: configCatalog},
				OnUpdated:   agentDiscoveryEmitFunc(runtime.natsClient, logger),
			},
		})
		if handlerErr != nil {
			return runtime, fmt.Errorf("initialize enrollment HTTP adapter: %w", handlerErr)
		}
		grpcHandler, grpcErr := identitygrpc.NewHandler(identitygrpc.Dependencies{
			Create:  createUseCase,
			Cancel:  cancelUseCase,
			Revoke:  revokeUseCase,
			Queries: queriesUseCase,
			Summary: summaryUseCase,
		})
		if grpcGRPCErr := grpcErr; grpcGRPCErr != nil {
			return runtime, fmt.Errorf("initialize enrollment gRPC adapter: %w", grpcGRPCErr)
		}
		runtimeGRPCHandler := identitygrpc.NewRuntimeHandlerWithReader(registry, observationStore)
		configStore, configStoreErr := configmongo.NewMongoRevisionStore(db.Handle())
		if configStoreErr != nil {
			return runtime, fmt.Errorf("initialize configuration store: %w", configStoreErr)
		}
		configurationStore, configurationStoreErr := configmongo.NewMongoConfigurationStore(db.Handle())
		if configurationStoreErr != nil {
			return runtime, fmt.Errorf("initialize 2-tier configuration store: %w", configurationStoreErr)
		}
		configGuard := configyaml.NewSecretGuard()
		configPathGuard := configyaml.NewPathGuard()
		configExtractor := configyaml.NewExtractor()
		configValidator := configvalidator.NewOtelcolValidator(configvalidator.Options{
			BinaryPath:     cfg.Validator.BinaryPath,
			Timeout:        cfg.Validator.Timeout,
			MaxConcurrency: cfg.Validator.MaxConcurrency,
		})
		configCompiler, compilerErr := configcatalog.NewCompiler(configCatalog)
		if compilerErr != nil {
			return runtime, fmt.Errorf("initialize configuration composer compiler: %w", compilerErr)
		}
		configGRPCHandler, configGRPCErr := configgrpc.NewHandler(configgrpc.Dependencies{
			Create: configusecase.CreateRevisionUseCase{
				Guard:        configGuard,
				PathGuard:    configPathGuard,
				Extractor:    configExtractor,
				Validator:    configValidator,
				Store:        configStore,
				ConfigStore:  configurationStore,
				MaxYAMLBytes: cfg.Validator.MaxYAMLBytes,
			},
			Validate: configusecase.ValidateConfigUseCase{
				Guard:        configGuard,
				PathGuard:    configPathGuard,
				Extractor:    configExtractor,
				Validator:    configValidator,
				MaxYAMLBytes: cfg.Validator.MaxYAMLBytes,
			},
			Queries: configusecase.QueryRevisionUseCase{
				Store: configStore,
				Guard: configGuard,
			},
			Catalog: configusecase.ListCatalogComponentsUseCase{Catalog: configCatalog},
			Templates: configusecase.TemplateUseCase{
				Templates: configCatalog,
				Compiler:  configCompiler,
				Guard:     configGuard,
				PathGuard: configPathGuard,
				Extractor: configExtractor,
			},
			Compose: configusecase.ComposeRevisionUseCase{
				Compiler:     configCompiler,
				Guard:        configGuard,
				PathGuard:    configPathGuard,
				Extractor:    configExtractor,
				Validator:    configValidator,
				Store:        configStore,
				ConfigStore:  configurationStore,
				MaxYAMLBytes: cfg.Validator.MaxYAMLBytes,
			},
			Configs: configusecase.ConfigurationUseCase{
				ConfigStore:  configurationStore,
				RevStore:     configStore,
				Catalog:      configCatalog,
				Compiler:     configCompiler,
				Guard:        configGuard,
				PathGuard:    configPathGuard,
				Extractor:    configExtractor,
				Validator:    configValidator,
				MaxYAMLBytes: cfg.Validator.MaxYAMLBytes,
			},
		})
		if configGRPCErr != nil {
			return runtime, fmt.Errorf("initialize configuration gRPC adapter: %w", configGRPCErr)
		}
		rolloutDeps, rolloutErr := wireRolloutRuntime(ctx, cfg, db, configStore, registry, observationStore, callbacks, enrolledBridge, router, runtime.natsClient, isLeader, logger, resources)
		if rolloutErr != nil {
			return runtime, rolloutErr
		}
		rolloutGRPCHandler := rolloutDeps.grpcHandler
		opsControl := opsadapters.IdentityControlClient{
			Registry: registry,
			Router:   router,
			Reader:   observationStore,
		}
		opsCustomClient := opsadapters.IdentityCustomMessageClient{
			Registry: registry,
			Router:   router,
		}
		if callbacks != nil {
			healthObserver := newQueuedHealthObserver(opsusecase.RestartHealthReconciler{
				Store:     opsStore,
				Desired:   opsDesiredStore,
				Audit:     opsAudit,
				OnUpdated: operationUpdatedEmitFunc(runtime.natsClient, logger),
			}, logger)
			registry.SetHealthObserver(healthObserver)
			resources.add("health observer", healthObserver.Stop)
		}
		opsGRPCHandler, opsGRPCErr := opsgrpc.NewHandler(opsgrpc.Dependencies{
			Capture: opsusecase.CaptureSnapshotUseCase{
				Client: opsCustomClient,
			},
			Preview: opsusecase.PreviewProcessorUseCase{
				Executor: opspreview.NewOtelcolPreviewExecutor(opspreview.Options{
					BinaryPath:     cfg.Validator.BinaryPath,
					Timeout:        cfg.Validator.Timeout,
					MaxConcurrency: cfg.Validator.MaxConcurrency,
				}),
			},
			Diagnostics: opsusecase.GetAgentDiagnosticsUseCase{
				Client:  opsCustomClient,
				Control: opsControl,
			},
			Restart: opsusecase.RestartCollectorUseCase{
				Control:   opsControl,
				Store:     opsStore,
				Releases:  opsReleaseStore,
				Desired:   opsDesiredStore,
				Presigner: opsPresigner,
				Audit:     opsAudit,
				OnUpdated: operationUpdatedEmitFunc(runtime.natsClient, logger),
			},
			RestartQuery: opsusecase.GetRestartOperationUseCase{
				Control:   opsControl,
				Store:     opsStore,
				Desired:   opsDesiredStore,
				Audit:     opsAudit,
				OnUpdated: operationUpdatedEmitFunc(runtime.natsClient, logger),
			},
		})
		if opsGRPCErr != nil {
			return runtime, fmt.Errorf("initialize operations gRPC adapter: %w", opsGRPCErr)
		}
		runtime.grpc, err = grpcapi.NewServer(grpcapi.ServerOptions{
			ListenAddress: cfg.GRPC.ListenAddress,
			TLSCertFile:   cfg.HTTP.TLSCertFile,
			TLSKeyFile:    cfg.HTTP.TLSKeyFile,
			ClientCAFile:  cfg.HTTP.ClientCAFile,
			AllowedCoreCN: cfg.Enrollment.CoreClientCN,
		}, grpcHandler, runtimeGRPCHandler, configGRPCHandler, rolloutGRPCHandler, opsGRPCHandler)
		if err != nil {
			return runtime, fmt.Errorf("initialize gRPC server: %w", err)
		}
		if err := runtime.grpc.Start(ctx); err != nil {
			return runtime, fmt.Errorf("start gRPC server: %w", err)
		}
		resources.add("grpc", runtime.grpc.Shutdown)
		logger.InfoContext(ctx, "gRPC listener started", "address", runtime.grpc.Addr().String())
		if cfg.Enrollment.OTLPIngressClientCN != "" {
			if err := routes.SetOTLPIntrospection(&usecase.IntrospectOTLPCredentialUseCase{Verifier: runtime.credentialStore}, cfg.Enrollment.OTLPIngressClientCN); err != nil {
				return runtime, fmt.Errorf("initialize OTLP introspection adapter: %w", err)
			}
		}
		enrollmentRoutes = append(enrollmentRoutes, routes)
		if runtime.natsClient != nil {
			sweeperCtx, cancelSweeper := context.WithCancel(ctx)
			sweeperDone := make(chan struct{})
			sweeper := usecase.EnrollmentEventSweeper{
				Store:     enrollmentStore,
				Publisher: eventPub,
				IsLeader:  isLeader,
				Logger:    logger,
			}
			go func() {
				defer close(sweeperDone)
				sweeper.Run(sweeperCtx)
			}()
			resources.add("enrollment event sweeper", func(stopCtx context.Context) error {
				cancelSweeper()
				select {
				case <-sweeperDone:
					return nil
				case <-stopCtx.Done():
					return stopCtx.Err()
				}
			})

			uninstallSweeperCtx, cancelUninstallSweeper := context.WithCancel(ctx)
			uninstallSweeperDone := make(chan struct{})
			uninstallSweeper := usecase.UninstallEventSweeper{
				Store:     enrollmentStore,
				Publisher: natsUninstallEventPublisher{natsClient: runtime.natsClient},
				IsLeader:  isLeader,
				Logger:    logger,
			}
			go func() {
				defer close(uninstallSweeperDone)
				uninstallSweeper.Run(uninstallSweeperCtx)
			}()
			resources.add("uninstall event sweeper", func(stopCtx context.Context) error {
				cancelUninstallSweeper()
				select {
				case <-uninstallSweeperDone:
					return nil
				case <-stopCtx.Done():
					return stopCtx.Err()
				}
			})

			revConsumer := identitynats.NewRevocationConsumer(runtime.natsClient.JetStream(), revokeUseCase, logger)
			if err := revConsumer.Start(ctx); err != nil {
				return runtime, fmt.Errorf("start revocation consumer: %w", err)
			}
			resources.add("revocation consumer", revConsumer.Stop)

			staleCtx, cancelStale := context.WithCancel(ctx)
			staleDone := make(chan struct{})
			staleSweeper := usecase.StaleAgentSweeperUseCase{
				Store: observationStore,
				IsAgentLive: func(checkCtx context.Context, rawID string) bool {
					id, err := domain.ParseAgentID(rawID)
					if err != nil {
						return false
					}
					if registry.HasLiveSession(id) {
						return true
					}
					if sharedRoutes != nil {
						_, ok, lookupErr := sharedRoutes.Lookup(checkCtx, id)
						if lookupErr != nil {
							// Fail safe: skip stale marking when shared route directory is unreachable.
							if checkCtx.Err() == nil {
								logger.WarnContext(checkCtx, "skipping stale check due to route lookup error", "agent_id", rawID, "error", lookupErr)
							}
							return true
						}
						if ok {
							return true
						}
					}
					return false
				},
				Threshold: cfg.StaleAgentThreshold,
				Interval:  cfg.StaleSweepInterval,
				IsLeader:  isLeader,
				OnStale:   agentStaleEmitFunc(runtime.natsClient, opsAudit, logger),
				Logger:    logger,
			}
			go func() {
				defer close(staleDone)
				staleSweeper.Run(staleCtx)
			}()
			resources.add("stale agent sweeper", func(stopCtx context.Context) error {
				cancelStale()
				select {
				case <-staleDone:
					return nil
				case <-stopCtx.Done():
					return stopCtx.Err()
				}
			})
		}
	}

	if cfg.Enabled {
		runtime.opamp, err = identityopamp.NewServer(cfg.OpAMPConfig, callbacks, logger)
		if err != nil {
			return runtime, fmt.Errorf("initialize OpAMP server: %w", err)
		}
		if err := runtime.opamp.Start(); err != nil {
			return runtime, fmt.Errorf("start OpAMP server: %w", err)
		}
		resources.add("OpAMP", runtime.opamp.Stop)
		logger.InfoContext(ctx, "OpAMP listener started", "address", runtime.opamp.Addr().String())
	}
	readinessChecks := []ReadinessCheck{{
		Name:  "storage",
		Check: db.Ping,
	}}
	if runtime.opamp != nil {
		readinessChecks = append(readinessChecks, ReadinessCheck{
			Name: "opamp",
			Check: func(context.Context) error {
				if err := runtime.opamp.Err(); err != nil {
					return fmt.Errorf("OpAMP listener failed: %w", err)
				}
				if runtime.opamp.Addr() == nil {
					return fmt.Errorf("OpAMP listener is unavailable")
				}
				return nil
			},
		})
	}
	if runtime.natsClient != nil {
		readinessChecks = append(readinessChecks, ReadinessCheck{
			Name:  "nats",
			Check: runtime.natsClient.Ping,
		})
	}
	if runtime.grpc != nil {
		readinessChecks = append(readinessChecks, ReadinessCheck{Name: "grpc", Check: func(context.Context) error {
			if runtime.grpc.Addr() == nil {
				return fmt.Errorf("gRPC listener is unavailable")
			}
			return nil
		}})
	}
	runtime.readiness, err = NewFleetReadiness(readinessChecks...)
	if err != nil {
		return runtime, err
	}

	router, err := newRouter(
		runtime.readiness,
		cfg.HTTP.ReadinessTimeout,
		cfg.HTTP.APIDocsEnabled,
		enrollmentRoutes...,
	)
	if err != nil {
		return runtime, err
	}

	runtime.http, err = httpserver.New(
		httpserver.Options{
			ListenAddress:     cfg.HTTP.ListenAddress,
			TLSCertFile:       cfg.HTTP.TLSCertFile,
			TLSKeyFile:        cfg.HTTP.TLSKeyFile,
			ClientCAFile:      cfg.HTTP.ClientCAFile,
			ReadHeaderTimeout: cfg.HTTP.ReadHeaderTimeout,
			ReadTimeout:       cfg.HTTP.ReadTimeout,
			WriteTimeout:      cfg.HTTP.WriteTimeout,
			IdleTimeout:       cfg.HTTP.IdleTimeout,
		},
		router,
	)
	if err != nil {
		return runtime, err
	}

	if err := runtime.http.Start(ctx); err != nil {
		return runtime, err
	}

	resources.add("http", runtime.http.Shutdown)

	logger.InfoContext(
		ctx,
		"http listener started",
		"address", runtime.http.Addr().String(),
	)

	return runtime, nil
}
