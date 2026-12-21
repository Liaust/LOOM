package loomdapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/agents"
	"loom.local/loom/internal/artifacts"
	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/bootstrap"
	"loom.local/loom/internal/box"
	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/cloudstorage"
	"loom.local/loom/internal/communication"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/db"
	"loom.local/loom/internal/dropzone"
	"loom.local/loom/internal/events"
	"loom.local/loom/internal/filetransfer"
	"loom.local/loom/internal/health"
	"loom.local/loom/internal/hermesschedules"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/idempotency"
	"loom.local/loom/internal/identity"
	"loom.local/loom/internal/inbox"
	"loom.local/loom/internal/jobs"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/logging"
	"loom.local/loom/internal/mainstorage"
	"loom.local/loom/internal/maintenance"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/minidashboard"
	"loom.local/loom/internal/modules"
	noderuntime "loom.local/loom/internal/nodeagent/runtime"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/notesworkspacesync"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/policy"
	"loom.local/loom/internal/projectactivation"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/projectstate"
	"loom.local/loom/internal/projectwatch"
	"loom.local/loom/internal/realtime"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/routing"
	"loom.local/loom/internal/scopes"
	"loom.local/loom/internal/scripts"
	"loom.local/loom/internal/search"
	"loom.local/loom/internal/serviceregistry"
	loomstatus "loom.local/loom/internal/status"
	"loom.local/loom/internal/storagearchive"
	"loom.local/loom/internal/storagecatalog"
	"loom.local/loom/internal/storagefidelity"
	"loom.local/loom/internal/storageretention"
	loomsync "loom.local/loom/internal/sync"
	"loom.local/loom/internal/version"
	mainwatchedroots "loom.local/loom/internal/watchedroots"
	"loom.local/loom/internal/workers"
	workerruntimes "loom.local/loom/internal/workers/runtimes"
	"loom.local/loom/internal/workspacefiles"
)

type options struct {
	config              config.Overrides
	healthReportSocket  string
	healthReportGID     int
	healthReportSources []string
}

type storageServiceRoots struct {
	Storage                 string
	CanonicalUserBackups    string
	UserBackups             string
	Archive                 string
	ArchiveRuntimeManifests string
}

func runtimeStorageRoots(cfg config.Config) storageServiceRoots {
	archive := filepath.Clean(strings.TrimSpace(cfg.ArchiveRoot))
	return storageServiceRoots{
		Storage:                 filepath.Clean(strings.TrimSpace(cfg.StorageRoot)),
		CanonicalUserBackups:    filepath.Clean(strings.TrimSpace(cfg.EffectiveCanonicalUserBackupsRoot())),
		UserBackups:             filepath.Clean(strings.TrimSpace(cfg.UserBackupsRoot)),
		Archive:                 archive,
		ArchiveRuntimeManifests: filepath.Join(archive, "runtime-manifests"),
	}
}

func workspaceArchiveRuntime(cfg config.Config, catalog storagecatalog.Service, credentialsDirectory string) (*storagearchive.WorkspaceMoveService, error) {
	if !cfg.WorkspaceArchiveEnabled {
		return nil, nil
	}
	provider, err := storagearchive.NewSystemdWorkspaceManifestKeyProvider(credentialsDirectory, cfg.WorkspaceArchiveManifestKeyID)
	if err != nil {
		return nil, err
	}
	key, err := provider.Lookup(context.Background(), cfg.WorkspaceArchiveManifestKeyID)
	if err != nil {
		return nil, err
	}
	for index := range key {
		key[index] = 0
	}
	return &storagearchive.WorkspaceMoveService{
		Roots: storagearchive.TrustedWorkspaceRoots{
			BoxRoot:     filepath.Clean(strings.TrimSpace(cfg.BoxPath)),
			StorageRoot: filepath.Clean(strings.TrimSpace(cfg.StorageRoot)),
		},
		Catalog:         catalog,
		Journal:         catalog,
		ManifestKeyID:   cfg.WorkspaceArchiveManifestKeyID,
		ManifestKey:     provider.Lookup,
		NamedPlacement:  true,
		CurrentLocation: catalog.ResolveCustodyLocation,
	}, nil
}

func projectArchiveQuiescenceRuntime(service routing.Service) storagearchive.ProjectRuntimeQuiescenceVerifier {
	return storagearchive.NewRoutedProjectRuntimeQuiescenceVerifier(service)
}

