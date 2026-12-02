package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/h3nr1-d14z/hybridgrid/internal/artifacts"
	"github.com/h3nr1-d14z/hybridgrid/internal/blobcache"
	"github.com/h3nr1-d14z/hybridgrid/internal/config"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/opshttp"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
	coordserver "github.com/h3nr1-d14z/hybridgrid/internal/coordinator/server"
	coordstore "github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/webhook"
	"github.com/h3nr1-d14z/hybridgrid/internal/discovery/mdns"
	"github.com/h3nr1-d14z/hybridgrid/internal/logging"
	observabilitymetrics "github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
	"github.com/h3nr1-d14z/hybridgrid/internal/observability/tracing"
	hgtls "github.com/h3nr1-d14z/hybridgrid/internal/security/tls"
	"github.com/h3nr1-d14z/hybridgrid/internal/telemetry"
)

var version = "v0.0.0-dev"

func main() {
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix

	// Load default config (validation will happen in serveCmd.RunE after CLI flags applied)
	cfg := config.DefaultConfig()

	// Setup logger
	logger, logCloser, err := logging.SetupLogger(cfg.Log)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to setup logger")
	}
	log.Logger = logger
	defer logCloser.Close()

	rootCmd := &cobra.Command{
		Use:   "hg-coord",
		Short: "Hybrid-Grid Build Coordinator",
		Long: `hg-coord is the coordinator component of the Hybrid-Grid Build system.
It manages worker registration, task scheduling, and provides the dashboard.`,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("hg-coord %s\n", version)
		},
	}

	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the coordinator server",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}

			grpcPort, _ := cmd.Flags().GetInt("grpc-port")
			httpPort, _ := cmd.Flags().GetInt("http-port")
			token, _ := cmd.Flags().GetString("token")
			requestTimeout, _ := cmd.Flags().GetDuration("request-timeout")
			noMdns, _ := cmd.Flags().GetBool("no-mdns")
			schedulerType, _ := cmd.Flags().GetString("scheduler")
			sizeThreshold, _ := cmd.Flags().GetInt("size-threshold")
			taskLogPath, _ := cmd.Flags().GetString("task-log")
			buildHistoryPath, _ := cmd.Flags().GetString("build-history")
			builderCacheDir, _ := cmd.Flags().GetString("builder-cache-dir")
			artifactDir, _ := cmd.Flags().GetString("artifact-dir")
			artifactMaxFileMB, _ := cmd.Flags().GetInt64("artifact-max-file-mb")
			artifactMaxTotalMB, _ := cmd.Flags().GetInt64("artifact-max-total-mb")
			gradleCacheDir, _ := cmd.Flags().GetString("gradle-cache-dir")
			gradleCacheMaxEntryMB, _ := cmd.Flags().GetInt64("gradle-cache-max-entry-mb")
			gradleCacheMaxTotalMB, _ := cmd.Flags().GetInt64("gradle-cache-max-total-mb")
			depsCacheDir, _ := cmd.Flags().GetString("deps-cache-dir")
			depsCacheMaxMB, _ := cmd.Flags().GetInt64("deps-cache-max-mb")
			resultCacheDir, _ := cmd.Flags().GetString("result-cache-dir")
			dataDir, _ := cmd.Flags().GetString("data-dir")
			persistLearner, _ := cmd.Flags().GetBool("persist-learner")
			resultCacheMaxMB, _ := cmd.Flags().GetInt64("result-cache-max-mb")
			dispatchQueueTimeout, _ := cmd.Flags().GetDuration("dispatch-queue-timeout")
			slowRatio, _ := cmd.Flags().GetFloat64("slow-ratio")
			hedgeFactor, _ := cmd.Flags().GetFloat64("hedge-factor")
			heartbeatTTL, _ := cmd.Flags().GetDuration("heartbeat-ttl")
			if heartbeatTTL < 3*time.Second {
				return fmt.Errorf("--heartbeat-ttl must be at least 3s, got %v", heartbeatTTL)
			}
			epsilonValue, _ := cmd.Flags().GetFloat64("epsilon")
			alphaValue, _ := cmd.Flags().GetFloat64("alpha")
			warmStart, _ := cmd.Flags().GetInt("warm-start")
			schedulerPluginAddr, _ := cmd.Flags().GetString("scheduler-plugin-addr")
			eventWebhooks, _ := cmd.Flags().GetStringSlice("event-webhook")
			eventWebhookSecret, _ := cmd.Flags().GetString("event-webhook-secret")
			schedulerPluginTimeout, _ := cmd.Flags().GetDuration("scheduler-plugin-timeout")
			schedulerPluginCA, _ := cmd.Flags().GetString("scheduler-plugin-ca")
			schedulerPluginCert, _ := cmd.Flags().GetString("scheduler-plugin-cert")
			schedulerPluginKey, _ := cmd.Flags().GetString("scheduler-plugin-key")
			loadPenalty, _ := cmd.Flags().GetFloat64("load-penalty")
			discount, _ := cmd.Flags().GetFloat64("discount")
			discountMode, _ := cmd.Flags().GetString("discount-mode")
			rewardCenter, _ := cmd.Flags().GetString("reward-center")
			featureSet, _ := cmd.Flags().GetString("features")
			ewmaAlpha, _ := cmd.Flags().GetFloat64("ewma-alpha")
			diagCandidates, _ := cmd.Flags().GetBool("diag-candidates")

			// Validate scheduler choice (fail fast rather than silent fallback).
			validSchedulers := map[string]bool{"leastloaded": true, "simple": true, "p2c": true, "epsilon-greedy": true, "linucb": true, "hybrid-linucb": true, "hybrid-linucb-d": true, "heft": true, "icecc-fastest": true, "sed": true, "p90": true, "sed-p90": true, "ewma": true, "external": true}
			if !validSchedulers[schedulerType] {
				return fmt.Errorf("invalid --scheduler %q; must be one of: leastloaded, simple, p2c, epsilon-greedy, linucb, hybrid-linucb, hybrid-linucb-d, heft, icecc-fastest, sed, p90, sed-p90, ewma, external", schedulerType)
			}
			if err := validateSizeThreshold(schedulerType, sizeThreshold); err != nil {
				return err
			}
			if requestTimeout <= 0 {
				return fmt.Errorf("invalid --request-timeout %v; must be positive", requestTimeout)
			}
			if math.IsNaN(slowRatio) || (slowRatio > 0 && slowRatio < 1.5) {
				return fmt.Errorf("invalid --slow-ratio %v; must be 0 (off) or at least 1.5", slowRatio)
			}
			if math.IsNaN(hedgeFactor) || (hedgeFactor > 0 && hedgeFactor < 1) {
				return fmt.Errorf("invalid --hedge-factor %v; must be 0 (off) or at least 1", hedgeFactor)
			}
			if schedulerType == "external" && schedulerPluginAddr == "" {
				return fmt.Errorf("--scheduler=external requires --scheduler-plugin-addr")
			}
			// Plugin mTLS is all-or-nothing: the coordinator both
			// verifies the plugin (CA) and proves itself (cert+key).
			pluginTLSGiven := schedulerPluginCA != "" || schedulerPluginCert != "" || schedulerPluginKey != ""
			if pluginTLSGiven && (schedulerPluginCA == "" || schedulerPluginCert == "" || schedulerPluginKey == "") {
				return fmt.Errorf("--scheduler-plugin-ca, --scheduler-plugin-cert and --scheduler-plugin-key must be set together")
			}
			if epsilonValue < 0 || epsilonValue > 1 {
				return fmt.Errorf("invalid --epsilon %v; must be in [0, 1]", epsilonValue)
			}
			if alphaValue < 0 || alphaValue > 10 {
				return fmt.Errorf("invalid --alpha %v; must be in [0, 10]", alphaValue)
			}
			if warmStart < 0 {
				return fmt.Errorf("invalid --warm-start %d; must be >= 0", warmStart)
			}
			// λ multiplies loadRatio ∈ [0,1] against rewards in [−1,0];
			// beyond 5 the penalty dominates every learned estimate and
			// the scheduler degenerates to leastloaded.
			if loadPenalty < 0 || loadPenalty > 5 {
				return fmt.Errorf("invalid --load-penalty %v; must be in [0, 5]", loadPenalty)
			}

			if err := validateDiscountFlags(schedulerType, discount, discountMode); err != nil {
				return err
			}
			if err := validateExperimentFlags(schedulerType, rewardCenter, featureSet, ewmaAlpha, diagCandidates, warmStart, discount, discountMode); err != nil {
				return err
			}

			// Validate port ranges
			if grpcPort < 1 || grpcPort > 65535 {
				return fmt.Errorf("invalid configuration: coordinator.grpc_port must be 1-65535, got %d", grpcPort)
			}
			if httpPort < 1 || httpPort > 65535 {
				return fmt.Errorf("invalid configuration: coordinator.http_port must be 1-65535, got %d", httpPort)
			}
			if grpcPort == httpPort {
				return fmt.Errorf("invalid configuration: coordinator.grpc_port and coordinator.http_port must be different, got %d for both", grpcPort)
			}

			// TLS flags
			tlsCert, _ := cmd.Flags().GetString("tls-cert")
			tlsKey, _ := cmd.Flags().GetString("tls-key")
			tlsCA, _ := cmd.Flags().GetString("tls-ca")
			tlsRequireClientCert, _ := cmd.Flags().GetBool("tls-require-client-cert")

			// Tracing flags
			tracingEnable, _ := cmd.Flags().GetBool("tracing-enable")
			tracingEndpoint, _ := cmd.Flags().GetString("tracing-endpoint")
			tracingSampleRate, _ := cmd.Flags().GetFloat64("tracing-sample-rate")
			tracingInsecure, _ := cmd.Flags().GetBool("tracing-insecure")
			tracingServiceName, _ := cmd.Flags().GetString("tracing-service-name")
			tracingTimeout, _ := cmd.Flags().GetDuration("tracing-timeout")
			tracingBatchSize, _ := cmd.Flags().GetInt("tracing-batch-size")

			log.Info().
				Int("grpc_port", grpcPort).
				Int("http_port", httpPort).
				Str("version", version).
				Msg("Starting Hybrid-Grid Coordinator")

			// Initialize tracing if enabled
			if tracingEnable {
				tracingCfg := config.TracingToLibConfig(config.TracingConfig{
					Enable:      tracingEnable,
					Endpoint:    tracingEndpoint,
					ServiceName: tracingServiceName,
					SampleRate:  tracingSampleRate,
					Insecure:    tracingInsecure,
					Timeout:     tracingTimeout,
					BatchSize:   tracingBatchSize,
				})

				tp, err := tracing.Init(ctx, tracingCfg)
				if err != nil {
					return fmt.Errorf("failed to initialize tracing: %w", err)
				}
				if tp != nil {
					defer func() {
						shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						if err := tp.Shutdown(shutdownCtx); err != nil {
							log.Warn().Err(err).Msg("Failed to shutdown tracer provider")
						}
					}()
					log.Info().
						Str("endpoint", tracingEndpoint).
						Str("service", tracingServiceName).
						Float64("sample_rate", tracingSampleRate).
						Msg("Tracing enabled")
				}
			}

			cfg := coordserver.DefaultConfig()
			cfg.Port = grpcPort
			cfg.AuthToken = token
			cfg.HeartbeatTTL = heartbeatTTL
			cfg.RequestTimeout = requestTimeout
			cfg.EnableRequestID = true
			cfg.SchedulerType = schedulerType
			cfg.SizeThreshold = sizeThreshold
			cfg.TaskLogPath = taskLogPath
			cfg.DispatchQueueTimeout = dispatchQueueTimeout
			cfg.SlowRatio = slowRatio
			cfg.HedgeFactor = hedgeFactor
			cfg.BuilderCacheDir = builderCacheDir
			cfg.EpsilonValue = epsilonValue
			cfg.AlphaValue = alphaValue
			cfg.WarmStartTasks = warmStart
			cfg.LoadPenaltyValue = loadPenalty
			cfg.DiscountValue = discount
			cfg.DiscountModeValue = discountMode
			cfg.RewardCenterValue = rewardCenter
			cfg.FeatureSetValue = featureSet
			cfg.EwmaAlphaValue = ewmaAlpha
			cfg.DiagCandidates = diagCandidates
			cfg.SchedulerPluginAddr = schedulerPluginAddr
			cfg.SchedulerPluginTimeout = schedulerPluginTimeout
			cfg.Tracing.Enable = tracingEnable
			cfg.Tracing.Endpoint = tracingEndpoint
			cfg.Tracing.ServiceName = tracingServiceName
			cfg.Tracing.SampleRate = tracingSampleRate
			cfg.Tracing.Insecure = tracingInsecure
			cfg.Tracing.Timeout = tracingTimeout
			cfg.Tracing.BatchSize = tracingBatchSize

			// Configure TLS from CLI flags
			anyTLSFlags := tlsCert != "" || tlsKey != "" || tlsCA != "" || tlsRequireClientCert
			cfg.TLS.CertFile = tlsCert
			cfg.TLS.KeyFile = tlsKey
			cfg.TLS.ClientCA = tlsCA
			cfg.TLS.RequireClientCert = tlsRequireClientCert
			cfg.TLS.Enabled = anyTLSFlags

			// Validate TLS configuration if any TLS flags were provided
			if cfg.TLS.Enabled {
				if err := cfg.TLS.Validate(); err != nil {
					return err
				}

				log.Info().
					Str("cert", tlsCert).
					Bool("mtls", tlsRequireClientCert).
					Msg("TLS enabled")
			} else {
				log.Debug().Msg("TLS disabled")
			}

			if pluginTLSGiven {
				pluginTLS, err := hgtls.LoadClientTLS(hgtls.Config{
					Enabled:  true,
					CertFile: schedulerPluginCert,
					KeyFile:  schedulerPluginKey,
					ClientCA: schedulerPluginCA,
				})
				if err != nil {
					return fmt.Errorf("failed to load scheduler plugin TLS config: %w", err)
				}
				cfg.SchedulerPluginTLS = pluginTLS
				log.Info().
					Str("plugin_addr", schedulerPluginAddr).
					Msg("Scheduler plugin TLS (mTLS) enabled")
			}

			// Initialize Prometheus metrics
			_ = observabilitymetrics.Default()
			log.Info().Msg("Prometheus metrics initialized")

			srv := coordserver.New(cfg)

			// Telemetry service: the observation plane exposed over
			// gRPC for out-of-process consumers (the standalone
			// dashboard binary, third-party UIs). Registered on the
			// build-plane port; read-only and token-gated like it.
			teleStore := telemetry.NewStore()
			teleSvc := telemetry.NewService(teleStore, srv.NewStatsProvider())
			teleSvc.Token = token
			srv.SetTelemetry(teleSvc)
			statsCtx, statsCancel := context.WithCancel(ctx)
			defer statsCancel()
			go teleSvc.RunStatsLoop(statsCtx)
			if artifactDir != "" {
				store, err := artifacts.New(artifacts.Config{
					Dir:           artifactDir,
					MaxFileBytes:  artifactMaxFileMB << 20,
					MaxTotalBytes: artifactMaxTotalMB << 20,
				})
				if err != nil {
					log.Warn().Err(err).Str("dir", artifactDir).Msg("Artifact store disabled")
				} else {
					srv.SetArtifactStore(store)
					teleSvc.SetArtifactStore(store)
					log.Info().Str("dir", artifactDir).Int64("max_file_mb", artifactMaxFileMB).
						Int64("max_total_mb", artifactMaxTotalMB).Msg("Artifact store enabled")
				}
			}
			if depsCacheDir != "" {
				store, err := blobcache.New(blobcache.Config{Dir: depsCacheDir, MaxTotalBytes: depsCacheMaxMB << 20})
				if err != nil {
					log.Warn().Err(err).Str("dir", depsCacheDir).Msg("Dependency layer store disabled; clients resend node_modules with every task")
				} else {
					srv.SetDepsStore(store)
				}
			}
			if resultCacheDir != "" {
				store, err := blobcache.New(blobcache.Config{Dir: resultCacheDir, MaxTotalBytes: resultCacheMaxMB << 20})
				if err != nil {
					log.Warn().Err(err).Str("dir", resultCacheDir).Msg("Result cache disabled")
				} else {
					srv.SetResultCache(store)
					log.Info().Str("dir", resultCacheDir).Int64("max_mb", resultCacheMaxMB).Msg("Result cache enabled for rustc and tsc tasks")
				}
			}
			// The coordinator database keeps what a restart must not lose:
			// the dashboard's history (builds, tasks, console output,
			// totals) and what the scheduler has learned.
			var db *coordstore.Store
			if dataDir != "" {
				var err error
				db, err = coordstore.Open(dataDir)
				if err != nil {
					return fmt.Errorf("coordinator database: %w", err)
				}
				// Deferred, so it runs after srv.Stop has written the final
				// console output, totals and learner state. The task history
				// flushes when statsCtx ends; end it and wait for that flush
				// before closing (the statsCancel deferred above would run
				// only after this one).
				defer func() {
					statsCancel()
					teleStore.WaitPersistLoop()
					if err := db.Close(); err != nil {
						log.Warn().Err(err).Msg("Failed to close the coordinator database")
					}
				}()
				log.Info().Str("path", db.Path()).Msg("Coordinator database opened")
				srv.SetDatabase(db)
				if err := srv.EnableHistoryPersistence(db); err != nil {
					return fmt.Errorf("coordinator database: %w", err)
				}
				if persistLearner {
					name := schedulerType
					if name == "" {
						name = "leastloaded"
					}
					if err := srv.EnableLearnerPersistence(db, name); err != nil {
						return err
					}
				}
				if err := srv.EnableRuntimeSettings(db); err != nil {
					return err
				}
			}
			// The dashboard can inspect and reset what the coordinator keeps.
			teleSvc.SetDataAdmin(srv)
			teleSvc.SetRuntimeAdmin(srv)
			switch {
			case buildHistoryPath != "":
				// An explicit history file keeps its old behaviour.
				if err := teleStore.EnablePersistence(statsCtx, buildHistoryPath); err != nil {
					log.Warn().Err(err).Str("path", buildHistoryPath).
						Msg("Build history disabled; starting with an empty history")
				} else {
					log.Info().Str("path", buildHistoryPath).Msg("Build history persistence enabled")
				}
			case db != nil:
				if err := teleStore.EnableDB(statsCtx, db); err != nil {
					log.Warn().Err(err).Msg("Build history not kept; starting with an empty history")
				} else {
					builds, tasks := teleStore.Counts()
					log.Info().Int("builds", builds).Int("tasks", tasks).Msg("Build history kept in the coordinator database")
				}
			}
			// Label the live scheduler AFTER loading history so the
			// snapshot cannot overwrite this run's policy label.
			if name, params := srv.SchedulerInfo(); name != "" {
				teleStore.SetScheduler(name, params)
			}

			// Handle shutdown signals
			sigCh := make(chan os.Signal, 1)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

			// Event webhooks: fan task events out to HTTP endpoints
			// alongside the telemetry notifier.
			var eventNotifier coordserver.EventNotifier
			if len(eventWebhooks) > 0 {
				eventNotifier = webhook.New(webhook.Config{Endpoints: eventWebhooks, Secret: eventWebhookSecret})
				defer func() {
					if c, ok := eventNotifier.(*webhook.Notifier); ok {
						c.Close()
					}
				}()
			}

			// Wire task events from the coordinator to the telemetry
			// service; the standalone dashboard binary consumes them
			// over gRPC StreamEvents, so the coordinator no longer
			// needs an in-process event fan-out.
			notifier := coordserver.EventNotifier(&eventNotifierWrapper{tele: teleSvc})
			if eventNotifier != nil {
				notifier = &fanoutNotifier{primary: notifier, secondary: eventNotifier}
			}
			srv.SetEventNotifier(notifier)

			errCh := make(chan error, 2)
			go func() {
				if err := srv.Start(); err != nil {
					errCh <- fmt.Errorf("gRPC server: %w", err)
				}
			}()

			// Start ops HTTP server (health, metrics, log-level).
			opsSrv := &opshttp.Server{Port: httpPort, AuthToken: token, EventSink: srv, DispatchCounter: srv, BeforeScrape: srv.SyncCacheMetrics}
			if gradleCacheDir != "" {
				gc, err := blobcache.New(blobcache.Config{
					Dir:           gradleCacheDir,
					MaxEntryBytes: gradleCacheMaxEntryMB << 20,
					MaxTotalBytes: gradleCacheMaxTotalMB << 20,
					Token:         token,
				})
				if err != nil {
					log.Warn().Err(err).Str("dir", gradleCacheDir).Msg("Gradle build cache disabled")
				} else {
					opsSrv.GradleCache = gc
					srv.RegisterCache("gradle", gc)
					log.Info().Str("dir", gradleCacheDir).Int("http_port", httpPort).
						Str("path", blobcache.GradlePrefix).Int64("max_total_mb", gradleCacheMaxTotalMB).
						Msg("Gradle remote build cache enabled")
				}
			}
			go func() {
				if err := opsSrv.Start(); err != nil {
					errCh <- fmt.Errorf("ops http server: %w", err)
				}
			}()

			// Start mDNS announcer (unless disabled)
			var mdnsAnnouncer *mdns.CoordAnnouncer
			if !noMdns {
				hostname, _ := os.Hostname()
				mdnsAnnouncer = mdns.NewCoordAnnouncer(mdns.CoordAnnouncerConfig{
					Instance:   fmt.Sprintf("hg-coord-%s", hostname),
					GRPCPort:   grpcPort,
					HTTPPort:   httpPort,
					Version:    version,
					InstanceID: fmt.Sprintf("%s-%d", hostname, os.Getpid()),
				})

				if err := mdnsAnnouncer.Start(); err != nil {
					log.Warn().Err(err).Msg("Failed to start mDNS announcer (continuing without)")
				} else {
					log.Info().
						Str("service", mdns.CoordServiceType).
						Msg("Coordinator discoverable via mDNS")
				}
			}

			select {
			case sig := <-sigCh:
				log.Info().Str("signal", sig.String()).Msg("Received shutdown signal")
				if mdnsAnnouncer != nil {
					mdnsAnnouncer.Stop()
				}
				if err := opsSrv.Stop(); err != nil {
					log.Warn().Err(err).Msg("Ops HTTP server shutdown error")
				}
				srv.Stop()
				return nil
			case err := <-errCh:
				return fmt.Errorf("server error: %w", err)
			}
		},
	}

	registerServeFlags(serveCmd)

	rootCmd.AddCommand(versionCmd, serveCmd)

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// registerServeFlags centralizes the serve flag set so a duplicate
// registration (flag redefined panic) fails a unit test, not main().
func registerServeFlags(cmd *cobra.Command) {
	cmd.Flags().Int("grpc-port", 9000, "gRPC server port")
	cmd.Flags().Int("http-port", 8080, "HTTP ops port (health, metrics, log-level)")
	cmd.Flags().String("token", "", "Authentication token required from workers and CLI clients (empty disables auth)")
	cmd.Flags().Duration("request-timeout", 120*time.Second, "Default per-compile timeout forwarded to workers (a request asking for longer via TimeoutSeconds wins; queueing is bounded by --dispatch-queue-timeout)")
	cmd.Flags().Bool("no-mdns", false, "Disable mDNS advertisement")
	cmd.Flags().String("scheduler", "leastloaded", "Scheduler type: leastloaded, simple, p2c, epsilon-greedy, linucb, hybrid-linucb, hybrid-linucb-d, heft, icecc-fastest, sed, p90, sed-p90, ewma, external")
	cmd.Flags().Int("size-threshold", 0, "Source size cutoff in bytes (> 0 for p90 and sed-p90; ignored otherwise)")
	cmd.Flags().String("scheduler-plugin-addr", "", "External scheduler plugin gRPC endpoint (used with --scheduler=external)")
	cmd.Flags().Duration("scheduler-plugin-timeout", 50*time.Millisecond, "Per-Select timeout for the external scheduler plugin")
	cmd.Flags().String("scheduler-plugin-ca", "", "CA certificate verifying the scheduler plugin (set with cert+key for plugin mTLS)")
	cmd.Flags().String("scheduler-plugin-cert", "", "Client certificate the coordinator presents to the scheduler plugin (mTLS)")
	cmd.Flags().String("scheduler-plugin-key", "", "Private key for the scheduler plugin client certificate (mTLS)")
	cmd.Flags().StringSlice("event-webhook", nil, "HTTP webhook URL(s) receiving task events (repeatable)")
	cmd.Flags().String("event-webhook-secret", "", "Shared secret HMAC-SHA256-signing every webhook delivery (X-Hybridgrid-Signature header)")
	cmd.Flags().String("task-log", "", "Path to per-task JSON Lines log file (default: stdout)")
	cmd.Flags().String("build-history", "", "Persist build history to this JSON file and reload it on start (default: off)")
	cmd.Flags().String("artifact-dir", defaultArtifactDir(), "Keep build outputs here for download from the dashboard (empty disables)")
	cmd.Flags().Int64("artifact-max-file-mb", 1024, "Largest single artifact accepted, in MiB")
	cmd.Flags().Int64("artifact-max-total-mb", 10240, "Total artifact storage in MiB; the oldest builds' artifacts are evicted beyond it")
	cmd.Flags().String("gradle-cache-dir", defaultCacheSubdir("gradle-cache"), "Serve a Gradle remote build cache from this directory at /cache/gradle/ on the HTTP port, shared by Flutter workers (empty disables)")
	cmd.Flags().Int64("gradle-cache-max-entry-mb", 256, "Largest single Gradle cache entry accepted, in MiB")
	cmd.Flags().Int64("gradle-cache-max-total-mb", 5120, "Total Gradle cache size in MiB; least recently used entries are evicted beyond it")
	cmd.Flags().String("deps-cache-dir", defaultCacheSubdir("coord-deps"), "Keep dependency layers (node_modules) clients send for TypeScript builds, so each is uploaded once (empty disables)")
	cmd.Flags().Int64("deps-cache-max-mb", 10240, "Dependency layer store size in MiB; least recently used layers are evicted beyond it")
	cmd.Flags().String("data-dir", defaultCacheSubdir("data"), "Directory of the coordinator database (coord.db): what a restart must not lose, the dashboard's build/task history, console output and totals, and what the scheduler has learned (empty disables)")
	cmd.Flags().Bool("persist-learner", true, "Keep a learning scheduler's state (LinUCB, EWMA, epsilon-greedy, HEFT, icecc-fastest) across restarts in the coordinator database; false starts it cold every time")
	cmd.Flags().String("result-cache-dir", defaultCacheSubdir("results"), "Content-addressed cache of rustc and tsc task results shared by every client (empty disables)")
	cmd.Flags().Int64("result-cache-max-mb", 20480, "Result cache size in MiB; least recently used results are evicted beyond it")
	cmd.Flags().String("builder-cache-dir", "", "Cache per-builder (plugin builder) build results in this directory, keyed by builder version + source hash (default: off)")
	cmd.Flags().Float64("epsilon", 0.1, "Exploration rate for epsilon-greedy scheduler (in [0, 1]; ignored otherwise)")
	cmd.Flags().Float64("alpha", 1.0, "LinUCB exploration coefficient α (in [0, 10]; ignored for other schedulers)")
	cmd.Flags().Int("warm-start", 100, "Hybrid-LinUCB and ewma warm-start dispatch count (>= 0; ignored for other schedulers)")
	cmd.Flags().Float64("load-penalty", 0.5, "Hybrid-LinUCB load penalty λ (in [0, 5]; ignored for other schedulers)")
	cmd.Flags().Float64("discount", 0.98, "HG-LinUCB-D discount gamma in (0, 1]; ignored unless --scheduler=hybrid-linucb-d")
	cmd.Flags().String("discount-mode", "global", "global (every worker ages with the dispatch clock) or arm (only the worker that returns an outcome ages); ignored unless --scheduler=hybrid-linucb-d")
	cmd.Flags().String("reward-center", "none", "Baseline mode for HG-LinUCB residual rewards: none or warm; ignored for other schedulers")
	cmd.Flags().String("features", "full", "LinUCB feature set: full or compact")
	cmd.Flags().Float64("ewma-alpha", 0.2, "EWMA smoothing factor in (0, 1]; used only by --scheduler=ewma")
	cmd.Flags().Bool("diag-candidates", false, "Record per-candidate score decomposition for LinUCB schedulers")
	cmd.Flags().Duration("heartbeat-ttl", 20*time.Second, "A worker silent for this long is taken out of scheduling; workers report every third of it")
	cmd.Flags().Duration("dispatch-queue-timeout", 30*time.Second, "How long an over-capacity compile waits in the dispatch queue before failing (0 disables queueing)")
	cmd.Flags().Float64("slow-ratio", 3, "Avoid a worker running this many times slower than its own usual speed, e.g. while its owner runs a heavy job (0 disables)")
	cmd.Flags().Float64("hedge-factor", 3, "Let a direct compile's client also compile locally once the worker is this many times past the p90 of comparable compiles; first result wins (0 disables; needs --slow-ratio)")
	cmd.Flags().String("tls-cert", "", "Path to TLS certificate file (PEM format)")
	cmd.Flags().String("tls-key", "", "Path to TLS private key file (PEM format)")
	cmd.Flags().String("tls-ca", "", "Path to CA certificate for client verification (mTLS)")
	cmd.Flags().Bool("tls-require-client-cert", false, "Require client certificates (mTLS)")
	cmd.Flags().Bool("tracing-enable", false, "Enable OpenTelemetry tracing")
	cmd.Flags().String("tracing-endpoint", "localhost:4317", "OTLP gRPC endpoint")
	cmd.Flags().Float64("tracing-sample-rate", 0.1, "Tracing sample rate (0.0-1.0)")
	cmd.Flags().Bool("tracing-insecure", true, "Use insecure connection for tracing")
	cmd.Flags().String("tracing-service-name", "hybridgrid-coordinator", "Service name in traces")
	cmd.Flags().Duration("tracing-timeout", 10*time.Second, "Timeout for OTLP exports")
	cmd.Flags().Int("tracing-batch-size", 512, "Max spans to batch before export")
}

