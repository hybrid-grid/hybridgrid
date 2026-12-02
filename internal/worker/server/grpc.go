package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	otelcodes "go.opentelemetry.io/otel/codes"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/blobcache"
	"github.com/h3nr1-d14z/hybridgrid/internal/capability"
	"github.com/h3nr1-d14z/hybridgrid/internal/depslayer"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/interceptors"
	"github.com/h3nr1-d14z/hybridgrid/internal/observability/tracing"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/lease"
	hgtls "github.com/h3nr1-d14z/hybridgrid/internal/security/tls"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/builders"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/cas"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/executor"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/ownerguard"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

// Config holds the worker gRPC server configuration.
type Config struct {
	CoordinatorAddr string
	Port            int
	MaxConcurrent   int
	DefaultTimeout  time.Duration
	// BuildStallTimeout gives a Flutter or Unity build back to the
	// coordinator, to be re-run elsewhere, when it shows no progress (no
	// output, no CPU use) for this long. Zero disables it.
	BuildStallTimeout time.Duration
	// OwnerGuard, when set, makes the worker step aside while the machine's
	// owner needs it (--limit-usage): new work is refused and long builds
	// are given back. Nil disables it.
	OwnerGuard      *ownerguard.Guard
	TLS             hgtls.Config
	Tracing         tracing.Config
	EnableRequestID bool

	// Builders is the plugin-builder registry discovered from
	// --builder-dir. May be nil: the worker then serves no custom
	// builders (requests name one fail with a clear message).
	Builders *builders.Registry

	// DockerImages overrides the default per-arch Docker compile images
	// (nil keeps the dockcross defaults). Lets an operator pin the
	// exact toolchain version clients expect, e.g. --docker-image-x86.
	DockerImages map[pb.Architecture]string

	// DockerToolchains overrides the compiler command run inside the
	// image per target arch, e.g. --docker-image-arm64-cc
	// aarch64-linux-gnu-gcc for cross images whose plain gcc targets
	// the host. Empty keeps the client-requested compiler.
	DockerToolchains map[pb.Architecture]string

	// LeaseKey is the cluster auth token the coordinator signs leases
	// with. RequireLease makes Compile refuse requests without a valid
	// lease for this worker, so in direct mode only compiles the
	// coordinator scheduled here run (see internal/security/lease).
	LeaseKey     string
	RequireLease bool

	// GradleCache points Flutter builds at the coordinator's shared
	// Gradle remote build cache (zero value: off).
	GradleCache executor.GradleCache

	// DepsCacheDir keeps dependency layers (node_modules) received from
	// the coordinator, so each is transferred to this machine once.
	// Empty uses a directory under the system temp dir.
	DepsCacheDir string
	// DepsCacheMaxBytes bounds DepsCacheDir; the least recently used
	// layers are evicted beyond it (<= 0: unlimited).
	DepsCacheMaxBytes int64

	// ProjectStoreDir holds the content store of direct project builds
	// (blobs/) and their build directories (builds/). Empty disables
	// direct project builds: clients then send whole archives through
	// the coordinator.
	ProjectStoreDir string
	// ProjectStoreMaxBytes bounds the content store (<= 0: unlimited).
	ProjectStoreMaxBytes int64
	// MaxProjectBytes bounds one direct build's files (<= 0: unlimited).
	MaxProjectBytes int64
}

// maxGRPCMessageSize matches the coordinator's limit: build requests
// carry the whole source archive and responses the whole artifact
// archive, both far beyond gRPC's 4 MiB default.
const maxGRPCMessageSize = 512 * 1024 * 1024

func messageSizeOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.MaxRecvMsgSize(maxGRPCMessageSize),
		grpc.MaxSendMsgSize(maxGRPCMessageSize),
	}
}

// DefaultConfig returns sensible defaults.
func DefaultConfig() Config {
	return Config{
		Port:            50052,
		MaxConcurrent:   4,
		DefaultTimeout:  120 * time.Second,
		EnableRequestID: true,

		BuildStallTimeout: 5 * time.Minute,
	}
}

