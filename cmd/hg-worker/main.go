package main

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/config"
	"github.com/h3nr1-d14z/hybridgrid/internal/discovery/mdns"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
	"github.com/h3nr1-d14z/hybridgrid/internal/logging"
	observabilitymetrics "github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
	"github.com/h3nr1-d14z/hybridgrid/internal/observability/tracing"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/builders"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/executor"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/heartbeat"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/ownerguard"
	workerserver "github.com/h3nr1-d14z/hybridgrid/internal/worker/server"
)

var version = "v0.0.0-dev"

func main() {
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix

	cfg := config.DefaultConfig()

	// Setup logger
	logger, logCloser, err := logging.SetupLogger(cfg.Log)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to setup logger")
	}
	log.Logger = logger
	defer logCloser.Close()

	rootCmd := &cobra.Command{
		Use:   "hg-worker",
		Short: "Hybrid-Grid Build Worker Agent",
		Long: `hg-worker is the worker agent component of the Hybrid-Grid Build system.
It executes build tasks received from the coordinator.`,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("hg-worker %s\n", version)
		},
	}

	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the worker agent",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}

			coordinator, _ := cmd.Flags().GetString("coordinator")
			port, _ := cmd.Flags().GetInt("port")
			httpPort, _ := cmd.Flags().GetInt("http-port")
			token, _ := cmd.Flags().GetString("token")
			maxParallel, _ := cmd.Flags().GetInt("max-parallel")
			workerID, _ := cmd.Flags().GetString("worker-id")
			usageInterval, _ := cmd.Flags().GetDuration("usage-interval")
			capabilityRefresh, _ := cmd.Flags().GetDuration("capability-refresh")
			requireLease, _ := cmd.Flags().GetBool("require-lease")
			discoveryTimeout, _ := cmd.Flags().GetDuration("discovery-timeout")
			advertiseAddr, _ := cmd.Flags().GetString("advertise-address")
			tlsCert, _ := cmd.Flags().GetString("tls-cert")
			tlsKey, _ := cmd.Flags().GetString("tls-key")
			tlsCA, _ := cmd.Flags().GetString("tls-ca")
			tlsRequireClientCert, _ := cmd.Flags().GetBool("tls-require-client-cert")
			tracingEnable, _ := cmd.Flags().GetBool("tracing-enable")
			tracingEndpoint, _ := cmd.Flags().GetString("tracing-endpoint")
			tracingSampleRate, _ := cmd.Flags().GetFloat64("tracing-sample-rate")
			tracingInsecure, _ := cmd.Flags().GetBool("tracing-insecure")
			tracingServiceName, _ := cmd.Flags().GetString("tracing-service-name")
			tracingTimeout, _ := cmd.Flags().GetDuration("tracing-timeout")
			tracingBatchSize, _ := cmd.Flags().GetInt("tracing-batch-size")

			if port < 1 || port > 65535 {
				return fmt.Errorf("invalid configuration: worker.port must be 1-65535, got %d", port)
			}
			if httpPort < 1 || httpPort > 65535 {
				return fmt.Errorf("invalid configuration: worker.http_port must be 1-65535, got %d", httpPort)
			}
			if port == httpPort {
				return fmt.Errorf("invalid configuration: worker.port and worker.http_port must be different, got %d for both", port)
			}

			// Resolve coordinator address
			if coordinator == "" {
				log.Info().Dur("timeout", discoveryTimeout).Msg("No coordinator specified, trying mDNS discovery")

				browser := mdns.NewCoordBrowser(mdns.CoordBrowserConfig{
					Timeout: discoveryTimeout,
				})

				// Check for env var fallback
				envCoord := os.Getenv("HG_COORDINATOR")

				coordAddr, err := browser.DiscoverWithFallback(context.Background(), envCoord)
				if err != nil {
					return fmt.Errorf("coordinator discovery failed: %w\n\nHint: start coordinator with mDNS enabled, or specify --coordinator flag, or set HG_COORDINATOR env var", err)
				}
				coordinator = coordAddr
			}

			if maxParallel == 0 {
				maxParallel = runtime.NumCPU()
			}

			hostname, _ := os.Hostname()
			log.Info().
				Str("coordinator", coordinator).
				Str("hostname", hostname).
				Int("port", port).
				Int("max_parallel", maxParallel).
				Str("version", version).
				Msg("Starting Hybrid-Grid Worker")

			_ = observabilitymetrics.Default()
			log.Info().Msg("Prometheus metrics initialized")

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
				}

				log.Info().
					Str("endpoint", tracingEndpoint).
					Str("service", tracingServiceName).
					Float64("sample_rate", tracingSampleRate).
					Msg("Tracing enabled")
			}

			// Create and start worker gRPC server
			cfg := workerserver.DefaultConfig()
			cfg.CoordinatorAddr = coordinator
			cfg.Port = port
			cfg.MaxConcurrent = maxParallel
			cfg.BuildStallTimeout, _ = cmd.Flags().GetDuration("build-stall-timeout")
			limitUsage, _ := cmd.Flags().GetFloat64("limit-usage")
			resumeUsage, _ := cmd.Flags().GetFloat64("resume-usage")
			yieldAfter, _ := cmd.Flags().GetDuration("yield-after")
			if math.IsNaN(limitUsage) || limitUsage < 0 || limitUsage > 100 {
				return fmt.Errorf("--limit-usage must be in [0, 100]")
			}
			if math.IsNaN(resumeUsage) || resumeUsage < 0 || (resumeUsage != 0 && resumeUsage >= limitUsage) {
				return fmt.Errorf("--resume-usage must be zero (automatic) or positive and below --limit-usage")
			}
			if yieldAfter < 0 {
				return fmt.Errorf("--yield-after must be nonnegative")
			}
			localPolicy := ownerguard.Config{Limit: limitUsage, Resume: resumeUsage, YieldAfter: yieldAfter}
			cfg.OwnerGuard = ownerguard.NewManaged(localPolicy)
			applyUsagePolicy := usagePolicyHandler(cfg.OwnerGuard, localPolicy)
			if localOnly, _ := cmd.Flags().GetBool("local-usage-policy"); localOnly {
				applyUsagePolicy = func(*pb.WorkerUsagePolicy) {}
			}
			cfg.OwnerGuard.OnChange(func(busy bool, foreign float64) {
				if busy {
					log.Warn().Float64("other_cpu_percent", foreign).Msg("The machine's owner needs it: refusing new work")
					return
				}
				log.Info().Float64("other_cpu_percent", foreign).Msg("The machine is free again: accepting work")
			})
			if requireLease && token == "" {
				return fmt.Errorf("--require-lease needs --token: leases are signed with the cluster token")
			}
			cfg.LeaseKey, cfg.RequireLease = token, requireLease
			cfg.EnableRequestID = true
			cfg.Tracing.Enable = tracingEnable
			cfg.Tracing.Endpoint = tracingEndpoint
			cfg.Tracing.ServiceName = tracingServiceName
			cfg.Tracing.SampleRate = tracingSampleRate
			cfg.Tracing.Insecure = tracingInsecure
			cfg.Tracing.Timeout = tracingTimeout
			cfg.Tracing.BatchSize = tracingBatchSize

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

			// Discover plugin builders (hg-exec-<id> executables) and
			// advertise them as custom build types.
			var builderIDs []string
			builderDir, _ := cmd.Flags().GetString("builder-dir")
			dockerImages := map[pb.Architecture]string{}
			for arch, flag := range map[pb.Architecture]string{
				pb.Architecture_ARCH_X86_64: "docker-image-x86",
				pb.Architecture_ARCH_ARM64:  "docker-image-arm64",
			} {
				if image, _ := cmd.Flags().GetString(flag); image != "" {
					dockerImages[arch] = image
				}
			}
			if len(dockerImages) > 0 {
				cfg.DockerImages = dockerImages
			}
			dockerCCs := map[pb.Architecture]string{}
			for arch, flag := range map[pb.Architecture]string{
				pb.Architecture_ARCH_X86_64: "docker-image-x86-cc",
				pb.Architecture_ARCH_ARM64:  "docker-image-arm64-cc",
			} {
				if cc, _ := cmd.Flags().GetString(flag); cc != "" {
					dockerCCs[arch] = cc
				}
			}
			if len(dockerCCs) > 0 {
				cfg.DockerToolchains = dockerCCs
			}
			cfg.DepsCacheDir, _ = cmd.Flags().GetString("deps-cache-dir")
			depsMaxMB, _ := cmd.Flags().GetInt64("deps-cache-max-mb")
			cfg.DepsCacheMaxBytes = depsMaxMB << 20
			cfg.ProjectStoreDir, _ = cmd.Flags().GetString("project-store-dir")
			storeMaxMB, _ := cmd.Flags().GetInt64("project-store-max-mb")
			cfg.ProjectStoreMaxBytes = storeMaxMB << 20
			projectMaxMB, _ := cmd.Flags().GetInt64("max-project-mb")
			cfg.MaxProjectBytes = projectMaxMB << 20
			gradleCacheURL, _ := cmd.Flags().GetString("gradle-cache-url")
			if gradleCacheURL == "" {
				gradleCacheURL = os.Getenv("HG_GRADLE_CACHE_URL")
			}
			if u, err := executor.NormalizeGradleCacheURL(gradleCacheURL); err != nil {
				return err
			} else if u != "" {
				cfg.GradleCache = executor.GradleCache{URL: u, Token: token}
				log.Info().Str("url", u).Msg("Flutter builds use the shared Gradle build cache")
			}
			if builderDir != "" {
				registry := builders.NewRegistry()
				builderIDs = registry.Discover(builderDir)
				if len(builderIDs) > 0 {
					cfg.Builders = registry
					log.Info().Strs("builders", builderIDs).Str("dir", builderDir).
						Msg("Plugin builders discovered")
				} else {
					log.Info().Str("dir", builderDir).
						Msg("No plugin builders discovered")
				}
			}

			srv := workerserver.New(cfg)
			caps := srv.Capabilities()
			if workerID == "" {
				// Default identity: hostname-derived. Distinct workers
				// sharing a hostname (e.g. two processes on one machine
				// or host-network containers) MUST set --worker-id or
				// they overwrite each other's registry entry.
				workerID = fmt.Sprintf("worker-%s", hostname)
			}
			caps.WorkerId = workerID
			caps.MaxParallelTasks = int32(maxParallel)
			caps.Version = version
			if len(builderIDs) > 0 {
				caps.CustomBuilders = builderIDs
				if versions := srv.BuilderVersions(); len(versions) > 0 {
					caps.CustomBuilderVersions = versions
				}
			}

			// Connect to coordinator
			cli, err := client.New(client.Config{
				Address:       coordinator,
				AuthToken:     token,
				Timeout:       30 * time.Second,
				Insecure:      !cfg.TLS.Enabled,
				EnableTracing: tracingEnable,
				TLS:           cfg.TLS,
			})
			if err != nil {
				return fmt.Errorf("failed to connect to coordinator: %w", err)
			}
			defer cli.Close()

			// Determine worker address to advertise
			workerAddr := advertiseAddr
			if workerAddr == "" {
				// Auto-detect outbound IP by checking which interface routes to coordinator
				if ip := getOutboundIP(coordinator); ip != "" {
					workerAddr = net.JoinHostPort(ip, strconv.Itoa(port))
					log.Info().Str("detected_ip", ip).Msg("Auto-detected outbound IP for advertisement")
				} else {
					workerAddr = fmt.Sprintf("%s:%d", hostname, port)
					log.Warn().Str("fallback", workerAddr).Msg("Could not detect IP, using hostname")
				}
			}

			// Register with coordinator
			regReq := &pb.HandshakeRequest{
				Capabilities:  caps,
				AuthToken:     token,
				WorkerAddress: workerAddr,
			}
			resp, err := cli.Handshake(context.Background(), regReq)
			if err != nil {
				return fmt.Errorf("handshake failed: %w", err)
			}

			if !resp.Accepted {
				return fmt.Errorf("worker registration rejected: %s", resp.Message)
			}

			applyUsagePolicy(resp.GetUsagePolicy())

			log.Info().
				Str("worker_id", resp.AssignedWorkerId).
				Int32("heartbeat_interval", resp.HeartbeatIntervalSeconds).
				Msg("Worker registered successfully")

			// Handle shutdown signals
			sigCh := make(chan os.Signal, 1)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
			defer signal.Stop(sigCh)

			stopHeartbeatCh := make(chan struct{})
			var stopHeartbeatOnce sync.Once
			stopHeartbeat := func() {
				stopHeartbeatOnce.Do(func() {
					close(stopHeartbeatCh)
				})
			}

			errCh := make(chan error, 2)
			go func() {
				if err := srv.Start(); err != nil {
					errCh <- fmt.Errorf("gRPC server: %w", err)
				}
			}()

			// Start metrics HTTP server
			metricsMux := http.NewServeMux()
			metricsMux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				w.Write([]byte("OK\n"))
			})
			metricsMux.Handle("/metrics", promhttp.Handler())
			metricsMux.Handle("/log-level", logging.NewLogLevelHandler(token))
			metricsServer := &http.Server{
				Addr:    fmt.Sprintf(":%d", httpPort),
				Handler: metricsMux,
			}
			go func() {
				log.Info().Int("port", httpPort).Msg("Worker metrics server started")
				if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
					errCh <- fmt.Errorf("metrics server: %w", err)
				}
			}()

			// Keep the registration alive: small heartbeats, a fresh
			// handshake when the coordinator lost the worker or its
			// toolchains changed.
			hbCtx, cancelHeartbeat := context.WithCancel(context.Background())
			defer cancelHeartbeat()
			go func() {
				<-stopHeartbeatCh
				cancelHeartbeat()
			}()
			go heartbeat.Run(hbCtx, heartbeat.Config{
				Coordinator:      cli,
				Worker:           srv,
				WorkerID:         resp.AssignedWorkerId,
				AuthToken:        token,
				Address:          workerAddr,
				Interval:         time.Duration(resp.HeartbeatIntervalSeconds) * time.Second,
				RefreshEvery:     capabilityRefresh,
				ApplyUsagePolicy: applyUsagePolicy,
			})

			// Live CPU/memory for the dashboard's per-worker charts.
			go runUsageReporter(cli, workerID, token, usageInterval, cfg.OwnerGuard, stopHeartbeatCh)

			select {
			case sig := <-sigCh:
				stopHeartbeat()
				log.Info().Str("signal", sig.String()).Msg("Received shutdown signal")
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				metricsServer.Shutdown(ctx)
				srv.Stop()
				return nil
			case err := <-errCh:
				stopHeartbeat()
				return fmt.Errorf("server error: %w", err)
			}
		},
	}

	serveCmd.Flags().Int("port", 50052, "Worker gRPC port")
	serveCmd.Flags().Int("http-port", 9090, "Worker HTTP/metrics port")
	serveCmd.Flags().String("coordinator", "", "Coordinator address (empty for mDNS auto-discovery)")
	serveCmd.Flags().Bool("require-lease", false, "Only run compiles the coordinator scheduled on this worker (a lease signed with --token); needs --token")
	serveCmd.Flags().Duration("capability-refresh", heartbeat.DefaultRefresh, "How often to re-detect installed toolchains (compilers, Rust, Node, Flutter, Unity) and re-register when they change (0 disables)")
	serveCmd.Flags().Duration("usage-interval", defaultUsageInterval, "How often to report CPU/memory use to the coordinator (0 disables)")
	serveCmd.Flags().String("worker-id", "", "Unique worker identity (default: worker-<hostname>; REQUIRED when several workers share a hostname)")
	serveCmd.Flags().String("advertise-address", "", "Address to advertise to coordinator (default: hostname:port)")
	serveCmd.Flags().String("token", "", "Authentication token")
	serveCmd.Flags().Int("max-parallel", 0, "Max parallel tasks (0 = auto)")
	serveCmd.Flags().Bool("local-usage-policy", false, "Keep the local CPU policy when the coordinator publishes an override")
	serveCmd.Flags().Float64("limit-usage", 0, "Refuse new work while other programs (the machine owner's) use this percent of the CPU or more, e.g. 80 (0 disables)")
	serveCmd.Flags().Float64("resume-usage", 0, "Accept work again below this CPU percentage (0 = limit minus 15 points, with a floor of half the limit)")
	serveCmd.Flags().Duration("yield-after", 2*time.Minute, "Give a running Flutter/Unity build back once the owner has needed the machine this long, with --limit-usage (0 never)")
	serveCmd.Flags().Duration("build-stall-timeout", 5*time.Minute, "Give a Flutter/Unity build back to the coordinator, to re-run elsewhere, after this long without output or CPU use (0 disables)")
	serveCmd.Flags().Duration("discovery-timeout", 10*time.Second, "mDNS discovery timeout")
	serveCmd.Flags().String("tls-cert", "", "Path to TLS certificate file (PEM format)")
	serveCmd.Flags().String("tls-key", "", "Path to TLS private key file (PEM format)")
	serveCmd.Flags().String("tls-ca", "", "Path to CA certificate for client verification (mTLS)")
	serveCmd.Flags().String("deps-cache-dir", defaultDepsCacheDir(), "Keep dependency layers (node_modules) received for TypeScript builds here, so each is transferred once")
	serveCmd.Flags().Int64("deps-cache-max-mb", 10240, "Dependency layer cache size in MiB; least recently used layers are evicted beyond it")
	serveCmd.Flags().String("project-store-dir", defaultCacheSubdir("projects"), "Keep the files of direct project builds (Flutter, Unity, tsc, rustc, plugin builders) here by content, so a rebuild receives only changed files (empty disables direct project builds)")
	serveCmd.Flags().Int64("project-store-max-mb", 20480, "Project store size in MiB; least recently used files and outputs are evicted beyond it")
	serveCmd.Flags().Int64("max-project-mb", 10240, "Largest project one direct build may send, in MiB")
	serveCmd.Flags().String("gradle-cache-url", "", "Gradle remote build cache for Flutter builds, e.g. http://<coordinator>:8080/cache/gradle/ (env HG_GRADLE_CACHE_URL; empty disables)")
	serveCmd.Flags().String("builder-dir", "", "Directory containing plugin builder executables (hg-exec-<id>)")
	serveCmd.Flags().String("docker-image-x86", "", "Override compile image for x86_64 targets (default: dockcross/linux-x64)")
	serveCmd.Flags().String("docker-image-arm64", "", "Override compile image for arm64 targets (default: dockcross/linux-arm64)")
	serveCmd.Flags().String("docker-image-x86-cc", "", "Compiler command inside the x86_64 image (e.g. a prefixed cross gcc; empty keeps the client's compiler)")
	serveCmd.Flags().String("docker-image-arm64-cc", "", "Compiler command inside the arm64 image (e.g. aarch64-linux-gnu-gcc; empty keeps the client's compiler)")
	serveCmd.Flags().Bool("tls-require-client-cert", false, "Require client certificates (mTLS)")
	serveCmd.Flags().Bool("tracing-enable", false, "Enable OpenTelemetry tracing")
	serveCmd.Flags().String("tracing-endpoint", "localhost:4317", "OTLP gRPC endpoint")
	serveCmd.Flags().Float64("tracing-sample-rate", 0.1, "Tracing sample rate (0.0-1.0)")
	serveCmd.Flags().Bool("tracing-insecure", true, "Use insecure connection for tracing")
	serveCmd.Flags().String("tracing-service-name", "hybridgrid-worker", "Service name in traces")
	serveCmd.Flags().Duration("tracing-timeout", 10*time.Second, "Timeout for OTLP exports")
	serveCmd.Flags().Int("tracing-batch-size", 512, "Max spans to batch before export")

	rootCmd.AddCommand(versionCmd, serveCmd)

	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// getOutboundIP returns the preferred outbound IP for reaching the target address.
// This finds which local IP would be used to connect to the coordinator.
func getOutboundIP(target string) string {
	// #nosec G704 -- false positive: target is the operator-supplied --coordinator address, not request data, and dialing UDP only selects a route and local address; no packet is sent.
	conn, err := net.DialTimeout("udp", target, 2*time.Second)
	if err != nil {
		return ""
	}
	defer conn.Close()

	localAddr := conn.LocalAddr().(*net.UDPAddr)
	return localAddr.IP.String()
}

// defaultDepsCacheDir is <user cache dir>/hybridgrid/deps.
func defaultDepsCacheDir() string {
	return defaultCacheSubdir("deps")
}

// defaultCacheSubdir is <user cache dir>/hybridgrid/<name>.
func defaultCacheSubdir(name string) string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "hybridgrid", name)
}