func validateDiscountFlags(schedulerType string, discount float64, mode string) error {
	if schedulerType != "hybrid-linucb-d" {
		return nil
	}
	if !(discount > 0 && discount <= 1) {
		return fmt.Errorf("invalid --discount %v; must be in (0, 1]", discount)
	}
	if mode != "global" && mode != "arm" {
		return fmt.Errorf("invalid --discount-mode %q; must be global or arm", mode)
	}
	return nil
}

func validateExperimentFlags(schedulerType, rewardCenter, featureSet string, ewmaAlpha float64, diagCandidates bool, warmStart int, discount float64, discountMode string) error {
	if !scheduler.ValidRewardCenter(rewardCenter) {
		return fmt.Errorf("invalid --reward-center %q; must be none or warm", rewardCenter)
	}
	if !scheduler.ValidFeatureSet(featureSet) {
		return fmt.Errorf("invalid --features %q; must be full or compact", featureSet)
	}
	if !(ewmaAlpha > 0 && ewmaAlpha <= 1) {
		return fmt.Errorf("invalid --ewma-alpha %v; must be in (0, 1]", ewmaAlpha)
	}

	linucb := schedulerType == "linucb" || schedulerType == "hybrid-linucb" || schedulerType == "hybrid-linucb-d"
	hybrid := schedulerType == "hybrid-linucb" || schedulerType == "hybrid-linucb-d"
	if rewardCenter == "warm" {
		if !hybrid {
			return fmt.Errorf("--reward-center=warm requires --scheduler=hybrid-linucb or hybrid-linucb-d")
		}
		if warmStart <= 0 {
			return fmt.Errorf("--reward-center=warm requires --warm-start > 0")
		}
		if schedulerType == "hybrid-linucb-d" && discountMode != "arm" && discount != 1 {
			return fmt.Errorf("--reward-center=warm with --scheduler=hybrid-linucb-d requires --discount-mode=arm or --discount=1")
		}
	}
	if featureSet == "compact" && !linucb {
		return fmt.Errorf("--features=compact requires a LinUCB scheduler")
	}
	if diagCandidates && !linucb {
		return fmt.Errorf("--diag-candidates requires a LinUCB scheduler")
	}
	if schedulerType != "ewma" && ewmaAlpha != 0.2 {
		return fmt.Errorf("--ewma-alpha requires --scheduler=ewma")
	}
	return nil
}