// Server implements the worker gRPC server.
type Server struct {
	pb.UnimplementedBuildServiceServer

	config       Config
	server       *grpc.Server
	executor     *executor.Manager
	capabilities *pb.WorkerCapabilities
	// capsMu guards capabilities once the worker runs (RefreshCapabilities).
	capsMu   sync.Mutex
	builders *builders.Registry
	deps     *blobcache.Cache
	// projects is the content store of direct project builds (nil:
	// disabled); buildsDir holds their build directories.
	projects  *cas.Store
	buildsDir string
	storeLock *os.File

	activeTasks  int64
	totalTasks   int64
	successTasks int64
	failedTasks  int64
	totalTimeMs  int64
}

// New creates a new worker gRPC server.
func New(cfg Config) *Server {
	caps := capability.Detect()
	// Set max parallel tasks from config
	caps.MaxParallelTasks = int32(cfg.MaxConcurrent)

	mgr := executor.NewManager(caps.NativeArch, caps.DockerAvailable, cfg.DockerImages, cfg.DockerToolchains)
	mgr.SetFlutterGradleCache(cfg.GradleCache)
	srv := &Server{
		config:       cfg,
		capabilities: caps,
		executor:     mgr,
		builders:     cfg.Builders,
		deps:         newDepsCache(cfg),
	}
	srv.enableProjectStore()
	return srv
}

func newDepsCache(cfg Config) *blobcache.Cache {
	dir := cfg.DepsCacheDir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "hybridgrid-deps")
	}
	c, err := blobcache.New(blobcache.Config{Dir: dir, MaxTotalBytes: cfg.DepsCacheMaxBytes})
	if err != nil {
		log.Warn().Err(err).Str("dir", dir).Msg("Dependency layer cache disabled; builds needing node_modules will fail")
		return nil
	}
	return c
}

// resolveDeps stores the request's dependency layer when it carries
// one and returns an opener for it. A layer named only by hash that is
// not cached here yields FailedPrecondition, which the coordinator
// answers by resending the request with the layer attached.
func (s *Server) resolveDeps(req *pb.BuildRequest) (func() (io.ReadCloser, error), error) {
	hash := req.GetDepsHash()
	if hash == "" {
		return nil, nil
	}
	if s.deps == nil {
		return nil, status.Error(codes.Unavailable, "dependency layer cache unavailable on this worker")
	}
	if len(req.GetDepsArchive()) > 0 {
		if err := s.deps.Put(hash, bytes.NewReader(req.GetDepsArchive())); err != nil {
			return nil, status.Errorf(codes.Internal, "failed to store dependency layer: %v", err)
		}
	} else if !s.deps.Has(hash) {
		return nil, status.Error(codes.FailedPrecondition, depslayer.MissingMessage)
	}
	return func() (io.ReadCloser, error) {
		f, _, err := s.deps.Open(hash)
		return f, err
	}, nil
}

// Capabilities returns the worker's capabilities. Callers may set the
// identity fields (WorkerId, Version, ...) before the server starts; once
// it runs, read them through CapabilitiesSnapshot.
func (s *Server) Capabilities() *pb.WorkerCapabilities {
	return s.capabilities
}

// CapabilitiesSnapshot returns a copy of the capabilities to advertise,
// safe to use while RefreshCapabilities runs.
func (s *Server) CapabilitiesSnapshot() *pb.WorkerCapabilities {
	s.capsMu.Lock()
	defer s.capsMu.Unlock()
	return proto.Clone(s.capabilities).(*pb.WorkerCapabilities)
}

// RefreshCapabilities re-detects the installed toolchains (C/C++, Go,
// Rust, Node.js, Flutter, Unity) and reports whether any changed, e.g. an
// SDK was installed or a compiler upgraded since the worker started.
// Hardware, architecture and Docker availability are kept from startup:
// the executors were built for them.
func (s *Server) RefreshCapabilities() bool {
	return s.refreshCapabilities(capability.Detect())
}

