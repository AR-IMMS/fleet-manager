package app

import (
	"context"
	"fmt"
	"log/slog"

	configusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/application/usecase"
	configgrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/delivery/grpc"
	configcatalog "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/catalog"
	configmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/mongodb"
	configvalidator "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/validator"
	configyaml "github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/infrastructure/yamlparse"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/session"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	identitygrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/grpc"
	identityhttp "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/http"
	identityopamp "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/opamp"
	identityrestate "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/delivery/restate"
	identitymongo "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/infrastructure/mongodb"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	opsgrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/delivery/grpc"
	opsadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/adapters"
	opsmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/mongodb"
	opspreview "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/infrastructure/preview"
	rolloutport "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	rolloutusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/usecase"
	rolloutgrpc "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/delivery/grpc"
	rolloutrestate "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/delivery/restate"
	rolloutdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	rolloutadapters "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/adapters"
	rolloutmongo "github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/mongodb"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/infrastructure/restateclient"
	"github.com/AR-IMMS/fleet-manager/internal/platform/grpcapi"
	httpserver "github.com/AR-IMMS/fleet-manager/internal/platform/httpserver"
	"github.com/AR-IMMS/fleet-manager/internal/platform/mongodb"
	"github.com/AR-IMMS/fleet-manager/internal/platform/orchestration"
)