func validateSizeThreshold(schedulerType string, threshold int) error {
	if (schedulerType == "p90" || schedulerType == "sed-p90") && threshold <= 0 {
		return fmt.Errorf("invalid --size-threshold %d; must be > 0 for --scheduler=%s", threshold, schedulerType)
	}
	return nil
}

// eventNotifierWrapper feeds coordinator task events into the
// telemetry service. Fan-out to a browser lives out-of-process now,
// via gRPC StreamEvents, so this wrapper carries a single consumer.
type eventNotifierWrapper struct {
	tele *telemetry.Service
}

func (w *eventNotifierWrapper) NotifyTaskStarted(event *coordserver.TaskEvent) {
	w.tele.RecordAndNotify(taskInfoFromEvent(event))
}

func (w *eventNotifierWrapper) NotifyTaskCompleted(event *coordserver.TaskEvent) {
	w.tele.RecordAndNotify(taskInfoFromEvent(event))
}

// taskInfoFromEvent maps every TaskEvent field onto the telemetry row.
// A start event leaves the completion fields zero, as before.
func taskInfoFromEvent(e *coordserver.TaskEvent) *telemetry.TaskInfo {
	return &telemetry.TaskInfo{
		ID:            e.ID,
		BuildType:     e.BuildType,
		BuildID:       e.BuildID,
		Status:        e.Status,
		WorkerID:      e.WorkerID,
		StartedAtMs:   e.StartedAtMs,
		CompletedAtMs: e.CompletedAtMs,
		DurationMs:    e.DurationMs,
		QueueMs:       e.QueueTimeMs,
		CompileMs:     e.CompileTimeMs,
		ExitCode:      e.ExitCode,
		FromCache:     e.FromCache,
		ErrorMessage:  e.ErrorMessage,
		SourceFile:    e.SourceFile,
		Command:       e.Command,
	}
}

// fanoutNotifier delivers task events to two notifiers (telemetry +
// webhooks). The secondary (webhook) notifier is non-blocking by
// contract, so the telemetry path never waits on HTTP delivery.
type fanoutNotifier struct {
	primary   coordserver.EventNotifier
	secondary coordserver.EventNotifier
}

func (f *fanoutNotifier) NotifyTaskStarted(event *coordserver.TaskEvent) {
	f.primary.NotifyTaskStarted(event)
	f.secondary.NotifyTaskStarted(event)
}

func (f *fanoutNotifier) NotifyTaskCompleted(event *coordserver.TaskEvent) {
	f.primary.NotifyTaskCompleted(event)
	f.secondary.NotifyTaskCompleted(event)
}

// defaultArtifactDir is the per-user cache location for stored build
// outputs (e.g. ~/Library/Caches/hybridgrid/artifacts on macOS).
func defaultArtifactDir() string {
	return defaultCacheSubdir("artifacts")
}

// defaultCacheSubdir is <user cache dir>/hybridgrid/<name>.
func defaultCacheSubdir(name string) string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "hybridgrid", name)
}