func (s *Server) refreshCapabilities(fresh *pb.WorkerCapabilities) bool {
	s.capsMu.Lock()
	defer s.capsMu.Unlock()
	next := proto.Clone(s.capabilities).(*pb.WorkerCapabilities)
	next.Cpp = fresh.Cpp
	next.Go = fresh.Go
	next.Rust = fresh.Rust
	next.Nodejs = fresh.Nodejs
	next.Flutter = fresh.Flutter
	next.Unity = fresh.Unity
	if proto.Equal(next, s.capabilities) {
		return false
	}
	// Update in place: callers hold the pointer from Capabilities().
	s.capabilities.Cpp = next.Cpp
	s.capabilities.Go = next.Go
	s.capabilities.Rust = next.Rust
	s.capabilities.Nodejs = next.Nodejs
	s.capabilities.Flutter = next.Flutter
	s.capabilities.Unity = next.Unity
	return true
}

// BuilderVersions returns the per-builder content hash map for
// capabilities advertisement.
func (s *Server) BuilderVersions() map[string]string {
	if s.builders == nil {
		return nil
	}
	return s.builders.Versions()
}

// Start starts the gRPC server.
func (s *Server) Start() error {
	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", s.config.Port))
	if err != nil {
		return fmt.Errorf("failed to listen: %w", err)
	}

	opts := messageSizeOptions()

	// Add TLS credentials if configured
	if s.config.TLS.Enabled {
		creds, err := hgtls.ServerCredentials(s.config.TLS)
		if err != nil {
			return fmt.Errorf("failed to load TLS credentials: %w", err)
		}
		if creds != nil {
			opts = append(opts, grpc.Creds(creds))
			log.Info().
				Bool("mtls", s.config.TLS.RequireClientCert).
				Str("min_version", s.config.TLS.MinVersionName()).
				Msg("TLS enabled for worker gRPC server")
		}
	}

	// Add tracing interceptors if enabled
	if s.config.Tracing.Enable {
		opts = append(opts, tracing.ServerOptions()...)
		log.Info().Msg("OpenTelemetry tracing enabled for worker gRPC server")
	}

	// Add request ID interceptors if enabled
	if s.config.EnableRequestID {
		opts = append(opts,
			grpc.UnaryInterceptor(interceptors.UnaryRequestIDInterceptor()),
			grpc.StreamInterceptor(interceptors.StreamRequestIDInterceptor()),
		)
		log.Info().Msg("Request ID interceptor enabled for worker gRPC server")
	}

	s.server = grpc.NewServer(opts...)
	pb.RegisterBuildServiceServer(s.server, s)

	log.Info().Int("port", s.config.Port).Msg("Worker gRPC server starting")
	return s.server.Serve(lis)
}

// Stop gracefully stops the server and releases resources.
func (s *Server) Stop() {
	if s.server != nil {
		s.server.GracefulStop()
	}
	if s.executor != nil {
		s.executor.Close()
	}
}

// Handshake is not used by workers (they connect to coordinator).
func (s *Server) Handshake(ctx context.Context, req *pb.HandshakeRequest) (*pb.HandshakeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "workers don't handle handshakes")
}