func NewRootCommand() *cobra.Command {
	opts := &options{}

	cmd := &cobra.Command{
		Use:          "loomd",
		Short:        "Run the LOOM daemon",
		SilenceUsage: true,
	}

	cmd.PersistentFlags().StringVar(&opts.config.ConfigFile, "config", "", "path to LOOM config file")
	cmd.PersistentFlags().StringVar(&opts.config.Env, "env", "", "LOOM environment name")
	cmd.PersistentFlags().StringVar(&opts.config.NodeID, "node-id", "", "LOOM node id")
	cmd.PersistentFlags().StringVar(&opts.config.NodeKind, "node-kind", "", "LOOM node kind")
	cmd.PersistentFlags().StringVar(&opts.config.NodeRole, "node-role", "", "LOOM node role")
	cmd.PersistentFlags().StringVar(&opts.config.RuntimeClass, "runtime-class", "", "LOOM runtime class")
	cmd.PersistentFlags().StringVar(&opts.config.DataDir, "data-dir", "", "LOOM data directory")
	cmd.PersistentFlags().StringVar(&opts.config.ObjectStore, "object-store", "", "LOOM object-store directory")
	cmd.PersistentFlags().StringVar(&opts.config.StorageRetention, "storage-retention-root", "", "LOOM storage retention root")
	cmd.PersistentFlags().StringVar(&opts.config.MainDocuments, "main-documents-root", "", "LOOM main Documents backing root")
	cmd.PersistentFlags().StringVar(&opts.config.BoxPath, "box-path", "", "LOOM Box path")
	cmd.PersistentFlags().StringVar(&opts.config.BoxProfile, "box-profile", "", "LOOM Box profile")
	cmd.PersistentFlags().StringVar(&opts.config.DBURL, "db-url", "", "PostgreSQL connection URL")
	cmd.PersistentFlags().StringVar(&opts.config.ProvenanceDBURL, "provenance-db-url", "", "retained Provenance database URL for recovery packages")
	cmd.PersistentFlags().StringVar(&opts.config.SocketPath, "socket", "", "Unix socket path")
	cmd.PersistentFlags().StringVar(&opts.config.HTTPListenAddr, "http-listen-addr", "", "optional private HTTP listen address")
	cmd.PersistentFlags().StringVar(&opts.config.ServiceAllowlist, "service-allowlist", "", "reviewed service allowlist for project archive safeguards")
	cmd.PersistentFlags().StringVar(&opts.config.LogLevel, "log-level", "", "log level: debug, info, warn, error")
	cmd.PersistentFlags().StringVar(&opts.config.MigrationsDir, "migrations-dir", "", "database migrations directory")
	cmd.PersistentFlags().StringVar(&opts.config.AutoMigrate, "auto-migrate", "", "apply migrations before serving: true or false")
	cmd.PersistentFlags().StringVar(&opts.config.BootstrapDev, "bootstrap-dev", "", "ensure deterministic development bootstrap records: true or false")
	cmd.PersistentFlags().StringVar(&opts.config.BootstrapMode, "bootstrap-mode", "", "bootstrap mode: none, dev, production")

	cmd.PersistentFlags().StringVar(&opts.healthReportSocket, "health-report-socket", "", "optional write-only Unix socket for service health")
	cmd.PersistentFlags().IntVar(&opts.healthReportGID, "health-report-gid", -1, "group of the write-only Health socket")
	cmd.PersistentFlags().StringSliceVar(&opts.healthReportSources, "health-report-source", nil, "trusted report peer as uid:service[:box_id]")

	cmd.AddCommand(newServeCommand(opts))
	cmd.AddCommand(newMigrateCommand(opts))
	cmd.AddCommand(newLegacySearchMaintenanceCommand(opts))
	cmd.AddCommand(newSearchPassagesCommand(opts))
	cmd.AddCommand(newProtectionCommand(opts))
	cmd.AddCommand(newVersionCommand())

	return cmd
}

func newServeCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Start the LOOM daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.config)
			if err != nil {
				return err
			}

			logger := logging.New(cfg.LogLevel, os.Stdout)
			logger.Info("starting loomd",
				slog.String("component", "loomd"),
				slog.String("service", "loomd"),
				slog.String("version", version.Current().Version),
				slog.String("env", cfg.Env),
				slog.String("node_id", cfg.NodeID),
				slog.String("node_kind", cfg.NodeKind),
				slog.String("node_role", cfg.NodeRole),
				slog.String("runtime_class", cfg.RuntimeClass),
				slog.String("socket_path", cfg.SocketPath),
				slog.String("http_listen_addr", cfg.HTTPListenAddr),
				slog.String("data_dir", cfg.DataDir),
				slog.String("object_store", cfg.ObjectStore),
				slog.String("deprecated_storage_export", cfg.StorageExport),
				slog.String("storage_retention", cfg.StorageRetention),
				slog.String("main_documents", cfg.MainDocumentsRoot()),
				slog.String("deprecated_main_documents", cfg.MainDocuments),
				slog.String("box_path", cfg.BoxPath),
				slog.String("box_profile", cfg.BoxProfile),
				slog.String("migrations_dir", cfg.MigrationsDir),
				slog.Bool("auto_migrate", cfg.AutoMigrate),
				slog.Bool("bootstrap_dev", cfg.BootstrapDev),
				slog.String("bootstrap_mode", cfg.BootstrapMode),
				slog.Bool("db_configured", cfg.DBURL != ""),
			)

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			if cfg.AutoMigrate {
				result, err := migrations.Up(ctx, cfg.DBURL, cfg.MigrationsDir)
				logger.Info("migration check",
					slog.String("component", "migrations"),
					slog.String("status", result.Status),
					slog.Int64("current_version", result.CurrentVersion),
					slog.Int64("latest_version", result.LatestVersion),
				)
				if err != nil {
					logger.Error("migrations failed",
						slog.String("component", "migrations"),
						slog.String("error", err.Error()),
					)
					return err
				}
			}

			sqlDB, knowledgeService, err := openCoreKnowledge(ctx, cfg)
			if err != nil {
				logger.Error("database connection failed",
					slog.String("component", "db"),
					slog.String("error", err.Error()),
				)
				return err
			}

			defer func() {
				if err := sqlDB.Close(); err != nil {
					logger.Error("database shutdown failed",
						slog.String("component", "db"),
						slog.String("error", err.Error()),
					)
				}
			}()

			rankedNotes, rankedAccess, err := openOptionalRankedNotesSearch(
				sqlDB, os.Getenv("LOOM_RANKED_NOTES_SEARCH_DSN"), os.Getenv("LOOM_KNOWLEDGE_GRANTS_FILE"),
			)
			if err != nil {
				logger.Error("ranked Notes search disabled: invalid local reader or missing profile grants")
			}
			if rankedNotes != nil {
				defer rankedNotes.Close()
			}

			bootstrapService := bootstrap.NewService(sqlDB)
			switch cfg.BootstrapMode {
			case "production":
				status, err := bootstrapService.EnsureProductionBootstrap(ctx, productionBootstrapInputFromConfig(cfg))
				if err != nil {
					logger.Error("production bootstrap failed",
						slog.String("component", "bootstrap"),
						slog.String("error", err.Error()),
					)
					return err
				}
				logger.Info("production bootstrap check",
					slog.String("component", "bootstrap"),
					slog.Bool("ready", status.Ready),
					slog.Bool("created", status.Created),
					slog.Int("bootstrap_event_count", status.BootstrapEventCount),
				)
				if !status.Ready {
					return fmt.Errorf("production bootstrap incomplete: missing %v", status.Missing)
				}
			case "dev":
				status, err := bootstrapService.EnsureDevBootstrap(ctx)
				if err != nil {
					logger.Error("bootstrap failed",
						slog.String("component", "bootstrap"),
						slog.String("error", err.Error()),
					)
					return err
				}
				logger.Info("bootstrap check",
					slog.String("component", "bootstrap"),
					slog.Bool("ready", status.Ready),
					slog.Bool("created", status.Created),
					slog.Int("bootstrap_event_count", status.BootstrapEventCount),
				)
				if !status.Ready {
					return fmt.Errorf("bootstrap incomplete: missing %v", status.Missing)
				}
			default:
				if cfg.BootstrapDev {
					status, err := bootstrapService.EnsureDevBootstrap(ctx)
					if err != nil {
						logger.Error("bootstrap failed",
							slog.String("component", "bootstrap"),
							slog.String("error", err.Error()),
						)
						return err
					}
					logger.Info("bootstrap check",
						slog.String("component", "bootstrap"),
						slog.Bool("ready", status.Ready),
						slog.Bool("created", status.Created),
						slog.Int("bootstrap_event_count", status.BootstrapEventCount),
					)
					if !status.Ready {
						return fmt.Errorf("bootstrap incomplete: missing %v", status.Missing)
					}
				}
			}

			healthService := health.NewService(cfg, version.Current())
			store := objectstore.New(cfg.ObjectStore)
			objectService := objects.NewService(sqlDB, store)
			searchService := search.NewService(sqlDB, store, knowledge.CurrentFileBodyDocumentSQL())
			storageCatalogService := storagecatalog.NewService(sqlDB)
			workspaceArchiveService, workspaceArchiveErr := workspaceArchiveRuntime(cfg, storageCatalogService, os.Getenv("CREDENTIALS_DIRECTORY"))
			if workspaceArchiveErr != nil {
				logger.Warn("workspace archive runtime is not ready",
					slog.String("component", "workspace_archive"),
					slog.String("reason", "manifest credential unavailable or invalid"),
				)
			}
			var workspaceArchiveLifecycle httpapi.WorkspaceArchiveLifecycleService
			var projectWorkspaceMove storagearchive.ProjectWorkspaceArchivePlanner
			if workspaceArchiveService != nil {
				workspaceArchiveLifecycle = workspaceArchiveService
				projectWorkspaceMove = workspaceArchiveService
			}
			storageFidelityService := storagefidelity.NewBackfillService(storageCatalogService)
			storageRoots := runtimeStorageRoots(cfg)
			fileTransferService := filetransfer.NewServiceWithRoots(filetransfer.NewStore(sqlDB), storageCatalogService, cfg.DataDir, storageRoots.Storage, storageRoots.CanonicalUserBackups, storageRoots.UserBackups, cfg.NodeID)
			storageRetentionService := storageretention.NewService(storageCatalogService)
			if load, err := cloudstorage.LoadConfig(cloudstorage.DefaultConfigPath); err == nil && load.Config.Enabled {
				storageRetentionService.MainDocumentCloudCoverage = func(ctx context.Context) (storagecatalog.MainDocumentCloudBackup, error) {
					return cloudstorage.LatestVerifiedRetentionCoverage(ctx, load.Config)
				}
			}
			storageArchiveService := storagearchive.NewService(storageCatalogService, storageRoots.Archive)
			storageArchiveService.SafeToDelete = storageRetentionService
			projectRuntimeArchiveRoot := storageRoots.ArchiveRuntimeManifests
			mainDocumentsRoot := cfg.MainDocumentsRoot()
			mainStorageService := mainstorage.NewService(storageCatalogService, mainstorage.Config{
				BackingRoot:   mainDocumentsRoot,
				LegacyRoot:    cfg.MainDocuments,
				RetentionRoot: cfg.StorageRetention,
				NodeKey:       cfg.NodeID,
			})
			scriptService := scripts.NewService(sqlDB)
			artifactService := artifacts.NewService(sqlDB, objectService, searchService)
			jobService := jobs.NewService(sqlDB, scriptService, objectService, artifactService)
			nodeService := nodes.NewService(sqlDB)
			activityState := configureActivity(ctx, nodeService.ResolveNodeRef, cfg.NodeID, os.Getenv(activityStateDirectoryEnv), jobService, logger)
			defer activityState.close()
			capabilityService := capabilities.NewService(sqlDB)
			eventService := events.NewService(sqlDB)
			var boxes *boxregistry.Catalog
			if cfg.BoxesFile != "" {
				catalog, catalogErr := cfg.BoxCatalog()
				if catalogErr != nil {
					return fmt.Errorf("load workspace Boxes: %w", catalogErr)
				}
				boxes = &catalog
			}
			projectService := projects.NewService(sqlDB)
			primaryWorkspaceRoots := storagearchive.TrustedWorkspaceRoots{Primary: true, BoxRoot: cfg.BoxPath, StorageRoot: cfg.StorageRoot}
			if boxes != nil {
				projectService = projectService.WithBoxCatalog(*boxes)
				primaryWorkspaceRoots, err = storagearchive.WorkspaceRootsForBox(*boxes, "box")
				if err != nil {
					return fmt.Errorf("bind primary workspace lifecycle: %w", err)
				}
				if workspaceArchiveService != nil {
					workspaceArchiveService.Roots = primaryWorkspaceRoots
				}
			}
			wireWorkspaceActiveLocation(sqlDB, primaryWorkspaceRoots, workspaceArchiveService)
			policyService := policy.NewService(sqlDB)
			maintenanceService := maintenance.NewService(sqlDB)
			maintenanceService.NativeProtection = nativeProtectionEnabled(cfg)
			maintenanceService.MigrationStatus = func(ctx context.Context) migrations.Result {
				return migrations.Status(ctx, cfg.DBURL, cfg.MigrationsDir)
			}
			maintenanceService.RecoveryDataDir = cfg.DataDir
			statusService := loomstatus.NewService(sqlDB, healthService)
			routingService := routing.NewService(sqlDB)
			localNode, localNodeErr := nodeService.GetNode(ctx, cfg.NodeID)
			healthNodeID := cfg.NodeID
			if localNodeErr == nil {
				healthNodeID = localNode.NodeID
			}
			serviceReports := health.NewServiceReports(sqlDB, healthNodeID)
			notifyProtectionHealth, stopProtectionHealth := protectionHealthPublisher(ctx, maintenanceService, serviceReports, logger)
			defer stopProtectionHealth()
			maintenanceService.ProtectionCompleted = notifyProtectionHealth
			maintenanceService.ProtectionCompleted(maintenance.OperationKindMainBackup)
			maintenanceService.ProtectionCompleted(maintenance.OperationKindCloudSnapshotUpload)
			if localNodeErr == nil {
				routingService.RemoteDispatchQueued = func(target string) {
					if target == localNode.NodeID {
						if err := noderuntime.NewStore(filepath.Join(cfg.DataDir, "node-agent")).RequestPoll(); err != nil {
							logger.Warn("local dispatch wake unavailable; periodic delivery remains enabled")
						}
					}
				}
			}
			automationService := automation.NewService(sqlDB)
			communicationService := communication.NewService(sqlDB)
			syncService := loomsync.NewServiceWithPrivateBackupRoot(sqlDB, storageRoots.UserBackups)
			watchedRootsService := mainwatchedroots.NewServiceWithBackupRoot(sqlDB, storageRoots.UserBackups)
			boxService := box.NewService(sqlDB)
			mainBoxResolved, err := box.Resolve(box.ResolveInput{
				ConfiguredPath:   cfg.BoxPath,
				RuntimeStateRoot: cfg.BoxStateRoot,
				ConfigProfile:    cfg.BoxProfile,
				NodeID:           cfg.NodeID,
				NodeRole:         cfg.NodeRole,
			})
			if err != nil {
				return err
			}
			mainBoxRuntimeState, err := box.ResolveRuntimeState(mainBoxResolved)
			if err != nil {
				return err
			}
			if cfg.NodeRole == "main" {
				if err := storagearchive.PrepareRetainedRoots(cfg.StorageRoot); err != nil {
					return fmt.Errorf("prepare named retained roots: %w", err)
				}
			}
			dropzoneService := dropzone.NewInspectionService(mainBoxResolved.RootPath, mainBoxRuntimeState.ReadRoot)
			realtimeService := realtime.NewService(sqlDB)
			agentsService := agents.NewService(sqlDB)
			moduleService := modules.NewServiceWithDataDir(sqlDB, cfg.DataDir)
			projectActivationService := projectactivation.NewService(projectactivation.Deps{
				Applications: serviceregistry.ApplicationHelperClient{SocketPath: serviceregistry.ApplicationSocketPath},
				Projects:     projectService,
				Capabilities: capabilityService,
				Automation:   automationService,
				Modules:      moduleService,
				Allowlists:   serviceregistry.FileAllowlistResolver{Path: cfg.ServiceAllowlist},
			})
			projectArchiveService := storagearchive.NewProjectRuntimeService(storagearchive.ProjectRuntimeDeps{
				PauseNativeSchedules: projectHermesArchivePause(func() (config.Config, error) { return config.Load(opts.config) }),
				Projects:             projectService,
				RepositoryState:      projectService,
				Activation:           projectActivationService,
				StorageArchive:       storageArchiveService,
				WorkspaceMove:        projectWorkspaceMove,
				RuntimeQuiescence:    projectArchiveQuiescenceRuntime(routingService),
				WorkspaceRoots:       primaryWorkspaceRoots,
				RuntimeManifestRoot:  projectRuntimeArchiveRoot,
				Now:                  func() time.Time { return time.Now().UTC() },
			})
			projectWatchService := projectwatch.NewService(projectwatch.Deps{
				Projects:     projectService,
				Nodes:        nodes.NewService(sqlDB),
				WatchedRoots: watchedRootsService,
				Sync:         syncService,
			})
			protection := mainProtection(cfg, sqlDB, maintenanceService, healthService, logger)
			cloudRuntime := protection.Upload
			nativeProtection := maintenanceService.NativeProtection
			var workerRegistry *workers.Registry
			if !nativeProtection {
				workerRegistry = workers.NewRegistry()
				if err := workerRegistry.Register(protection.Backup); err != nil {
					return err
				}
				if err := workerRegistry.Register(cloudRuntime); err != nil {
					return err
				}
			}
			integrity := workerruntimes.NewObjectStoreIntegrityRuntime(sqlDB, maintenanceService, cfg.ObjectStore)
			sweeper := workerruntimes.NewJobSweeperRuntime(jobService)
			// Keep the low-frequency projection reader's large prepared plans on
			// one stable connection instead of churning with general worker traffic.
			projectionDB, err := db.OpenSQL(ctx, cfg.DBURL)
			if err != nil {
				return err
			}
			defer projectionDB.Close()
			projectionDB.SetMaxOpenConns(1)
			projectionDB.SetMaxIdleConns(1)
			projectionDB.SetConnMaxLifetime(0)
			var visionRuntime knowledge.VisionRuntime
			if cfg.VisionEnabled {
				visionRuntime = knowledge.OllamaVisionRuntime{Endpoint: cfg.VisionOllamaURL, Model: cfg.VisionModel}
			}
			embeddingRuntime, err := knowledge.NewOllamaEmbeddingRuntime(knowledge.OllamaEmbeddingOptions{
				Endpoint: cfg.EmbeddingOllamaURL,
				Model:    cfg.EmbeddingModel,
			})
			if err != nil {
				return err
			}
			var notesWorkspace *notesworkspacesync.Runtime
			if cfg.NotesWorkspaceConfig != "" {
				workspaceConfig, err := notesworkspacesync.LoadRuntimeConfig(cfg.NotesWorkspaceConfig)
				if err != nil {
					return err
				}
				notesWorkspace = &notesworkspacesync.Runtime{Config: workspaceConfig, DB: sqlDB, Knowledge: knowledgeService, NodeKey: cfg.NodeID, Lifetime: ctx}
				if workspaceArchiveService != nil {
					notesWorkspace.Archives = &knowledge.WorkspaceArchiveSourceReader{Knowledge: knowledgeService, Workspace: *workspaceArchiveService, NodeKey: cfg.NodeID}
				}
			}
			manualNotes := notesMaintenance{
				db: sqlDB, logger: logger,
				admission:  workerruntimes.NewKnowledgeIndexerRuntime(knowledgeService).WithArchiveService(workspaceArchiveService, cfg.NodeID),
				heavy:      workerruntimes.NewKnowledgeHeavyRuntimeWithRuntimes(knowledgeService, visionRuntime, embeddingRuntime),
				embedder:   workerruntimes.NewKnowledgeEmbedderRuntime(knowledgeService, embeddingRuntime),
				roots:      workerruntimes.NewKnowledgeRootsRuntime(knowledgeService),
				projection: newNotesProjection(cfg, knowledgeService, knowledge.NewStore(projectionDB)),
				workspace:  workerruntimes.NotesWorkspaceRuntime{Runtime: notesWorkspace},
			}
			projectDeclarations := newProjectDeclarationService(sqlDB, func() (config.Config, error) { return config.Load(opts.config) })
			workerService := workers.NewService(sqlDB, workerRegistry, logger)
			workerWakes := &workers.QueueWakes{}
			var workerSeedReq requestctx.Context
			if workerRegistry != nil {
				workerSeedReq, err = requestctx.ResolveBootstrap(ctx, sqlDB, "corr_bootstrap_workers")
				if err != nil {
					return err
				}
				if _, err := workerService.SeedBuiltins(ctx, workerSeedReq, ""); err != nil {
					return err
				}
				workerWakes = workers.NewQueueWakes()
			}
			workerWakes.NodeDeliveryQueued = routingService.RemoteDispatchQueued
			if notesWorkspace != nil {
				workerWakes.NotesWorkspaceQueued = notesWorkspace.InvalidateEnrollment
				workerWakes.NotesDependencyChanged = notesWorkspace.DependencyChanged
				if err := notesWorkspace.WatchRecovery(ctx); err != nil {
					return err
				}
				notesWorkspace.OpenSourceWatch = func(scope notesworkspacesync.InventoryScope, persist func(context.Context, string) error) (notesworkspacesync.SourceWatch, error) {
					return notesworkspacesync.StartSharedSourceWatch(ctx, filepath.Join(cfg.DataDir, "node-agent"), scope, persist)
				}
				notesWorkspace.SourceRepairInterval = func(scope notesworkspacesync.InventoryScope) time.Duration {
					return notesworkspacesync.SharedSourceRepairInterval(filepath.Join(cfg.DataDir, "node-agent"), scope)
				}
				defer notesWorkspace.CloseSourceWatches()
			}
			miniDashboardService := minidashboard.DomainService{
				Node: minidashboard.NodeIdentity{Key: cfg.NodeID, Label: "MAIN"},
				Deps: minidashboard.DomainDependencies{
					Runtime: func(ctx context.Context) (minidashboard.RuntimeState, error) {
						return minidashboard.RuntimeStatus(ctx, maintenanceService, workerService, jobService, time.Now().UTC())
					},
					Protection: func(ctx context.Context) (minidashboard.ProtectionSnapshot, error) {
						return minidashboard.ProtectionStatus(ctx, maintenanceService, time.Now().UTC())
					},
					Network: func(ctx context.Context) (minidashboard.NetworkState, error) {
						return minidashboard.NetworkStatus(ctx, nodeService, communicationService, cloudstorage.DefaultConfigPath, time.Now().UTC())
					},
					Activity: func(ctx context.Context) (minidashboard.ActivityState, error) {
						if nativeProtection {
							return minidashboard.ProtectionActivity(ctx, maintenanceService, time.Now().UTC())
						}
						return minidashboard.ActivityStatus(ctx, workerService, time.Now().UTC())
					},
				},
			}
			hermesSchedules, err := runtimeHermesSchedules(cfg)
			if err != nil {
				return err
			}
			originalFiles := &workspacefiles.Service{ApplicationProjectBoxes: projectService.ApplicationProjectBoxes}
			var filingStorage workspacefiles.Root
			if localNodeErr == nil {
				filingStorage = configureStorageFiling(cfg, boxes, os.Getenv(storageWritableEnv), originalFiles)
			}
			if path, configured := os.LookupEnv("LOOM_APPLICATION_VIEWS_FILE"); configured {
				// Never fall back to a different reader on a broken host binding.
				raw, err := os.ReadFile(path)
				if err == nil && localNodeErr == nil {
					var views *serviceregistry.NativeApplicationBrowse
					// The configured name may be a node key. Ownership is pinned to its durable ID.
					views, err = serviceregistry.DecodeNativeApplicationBrowse(raw, localNode.NodeID, cfg.ApplicationDataBackupRoot)
					if err == nil {
						originalFiles.Applications = views
					}
				}
				if localNodeErr != nil {
					logger.Error("application files disabled: local node not found")
				} else if err != nil {
					logger.Error("application files disabled: invalid host views")
				}
			} else {
				originalFiles.Applications = serviceregistry.ApplicationHelperClient{SocketPath: serviceregistry.ApplicationSocketPath}
			}
			if boxes != nil {
				for _, b := range boxes.Boxes {
					if b.Available && b.RootRef != "" {
						originalFiles.Roots = append(originalFiles.Roots, workspacefiles.Root{Ref: b.RootRef, BoxID: b.ID, BoxKey: b.Key, Label: b.Label, Node: b.Node, SourceKind: "box", SourcePath: b.RootPath, Writable: true, Verification: "not_checked"})
					}
				}
			}
			for _, root := range []workspacefiles.Root{
				{Ref: "box", Label: "Workspace", Node: cfg.NodeID, SourcePath: mainBoxResolved.RootPath, Verification: "not_checked"},
				{Ref: "storage", Label: "Storage", Node: cfg.NodeID, SourcePath: cfg.StorageRoot, BoxID: filingStorage.BoxID, BoxKey: filingStorage.BoxKey, SourceKind: filingStorage.SourceKind, Writable: filingStorage.Writable, ReadOnly: !filingStorage.Writable, Verification: "not_checked"},
				// Retain the old reference for already-open previews and offline pins.
				{Ref: "archive", Label: "Storage / Archive", Node: cfg.NodeID, SourcePath: cfg.ArchiveRoot, ReadOnly: true, Verification: "not_checked"},
			} {
				if root.Ref == "box" && boxes != nil {
					continue
				}
				if filepath.IsAbs(root.SourcePath) {
					originalFiles.Roots = append(originalFiles.Roots, root)
				}
			}
			defer originalFiles.Close()
			workspaceHost := minidashboard.NewHostCollector(cfg.StorageRoot)
			retainedStorageReady := func(ctx context.Context, target string) error {
				backupConfig, cloudConfig := protection.Backup.DefaultConfig(), cloudRuntime.DefaultConfig()
				if !nativeProtection {
					backup, err := workerService.InspectWorker(ctx, "main.main_backup")
					if err != nil {
						return err
					}
					cloud, err := workerService.InspectWorker(ctx, "main.cloud_snapshot_upload")
					if err != nil {
						return err
					}
					backupConfig, cloudConfig = backup.Instance.ConfigJSON, cloud.Instance.ConfigJSON
				}
				var settings struct {
					Producer string `json:"producer_mode"`
				}
				if json.Unmarshal(backupConfig, &settings) != nil || settings.Producer != "recovery_packages_v1" {
					return fmt.Errorf("current operational-package backup owner required")
				}
				return cloudRuntime.RetainedStorageReady(ctx, cloudConfig, target)
			}
			retainedRelocations := &storagearchive.RetainedRelocationService{Roots: storagearchive.TrustedWorkspaceRoots{BoxRoot: mainBoxResolved.RootPath, StorageRoot: cfg.StorageRoot}, Catalog: storageCatalogService}
			retainedRelocations.Prove = func(ctx context.Context, ref storagearchive.WorkspacePathRef, bound string, inventory storagearchive.NoFollowInventory) (storagearchive.RetainedCustodyProof, error) {
				return retainedRelocations.ProveSupported(ctx, workspaceArchiveService, ref, bound, inventory)
			}
			retainedRelocations.ReadersReady = func(ctx context.Context, plan storagearchive.RetainedRelocationPlan) error {
				if cfg.NodeRole != "main" {
					return fmt.Errorf("retained relocation is owned by Main")
				}
				if !strings.HasPrefix(plan.CustodyID, "legacy-import:") && !strings.HasPrefix(plan.CustodyID, "lane:") && !(strings.HasPrefix(plan.CustodyID, "workspace:") && workspaceArchiveService != nil && workspaceArchiveService.NamedPlacement) {
					return fmt.Errorf("this custody kind still requires its compatible restore/member reader")
				}
				return retainedStorageReady(ctx, plan.Destination.AbsolutePath)
			}
			workspacePaths := workspacePathRuntime(sqlDB, originalFiles, primaryWorkspaceRoots, cfg.NodeID, projectService, storageCatalogService, workspaceArchiveService)
			if workspacePaths != nil {
				workspacePaths.ReadersReady = func(ctx context.Context, plan storagearchive.WorkspacePathPlan) error {
					if plan.Kind == "relocate_project" {
						return nil
					}
					return retainedStorageReady(ctx, plan.Move.Destination.AbsolutePath)
				}
			}
			boxWorkspacePaths := map[string]*storagearchive.WorkspacePathService{}
			boxWorkspaceArchives := map[string]httpapi.WorkspaceArchiveLifecycleService{}
			boxProjectArchives := map[string]storagearchive.ProjectRuntimeService{}
			if boxes != nil && workspaceArchiveService != nil {
				additionalRoots := additionalBoxArchiveRoots(*boxes, func(binding boxregistry.Box, err error) {
					logger.Warn("additional Box archive lifecycle unavailable", "box_id", binding.ID, "error", err)
				})
				for _, binding := range boxes.Boxes {
					if !binding.Available || binding.ID == "" {
						continue
					}
					if binding.Primary {
						boxWorkspacePaths[binding.ID] = workspacePaths
						boxWorkspaceArchives[binding.ID] = workspaceArchiveService
						boxProjectArchives[binding.ID] = projectArchiveService
						continue
					}
					boundRoots, available := additionalRoots[binding.ID]
					if !available {
						continue
					}
					boundArchive := *workspaceArchiveService
					boundArchive.Roots = boundRoots
					wireWorkspaceActiveLocation(sqlDB, boundRoots, &boundArchive)
					boundPaths := workspacePathRuntime(sqlDB, originalFiles, boundRoots, cfg.NodeID, projectService, storageCatalogService, &boundArchive)
					if boundPaths != nil && workspacePaths != nil {
						boundPaths.ReadersReady = workspacePaths.ReadersReady
					}
					boundProjects := projectArchiveService
					boundProjects.WorkspaceMove = &boundArchive
					boundProjects.WorkspaceRoots = boundRoots
					boundProjects.RuntimeManifestRoot = filepath.Join(projectRuntimeArchiveRoot, "boxes", binding.ID)
					boxWorkspacePaths[binding.ID] = boundPaths
					boxWorkspaceArchives[binding.ID] = &boundArchive
					boxProjectArchives[binding.ID] = boundProjects
				}
			}
			developmentInspector := projectContextDevelopmentInspector{
				HomeBoxID: func(ctx context.Context, id string) (string, error) {
					return projectContextHomeBoxID(ctx, projectService, id)
				},
				PrimaryArchive: projectArchiveService,
			}
			if boxes != nil {
				developmentInspector.ArchiveForBox = func(_ context.Context, id string) (storagearchive.ProjectRuntimeService, error) {
					if _, err := boxes.Get(id); err != nil {
						return storagearchive.ProjectRuntimeService{}, err
					}
					owner, ok := boxProjectArchives[id]
					if !ok {
						return storagearchive.ProjectRuntimeService{}, fmt.Errorf("archive Box owner is unavailable")
					}
					return owner, nil
				}
			}
			go workerWakes.Listen(ctx, cfg.DBURL, logger)
			if workerRegistry != nil {
				workerSupervisor := workers.NewSupervisor(workerService, logger)
				workerSupervisor.Wakes = workerWakes
				go workerSupervisor.Run(ctx, workerSeedReq)
			}
			if cfg.NodeRole == "main" {
				startExpiry(ctx, sqlDB, policyService, realtimeService, logger)
				go mainStorageService.Watch(ctx, logger, func(ctx context.Context) (bool, error) {
					return legacyIntervalReady(ctx, sqlDB, "main.main_documents_import")
				})
			}
			workspaceSystemDisk := minidashboard.NewHostCollector(cfg.DataDir)
			workspaceHostConfig := minidashboard.DefaultConfig()
			workspaceHostConfig.HostStaleAfter = 30 * time.Second
			var workspaceHostMu sync.Mutex
			var lastWorkspaceHost minidashboard.HostSnapshot
			var lastWorkspaceDisk minidashboard.Metric
			services := httpapi.Services{
				RankedNotesAccess:    rankedAccess,
				RankedNotesReader:    rankedNotes,
				DB:                   sqlDB,
				Health:               healthService,
				ServiceHealth:        serviceReports,
				Status:               statusService,
				Bootstrap:            bootstrapService,
				Box:                  boxService,
				Dropzone:             dropzoneService,
				FileTransfer:         fileTransferService,
				Files:                originalFiles,
				Boxes:                boxes,
				RetainedRelocations:  retainedRelocations,
				WorkspacePaths:       workspacePaths,
				BoxWorkspacePaths:    boxWorkspacePaths,
				BoxWorkspaceArchives: boxWorkspaceArchives,
				BoxProjectArchives:   boxProjectArchives,
				WorkspaceHostHistory: readHostHistory,
				WorkspaceHost: func(ctx context.Context) (minidashboard.HostSnapshot, minidashboard.Metric, error) {
					workspaceHostMu.Lock()
					defer workspaceHostMu.Unlock()
					if err := ctx.Err(); err != nil {
						return minidashboard.HostSnapshot{}, minidashboard.Metric{}, err
					}
					// On-demand, shared sampling; a cold CPU delta is unavailable until the next real sample.
					if lastWorkspaceHost.GeneratedAt.IsZero() || time.Since(lastWorkspaceHost.GeneratedAt) >= time.Second {
						lastWorkspaceHost = workspaceHost.Collect(workspaceHostConfig)
						lastWorkspaceDisk = workspaceSystemDisk.StorageMetric(workspaceHostConfig)
					}
					return lastWorkspaceHost, lastWorkspaceDisk, nil
				},
				Idempotency: idempotency.NewService(sqlDB),
				Identity:    identity.NewService(sqlDB),
				Nodes:       nodeService,
				Scopes:      scopes.NewService(sqlDB),
				Events:      eventService,
				Projects:    projectService,
				ProjectRepos: httpapi.ProjectRepositoryServices{State: projectstate.Service{
					Reader: projectService, LocalNode: cfg.NodeID, ProjectDevelopment: developmentInspector,
				}},
				ProjectActivation:     projectActivationService,
				ProjectWatch:          projectWatchService,
				ProjectArchive:        projectArchiveService,
				NotesRecovery:         notesWorkspace.RecoveryInventory,
				NotesRecoveryPrepare:  notesWorkspace.PrepareRecoveryInventory,
				Objects:               objectService,
				Search:                searchService,
				NotesFileSourceReader: notesworkspace.FileReader{NodeKey: cfg.NodeID},
				StorageArchive:        storageArchiveService,

				WorkspaceArchive:           workspaceArchiveLifecycle,
				WorkspaceArchiveAuthorizer: httpapi.NewPolicyWorkspaceArchiveAuthorizer(policyService),
				WorkspaceArchiveRequestResolver: func(ctx context.Context, correlationID string) (requestctx.Context, error) {
					return requestctx.ResolveBootstrap(ctx, sqlDB, correlationID)
				},

				StorageCatalog:   storageCatalogService,
				StorageFidelity:  storageFidelityService,
				StorageRetention: storageRetentionService,
				MainStorage:      mainStorageService,
				Scripts:          scriptService,
				Jobs:             jobService,

				Activity:               activityState.reader,
				ActivityHostNodeID:     activityState.nodeID,
				ActivityJobOnly:        activityState.jobOnly,
				ActivityRecorderStatus: activityState.recorderStatus,
				WorkspaceOverviewBytes: activityState.collector.OverviewRecorder(),

				Maintenance:     maintenanceService,
				MiniDashboard:   miniDashboardService,
				Artifacts:       artifactService,
				Automation:      automationService,
				HermesSchedules: hermesSchedules,
				Capabilities:    capabilityService,
				Policy:          policyService,
				Routing:         routingService,
				Communication:   communicationService,
				Sync:            syncService,
				WatchedRoots:    watchedRootsService,
				Realtime:        realtimeService,
				Agents:          agentsService,
				Modules:         moduleService,
				Workers:         workerService,
				RunTextIndex: func(ctx context.Context, req requestctx.Context, config json.RawMessage) (workers.RunOnceResult, error) {
					release, err := lockOwnerOperation(ctx, sqlDB, "main.indexer_text")
					if err != nil {
						return workers.RunOnceResult{}, err
					}
					defer release()
					return workerruntimes.NewIndexerTextRuntime(searchService).RunManual(ctx, req, config)
				},
				NotesMaintenance: manualNotes,
				RunIntegrityScan: func(ctx context.Context, req requestctx.Context, metadata json.RawMessage) (workers.RunOnceResult, error) {
					return manualMaintenance(ctx, sqlDB, req, "main.object_store_integrity_sample", integrity.DefaultConfig(), metadata, integrity.RunOnce)
				},
				RunJobSweep: func(ctx context.Context, req requestctx.Context) (workers.RunOnceResult, error) {
					return manualMaintenance(ctx, sqlDB, req, "main.job_sweeper", sweeper.DefaultConfig(), nil, sweeper.RunOnce)
				},
				EmbeddingRuntime: embeddingRuntime,
				RuntimeConfig:    cfg,

				ProjectDeclaration: projectDeclarations,
			}
			if nativeProtection {
				services.Protection = protection
			}
			if notesWorkspace != nil {
				services.NotesWorkspaceReplica = notesWorkspace.Config.Replica
			}
			if cfg.NodeRole == "main" {
				services.Boards = boards.Service{DB: sqlDB}
				services.Inbox = inbox.Store{DB: sqlDB}
				workUID := func(key string) *uint32 {
					raw := os.Getenv(key)
					if raw == "" {
						return nil
					}
					uid, err := strconv.ParseUint(raw, 10, 32)
					if err != nil {
						logger.Error("Invalid work UID", "setting", key)
						return nil
					}
					value := uint32(uid)
					return &value
				}
				services.WorkOperatorUID = workUID("LOOM_WORK_OPERATOR_UID")
				services.WorkAgentsUID = workUID("LOOM_WORK_AGENTS_UID")
				operator, agents := services.WorkOperatorUID, services.WorkAgentsUID
				if operator != nil && agents != nil && *operator == *agents {
					logger.Error("Work device administration requires a dedicated operator UID")
				}
			}
			server := httpapi.NewServer(services, logger)

			stopHealthIntake := startHealthIntake(ctx, opts, cfg, boxes, serviceReports, logger)
			defer stopHealthIntake()
			if err := serveConfiguredListeners(ctx, cfg, server.Handler(), logger); err != nil {
				logger.Error("loomd stopped with error",
					slog.String("component", "loomd"),
					slog.String("error", err.Error()),
				)
				return err
			}

			logger.Info("loomd stopped",
				slog.String("component", "loomd"),
			)
			return nil
		},
	}
}