// runtimeState holds the components needed by application orchestration.
//
// Concrete persistence adapters stay inside composition and are not exposed
// to the application lifecycle.
type runtimeState struct {
	restate         *orchestration.Host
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
	registry.SetObservationStore(identitymongo.NewMongoObservationStore(db.Handle()))
	if cfg.Enabled {
		if err := registry.StartObservationPersistence(4, logger); err != nil {
			return runtime, fmt.Errorf("start observation persistence: %w", err)
		}
		resources.add("observation persistence", registry.StopObservationPersistence)
	}
	var enrollmentRoutes []*identityhttp.EnrollmentRoutes
	if cfg.Enrollment.Enabled {
		enrollmentStore, storeErr := identitymongo.NewMongoEnrollmentStore(db.Handle(), cfg.Enrollment.EncryptionKey)
		if storeErr != nil {
			return runtime, fmt.Errorf("initialize enrollment store: %w", storeErr)
		}
		if transactionErr := enrollmentStore.VerifyTransactionSupport(ctx); transactionErr != nil {
			return runtime, fmt.Errorf("verify Mongo transaction support for enrollment: %w", transactionErr)
		}
		lifetimes := usecase.EnrollmentLifetimes{DefaultInviteTTL: cfg.Enrollment.DefaultInviteTTL, MaximumInviteTTL: cfg.Enrollment.MaximumInviteTTL, RecoveryTTL: cfg.Enrollment.RecoveryTTL}
		createUseCase := usecase.CreateInvitationUseCase{Store: enrollmentStore, Lifetimes: lifetimes}
		cancelUseCase := usecase.CancelInvitationUseCase{Store: enrollmentStore, Lifetimes: lifetimes}
		gateUseCase := usecase.ManageEnrollmentGateUseCase{Store: enrollmentStore, Lifetimes: lifetimes}
		queriesUseCase := usecase.QueryEnrollmentUseCase{Reader: enrollmentStore, Lifetimes: lifetimes}
		unlinkUseCase := usecase.UnlinkInstallationUseCase{Store: enrollmentStore}
		if callbacks != nil {
			unlinkUseCase.Sessions = callbacks.Sessions()
		}
		routes, handlerErr := identityhttp.NewEnrollmentRoutes(&identityhttp.EnrollmentUseCases{
			Exchange: usecase.ExchangeInvitationUseCase{Store: enrollmentStore, Lifetimes: lifetimes, OpAMPEndpoint: cfg.Enrollment.OpAMPEndpoint},
			Recover:  usecase.RecoverEnrollmentUseCase{Store: enrollmentStore, Lifetimes: lifetimes},
		})
		if handlerErr != nil {
			return runtime, fmt.Errorf("initialize enrollment HTTP adapter: %w", handlerErr)
		}
		grpcHandler, grpcErr := identitygrpc.NewHandler(identitygrpc.Dependencies{
			Create:  createUseCase,
			Cancel:  cancelUseCase,
			Gate:    gateUseCase,
			Queries: queriesUseCase,
		})
		if grpcErr != nil {
			return runtime, fmt.Errorf("initialize enrollment gRPC adapter: %w", grpcErr)
		}
		configStore, configStoreErr := configmongo.NewMongoRevisionStore(db.Handle())
		if configStoreErr != nil {
			return runtime, fmt.Errorf("initialize configuration store: %w", configStoreErr)
		}
		configGuard := configyaml.NewSecretGuard()
		configExtractor := configyaml.NewExtractor()
		configValidator := configvalidator.NewOtelcolValidator(configvalidator.Options{
			BinaryPath:     cfg.Validator.BinaryPath,
			Timeout:        cfg.Validator.Timeout,
			MaxConcurrency: cfg.Validator.MaxConcurrency,
		})
		configCatalog, catalogErr := configcatalog.NewEmbeddedRepository()
		if catalogErr != nil {
			return runtime, fmt.Errorf("initialize configuration catalog: %w", catalogErr)
		}
		configCompiler, compilerErr := configcatalog.NewCompiler(configCatalog)
		if compilerErr != nil {
			return runtime, fmt.Errorf("initialize configuration composer compiler: %w", compilerErr)
		}
		configGRPCHandler, configGRPCErr := configgrpc.NewHandler(configgrpc.Dependencies{
			Create: configusecase.CreateRevisionUseCase{
				Guard:        configGuard,
				Extractor:    configExtractor,
				Validator:    configValidator,
				Store:        configStore,
				MaxYAMLBytes: cfg.Validator.MaxYAMLBytes,
			},
			Validate: configusecase.ValidateConfigUseCase{
				Guard:        configGuard,
				Extractor:    configExtractor,
				Validator:    configValidator,
				MaxYAMLBytes: cfg.Validator.MaxYAMLBytes,
			},
			Queries: configusecase.QueryRevisionUseCase{Store: configStore},
			Catalog: configusecase.ListCatalogComponentsUseCase{Catalog: configCatalog},
			Templates: configusecase.TemplateUseCase{
				Templates: configCatalog,
				Compiler:  configCompiler,
				Guard:     configGuard,
				Extractor: configExtractor,
			},
			Compose: configusecase.ComposeRevisionUseCase{
				Compiler:     configCompiler,
				Guard:        configGuard,
				Extractor:    configExtractor,
				Validator:    configValidator,
				Store:        configStore,
				MaxYAMLBytes: cfg.Validator.MaxYAMLBytes,
			},
		})
		if configGRPCErr != nil {
			return runtime, fmt.Errorf("initialize configuration gRPC adapter: %w", configGRPCErr)
		}
		rolloutStore, rolloutStoreErr := rolloutmongo.NewMongoAssignmentStore(db.Handle())
		if rolloutStoreErr != nil {
			return runtime, fmt.Errorf("initialize rollout store: %w", rolloutStoreErr)
		}
		deploymentStore, depStoreErr := rolloutmongo.NewMongoDeploymentStore(db.Handle())
		if depStoreErr != nil {
			return runtime, fmt.Errorf("initialize deployment store: %w", depStoreErr)
		}
		revisionReader := rolloutadapters.ConfigurationRevisionReader{Store: configStore}
		reconcilerUC := rolloutusecase.AgentReconcilerUseCase{
			Revisions:   revisionReader,
			Delivery:    rolloutadapters.IdentityAgentDelivery{Registry: registry},
			Store:       rolloutStore,
			Deployments: deploymentStore,
		}
		var rolloutDispatcher rolloutport.ReconcilerDispatcher
		var deploymentDispatcher rolloutport.DeploymentDispatcher
		if cfg.Restate.Enabled && cfg.Restate.IngressURL != "" {
			rolloutDispatcher, err = restateclient.NewRestateDispatcher(cfg.Restate.IngressURL, cfg.Restate.IngressAuthKey, reconcilerUC)
			if err != nil {
				return runtime, fmt.Errorf("initialize rollout Restate dispatcher: %w", err)
			}
			deploymentDispatcher, err = restateclient.NewRestateDeploymentDispatcher(cfg.Restate.IngressURL, cfg.Restate.IngressAuthKey)
			if err != nil {
				return runtime, fmt.Errorf("initialize deployment Restate dispatcher: %w", err)
			}
		} else {
			rolloutDispatcher, err = restateclient.NewDirectDispatcher(reconcilerUC)
			if err != nil {
				return runtime, fmt.Errorf("initialize rollout direct dispatcher: %w", err)
			}
			directDepDispatcher, depDispErr := restateclient.NewDirectDeploymentDispatcher(rolloutDispatcher, deploymentStore)
			if depDispErr != nil {
				return runtime, fmt.Errorf("initialize deployment direct dispatcher: %w", depDispErr)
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
		if callbacks != nil {
			observer := newQueuedRemoteConfigObserver(rolloutDispatcher, logger)
			registry.SetRemoteConfigObserver(observer)
			resources.add("remote config observer", observer.Stop)

			connObserver := newQueuedAgentConnectedObserver(rolloutDispatcher, logger)
			registry.SetAgentConnectedObserver(connObserver)
			resources.add("agent connected observer", connObserver.Stop)
		}
		rolloutGRPCHandler, rolloutGRPCErr := rolloutgrpc.NewHandler(rolloutgrpc.Dependencies{
			Dispatcher:  rolloutDispatcher,
			Deployments: deploymentUC,
		})
		if rolloutGRPCErr != nil {
			return runtime, fmt.Errorf("initialize rollout gRPC adapter: %w", rolloutGRPCErr)
		}
		opsStore, opsStoreErr := opsmongo.NewMongoRestartOperationStore(db.Handle())
		if opsStoreErr != nil {
			return runtime, fmt.Errorf("initialize operations store: %w", opsStoreErr)
		}
		opsControl := opsadapters.IdentityControlClient{Registry: registry}
		opsCustomClient := opsadapters.IdentityCustomMessageClient{Registry: registry}
		if callbacks != nil {
			healthObserver := newQueuedHealthObserver(opsusecase.RestartHealthReconciler{Store: opsStore}, logger)
			registry.SetHealthObserver(healthObserver)
			resources.add("health observer", healthObserver.Stop)
		}
		opsGRPCHandler, opsGRPCErr := opsgrpc.NewHandler(opsgrpc.Dependencies{
			Capture: opsusecase.CaptureSnapshotUseCase{
				Client: opsCustomClient,
			},
			Preview: opsusecase.PreviewProcessorUseCase{
				Executor: opspreview.NewOtelcolPreviewExecutor(opspreview.Options{
					BinaryPath: cfg.Validator.BinaryPath,
				}),
			},
			Diagnostics: opsusecase.GetAgentDiagnosticsUseCase{
				Client:  opsCustomClient,
				Control: opsControl,
			},
			Restart: opsusecase.RestartCollectorUseCase{
				Control: opsControl,
				Store:   opsStore,
			},
			RestartQuery: opsusecase.GetRestartOperationUseCase{
				Control: opsControl,
				Store:   opsStore,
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
		}, grpcHandler, configGRPCHandler, rolloutGRPCHandler, opsGRPCHandler)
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
		if cfg.Restate.EnrollmentIngressURL != "" {
			publisher, err := identityrestate.NewEnrollmentPublisher(cfg.Restate.EnrollmentIngressURL, cfg.Restate.EnrollmentEventKey)
			if err != nil {
				return runtime, err
			}
			workerCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			dispatcher := usecase.EnrollmentDispatcher{Store: identitymongo.NewMongoEnrollmentOutbox(db.Handle()), Publisher: publisher, Logger: logger}
			go func() { defer close(done); dispatcher.Run(workerCtx) }()
			resources.add("enrollment outbox", func(stopCtx context.Context) error {
				cancel()
				select {
				case <-done:
					return nil
				case <-stopCtx.Done():
					return stopCtx.Err()
				}
			})
		}
		if cfg.Restate.Enabled {
			handler, err := identityrestate.NewIdentityLifecycleHandler(gateUseCase, unlinkUseCase)
			if err != nil {
				return runtime, err
			}
			reconcilerObject, err := rolloutrestate.NewAgentReconcilerObject(reconcilerUC)
			if err != nil {
				return runtime, err
			}
			deploymentWorkflow, err := rolloutrestate.NewBulkDeploymentWorkflow(deploymentUC)
			if err != nil {
				return runtime, err
			}
			runtime.restate, err = orchestration.NewHost(cfg.Restate, logger, handler.Definition(), reconcilerObject.Definition(), deploymentWorkflow.Definition())
			if err != nil {
				return runtime, err
			}
			if err = runtime.restate.Start(ctx); err != nil {
				return runtime, err
			}
			resources.add("Restate", runtime.restate.Shutdown)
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
	if runtime.restate != nil {
		readinessChecks = append(readinessChecks, ReadinessCheck{Name: "restate", Check: func(context.Context) error {
			if !runtime.restate.IsListening() {
				return fmt.Errorf("restate listener unavailable")
			}
			return nil
		}})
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