// Compile handles compilation requests.
func (s *Server) Compile(ctx context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
	start := time.Now()

	// Start tracing span for compilation
	ctx, span := tracing.StartSpan(ctx, "worker.Compile",
		tracing.WithCompileAttributes(req.TaskId, req.Compiler, req.TargetArch.String(), len(req.PreprocessedSource)+len(req.RawSource)),
	)
	defer span.End()

	if req.TaskId == "" {
		span.SetStatus(otelcodes.Error, "task_id required")
		return nil, status.Error(codes.InvalidArgument, "task_id required")
	}

	if err := s.checkLease(req); err != nil {
		span.SetStatus(otelcodes.Error, "lease rejected")
		log.Warn().Err(err).Str("task_id", req.TaskId).Msg("Compile rejected: no valid lease")
		return nil, status.Errorf(codes.PermissionDenied, "compile not scheduled here: %v", err)
	}

	if s.config.OwnerGuard.Busy() {
		// A capacity rejection: the coordinator tries another worker.
		span.SetStatus(otelcodes.Error, "owner busy")
		return nil, status.Error(codes.ResourceExhausted, "the machine's owner needs it")
	}

	// Check concurrency limit
	active := atomic.AddInt64(&s.activeTasks, 1)
	defer atomic.AddInt64(&s.activeTasks, -1)

	if active > int64(s.config.MaxConcurrent) {
		span.SetStatus(otelcodes.Error, "too many concurrent tasks")
		return nil, status.Error(codes.ResourceExhausted, "too many concurrent tasks")
	}

	atomic.AddInt64(&s.totalTasks, 1)

	log.Debug().
		Str("task_id", req.TaskId).
		Str("compiler", req.Compiler).
		Str("target_arch", req.TargetArch.String()).
		Msg("Starting compilation")

	// Determine timeout
	timeout := s.config.DefaultTimeout
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}

	// Create context with timeout
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Build executor request
	execReq := &executor.Request{
		TaskID:             req.TaskId,
		Compiler:           req.Compiler,
		Args:               req.CompilerArgs,
		PreprocessedSource: req.PreprocessedSource,
		TargetArch:         req.TargetArch,
		Timeout:            timeout,
		// Cross-compilation mode fields
		RawSource:      req.RawSource,
		SourceFilename: req.SourceFilename,
		IncludeFiles:   req.IncludeFiles,
		IncludePaths:   req.IncludePaths,
		// Client info for OS-aware executor selection
		ClientOs: req.ClientOs,
	}

	// Execute compilation with tracing
	tracing.AddEvent(ctx, "executor.start")
	result, err := s.executor.Execute(execCtx, execReq)
	if err != nil {
		atomic.AddInt64(&s.failedTasks, 1)
		span.SetStatus(otelcodes.Error, err.Error())
		tracing.RecordError(ctx, err)
		log.Error().Err(err).Str("task_id", req.TaskId).Msg("Compilation execution error")
		if execCtx.Err() == nil {
			// The executor could not run the compile at all — compiler
			// not found, Docker unavailable or image missing, temp-dir
			// or sandbox setup failed. That is this worker's problem,
			// not the source's, and must not look like a compile error
			// (a FAILED response with exit code 1, which is what gcc
			// itself reports): FailedPrecondition lets the coordinator
			// retry the compile on another worker.
			return nil, status.Errorf(codes.FailedPrecondition, "worker cannot execute compile: %v", err)
		}
		// Compile timeout or client cancellation: not a worker fault.
		return &pb.CompileResponse{
			Status:   pb.TaskStatus_STATUS_FAILED,
			ExitCode: 1,
			Stderr:   fmt.Sprintf("execution error: %v", err),
		}, nil
	}

	compilationTime := time.Since(start)
	atomic.AddInt64(&s.totalTimeMs, compilationTime.Milliseconds())

	span.SetAttributes(
		tracing.AttrCompileMs.Int64(compilationTime.Milliseconds()),
		tracing.AttrExitCode.Int(int(result.ExitCode)),
		tracing.AttrObjectSize.Int(len(result.ObjectCode)),
	)

	resp := &pb.CompileResponse{
		ObjectFile:        result.ObjectCode,
		Stdout:            result.Stdout,
		Stderr:            result.Stderr,
		ExitCode:          result.ExitCode,
		CompilationTimeMs: compilationTime.Milliseconds(),
	}

	if result.Success {
		resp.Status = pb.TaskStatus_STATUS_COMPLETED
		atomic.AddInt64(&s.successTasks, 1)
		span.SetStatus(otelcodes.Ok, "compilation succeeded")
		log.Debug().
			Str("task_id", req.TaskId).
			Dur("duration", compilationTime).
			Int("output_size", len(result.ObjectCode)).
			Msg("Compilation succeeded")
	} else {
		resp.Status = pb.TaskStatus_STATUS_FAILED
		atomic.AddInt64(&s.failedTasks, 1)
		span.SetStatus(otelcodes.Error, "compilation failed")
		log.Debug().
			Str("task_id", req.TaskId).
			Dur("duration", compilationTime).
			Int32("exit_code", result.ExitCode).
			Msg("Compilation failed")
	}

	return resp, nil
}