func productionBootstrapInputFromConfig(cfg config.Config) bootstrap.ProductionInput {
	input := bootstrap.DefaultProductionInput()
	if strings.TrimSpace(cfg.NodeID) != "" && cfg.NodeID != config.DefaultNodeID {
		input.NodeKey = strings.TrimSpace(cfg.NodeID)
		input.DisplayName = input.NodeKey
		input.NodeScopeKey = ""
		input.NodeScopeSlug = ""
		input.NodeScopeName = ""
	}
	input.NodeKind = cfg.NodeKind
	input.NodeRole = cfg.NodeRole
	input.RuntimeClass = cfg.RuntimeClass
	input.Metadata = map[string]any{
		"environment":               cfg.Env,
		"box_path":                  cfg.BoxPath,
		"box_profile":               cfg.BoxProfile,
		"deprecated_storage_export": cfg.StorageExport,
		"storage_retention":         cfg.StorageRetention,
		"main_documents":            cfg.MainDocumentsRoot(),
		"deprecated_main_documents": cfg.MainDocuments,
	}
	return bootstrap.NormalizeProductionInput(input)
}

func serveConfiguredListeners(ctx context.Context, cfg config.Config, handler http.Handler, logger *slog.Logger) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	listenerCount := 1
	errCh := make(chan error, 2)

	go func() {
		errCh <- httpapi.ServeUnix(runCtx, cfg.SocketPath, handler, logger)
	}()

	if cfg.HTTPListenAddr != "" {
		listenerCount++
		go func() {
			errCh <- httpapi.ServeTCP(runCtx, cfg.HTTPListenAddr, handler, logger)
		}()
	}

	remaining := listenerCount
	for remaining > 0 {
		select {
		case err := <-errCh:
			remaining--
			if err != nil {
				cancel()
				for remaining > 0 {
					<-errCh
					remaining--
				}
				return err
			}
		case <-ctx.Done():
			cancel()
			var err error
			for remaining > 0 {
				if shutdownErr := <-errCh; shutdownErr != nil && err == nil {
					err = shutdownErr
				}
				remaining--
			}
			return err
		}
	}
	return nil
}

func newMigrateCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Manage LOOM database migrations",
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show migration status",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.config)
			if err != nil {
				return err
			}

			result := migrations.Status(cmd.Context(), cfg.DBURL, cfg.MigrationsDir)
			fmt.Fprintf(
				cmd.OutOrStdout(),
				"migrations: %s current=%d latest=%d pending=%d dir=%s\n",
				result.Status,
				result.CurrentVersion,
				result.LatestVersion,
				result.Pending,
				result.Directory,
			)
			if result.Error != "" {
				return errors.New(result.Error)
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "up",
		Short: "Apply all pending migrations",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.config)
			if err != nil {
				return err
			}

			result, err := migrations.Up(cmd.Context(), cfg.DBURL, cfg.MigrationsDir)
			fmt.Fprintf(
				cmd.OutOrStdout(),
				"migrations: %s current=%d latest=%d pending=%d dir=%s\n",
				result.Status,
				result.CurrentVersion,
				result.LatestVersion,
				result.Pending,
				result.Directory,
			)
			return err
		},
	})

	return cmd
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print daemon version",
		Run: func(cmd *cobra.Command, args []string) {
			info := version.Current()
			if info.Commit != "" || info.BuildDate != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "loomd %s commit=%s build_date=%s\n", info.Version, info.Commit, info.BuildDate)
				return
			}
			fmt.Fprintf(cmd.OutOrStdout(), "loomd %s\n", info.Version)
		},
	}
}

// runtimeHermesSchedules binds only configured source identity. Construction has
// no filesystem side effects; missing/inaccessible stores remain unavailable at
// observation time and never impede daemon startup or provision a native profile.
func runtimeHermesSchedules(cfg config.Config) (*hermesschedules.Observer, error) {
	source, err := cfg.HermesScheduleSource()
	if err != nil {
		return nil, err
	}
	if source.Profile == "" {
		return nil, nil
	}
	// Never fall back to reading the private home in loomd. An absent helper is
	// unavailable until the trusted installed binding is supplied.
	return &hermesschedules.Observer{Source: source, ReadSanitized: hermesschedules.HelperReader(cfg.HermesSchedulesSocket)}, nil
}