func (s *Server) Build(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
	return s.build(ctx, req, buildInput{})
}

// buildInput is where a direct project build's sources are and where its
// outputs go; the zero value means the request's source archive in and
// the response's artifacts out.
type buildInput struct {
	sourceDir   string
	outputsFile string
}

func (s *Server) build(ctx context.Context, req *pb.BuildRequest, in buildInput) (*pb.BuildResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "build request required")
	}
	if req.TaskId == "" {
		return nil, status.Error(codes.InvalidArgument, "task_id required")
	}
	if err := s.checkBuildCapacity(); err != nil {
		return nil, err
	}
	if req.CustomBuilder != "" {
		return s.handleCustomBuild(ctx, req, in)
	}

	var flutterConfig *pb.FlutterConfig
	var unityConfig *pb.UnityConfig
	var nodeConfig *pb.NodeConfig
	var rustConfig *pb.RustConfig
	switch req.BuildType {
	case pb.BuildType_BUILD_TYPE_FLUTTER:
		flutterConfig = req.GetFlutterConfig()
		if flutterConfig == nil {
			return nil, status.Error(codes.InvalidArgument, "flutter_config required")
		}
	case pb.BuildType_BUILD_TYPE_UNITY:
		unityConfig = req.GetUnityConfig()
		if unityConfig == nil {
			return nil, status.Error(codes.InvalidArgument, "unity_config required")
		}
	case pb.BuildType_BUILD_TYPE_NODEJS:
		nodeConfig = req.GetNodeConfig()
		if nodeConfig == nil || nodeConfig.GetTscProject() == "" {
			return nil, status.Error(codes.InvalidArgument, "node_config.tsc_project required")
		}
	case pb.BuildType_BUILD_TYPE_RUST:
		rustConfig = req.GetRustConfig()
		if rustConfig == nil || len(rustConfig.GetRustcArgs()) == 0 {
			return nil, status.Error(codes.InvalidArgument, "rust_config.rustc_args required")
		}
	default:
		return nil, status.Error(codes.Unimplemented, "use Compile for compilation tasks")
	}

	openDeps, err := s.resolveDeps(req)
	if err != nil {
		return nil, err
	}

	active := atomic.AddInt64(&s.activeTasks, 1)
	defer atomic.AddInt64(&s.activeTasks, -1)

	if active > int64(s.config.MaxConcurrent) {
		return nil, status.Error(codes.ResourceExhausted, "too many concurrent tasks")
	}

	atomic.AddInt64(&s.totalTasks, 1)

	timeout := s.config.DefaultTimeout
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	result, err := s.executor.Execute(execCtx, &executor.Request{
		TaskID:          req.TaskId,
		BuildID:         req.BuildId,
		CoordinatorAddr: s.config.CoordinatorAddr,
		BuildType:       req.BuildType,
		TargetPlatform:  req.TargetPlatform,
		FlutterConfig:   flutterConfig,
		UnityConfig:     unityConfig,
		NodeConfig:      nodeConfig,
		RustConfig:      rustConfig,
		OpenDeps:        openDeps,
		SourceArchive:   req.SourceArchive,
		SourceDir:       in.sourceDir,
		OutputsFile:     in.outputsFile,
		TimeoutSeconds:  req.TimeoutSeconds,
		Timeout:         timeout,
		Progress:        s.buildWatch(),
	})
	if err != nil {
		atomic.AddInt64(&s.failedTasks, 1)
		if errors.Is(err, progress.ErrGiveBack) {
			log.Warn().Err(err).Str("task_id", req.TaskId).Msg("Giving the build back to the coordinator")
			return nil, giveback.New(givebackReason(err), err.Error())
		}
		if rustConfig != nil {
			// The rustc wrapper must tell a compile error (a response)
			// from not being able to compile here (an error), which it
			// answers by compiling locally.
			if errors.Is(err, executor.ErrRustcMismatch) {
				return nil, status.Error(codes.FailedPrecondition, err.Error())
			}
			return nil, status.Errorf(codes.Internal, "rustc task failed on worker: %v", err)
		}
		return &pb.BuildResponse{
			Status:   pb.TaskStatus_STATUS_FAILED,
			ExitCode: 1,
			Stderr:   fmt.Sprintf("execution error: %v", err),
		}, nil
	}

	buildTime := time.Since(start)
	atomic.AddInt64(&s.totalTimeMs, buildTime.Milliseconds())

	resp := &pb.BuildResponse{
		Status:       pb.TaskStatus_STATUS_FAILED,
		Artifacts:    result.ArtifactArchive,
		ArtifactList: result.Artifacts,
		ExitCode:     result.ExitCode,
		Stdout:       result.Stdout,
		Stderr:       result.Stderr,
		BuildTimeMs:  buildTime.Milliseconds(),
	}

	if result.Success {
		resp.Status = pb.TaskStatus_STATUS_COMPLETED
		atomic.AddInt64(&s.successTasks, 1)
	} else {
		atomic.AddInt64(&s.failedTasks, 1)
	}

	return resp, nil
}

// handleCustomBuild runs a plugin-builder build: extract the source
// archive into a fresh work directory, execute the hg-exec-<id> plugin
// with the task JSON on stdin, and archive the plugin's declared
// outputs back as the response artifacts. The plugin's stderr is the
// console text; its stdout carries the structured result JSON.
func (s *Server) handleCustomBuild(ctx context.Context, req *pb.BuildRequest, in buildInput) (*pb.BuildResponse, error) {
	if s.builders == nil {
		return nil, status.Error(codes.Unimplemented, fmt.Sprintf("worker has no plugin builders configured (requested %q)", req.CustomBuilder))
	}
	b, ok := s.builders.Get(req.CustomBuilder)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "unknown plugin builder %q on this worker", req.CustomBuilder)
	}

	active := atomic.AddInt64(&s.activeTasks, 1)
	defer atomic.AddInt64(&s.activeTasks, -1)

	if active > int64(s.config.MaxConcurrent) {
		return nil, status.Error(codes.ResourceExhausted, "too many concurrent tasks")
	}

	atomic.AddInt64(&s.totalTasks, 1)

	timeout := s.config.DefaultTimeout
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds) * time.Second
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	workDir := in.sourceDir
	if workDir == "" {
		var err error
		workDir, err = os.MkdirTemp("", "hg-builder-")
		if err != nil {
			atomic.AddInt64(&s.failedTasks, 1)
			return &pb.BuildResponse{
				Status:   pb.TaskStatus_STATUS_FAILED,
				ExitCode: 1,
				Stderr:   fmt.Sprintf("failed to create work directory: %v", err),
			}, nil
		}
		defer os.RemoveAll(workDir)
	}

	if err := executor.ExtractSourceArchive(workDir, req.SourceArchive); err != nil {
		atomic.AddInt64(&s.failedTasks, 1)
		return &pb.BuildResponse{
			Status:   pb.TaskStatus_STATUS_FAILED,
			ExitCode: 1,
			Stderr:   fmt.Sprintf("failed to extract source archive: %v", err),
		}, nil
	}

	custom := req.GetCustomConfig()
	task := builders.Task{
		TaskID:    req.TaskId,
		BuildID:   req.BuildId,
		BuilderID: b.ID,
		WorkDir:   workDir,
		TimeoutMs: timeout.Milliseconds(),
	}
	if custom != nil {
		task.Args = custom.GetArgs()
		task.Env = custom.GetEnv()
	}

	start := time.Now()
	result, console, runErr := b.Run(execCtx, task)
	buildTime := time.Since(start)
	atomic.AddInt64(&s.totalTimeMs, buildTime.Milliseconds())

	resp := &pb.BuildResponse{
		Status:      pb.TaskStatus_STATUS_FAILED,
		ExitCode:    1,
		Stdout:      console,
		BuildTimeMs: buildTime.Milliseconds(),
	}

	if runErr != nil {
		atomic.AddInt64(&s.failedTasks, 1)
		resp.Stderr = fmt.Sprintf("builder execution error: %v", runErr)
		return resp, nil
	}

	if !result.Success {
		atomic.AddInt64(&s.failedTasks, 1)
		errText := result.Error
		if errText == "" {
			errText = strings.TrimSpace(console)
			if len(errText) > 1024 {
				errText = errText[len(errText)-1024:]
			}
		}
		resp.Stderr = errText
		return resp, nil
	}

	if len(result.Outputs) > 0 {
		archiveBytes, artifactList, err := archiveBuilderOutputs(in.outputsFile, workDir, result.Outputs)
		if err != nil {
			atomic.AddInt64(&s.failedTasks, 1)
			resp.Stderr = fmt.Sprintf("failed to collect builder outputs: %v", err)
			return resp, nil
		}
		resp.Artifacts = archiveBytes
		resp.ArtifactList = artifactList
	}

	resp.Status = pb.TaskStatus_STATUS_COMPLETED
	resp.ExitCode = 0
	atomic.AddInt64(&s.successTasks, 1)
	return resp, nil
}

// StreamBuild is not implemented for workers.
func (s *Server) StreamBuild(stream pb.BuildService_StreamBuildServer) error {
	return status.Error(codes.Unimplemented, "stream build not supported by workers")
}

// HealthCheck returns worker health status.
func (s *Server) HealthCheck(ctx context.Context, req *pb.HealthRequest) (*pb.HealthResponse, error) {
	active := atomic.LoadInt64(&s.activeTasks)
	healthy := active < int64(s.config.MaxConcurrent)

	return &pb.HealthResponse{
		Healthy:     healthy,
		ActiveTasks: int32(active),
		QueuedTasks: 0,
	}, nil
}

// GetWorkerStatus returns this worker's status.
func (s *Server) GetWorkerStatus(ctx context.Context, req *pb.WorkerStatusRequest) (*pb.WorkerStatusResponse, error) {
	total := atomic.LoadInt64(&s.totalTasks)
	success := atomic.LoadInt64(&s.successTasks)
	avgTime := int64(0)
	if success > 0 {
		avgTime = atomic.LoadInt64(&s.totalTimeMs) / success
	}

	info := &pb.WorkerStatusResponse_WorkerInfo{
		WorkerId:            s.capabilities.WorkerId,
		Host:                s.capabilities.Hostname,
		NativeArch:          s.capabilities.NativeArch,
		CpuCores:            s.capabilities.CpuCores,
		MemoryBytes:         s.capabilities.MemoryBytes,
		ActiveTasks:         int32(atomic.LoadInt64(&s.activeTasks)),
		TotalTasksCompleted: total,
		AvgLatencyMs:        float32(avgTime),
	}

	return &pb.WorkerStatusResponse{
		Workers:        []*pb.WorkerStatusResponse_WorkerInfo{info},
		TotalWorkers:   1,
		HealthyWorkers: 1,
	}, nil
}

// GetWorkersForBuild not applicable for workers.
func (s *Server) GetWorkersForBuild(ctx context.Context, req *pb.WorkersForBuildRequest) (*pb.WorkersForBuildResponse, error) {
	return nil, status.Error(codes.Unimplemented, "not applicable for workers")
}

// checkLease enforces RequireLease: the request must carry a lease the
// coordinator signed for this task on this worker.
func (s *Server) checkLease(req *pb.CompileRequest) error {
	return s.checkTaskLease(req.GetTaskId(), req.GetLease())
}

// checkTaskLease enforces RequireLease for any call naming a task.
func (s *Server) checkTaskLease(taskID, signed string) error {
	if !s.config.RequireLease {
		return nil
	}
	return lease.Verify([]byte(s.config.LeaseKey), signed, taskID, s.workerID(), time.Now())
}

func (s *Server) workerID() string {
	s.capsMu.Lock()
	defer s.capsMu.Unlock()
	return s.capabilities.GetWorkerId()
}
