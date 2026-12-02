package build

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/cache"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/fallback"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/taskid"
	"github.com/h3nr1-d14z/hybridgrid/internal/compiler"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/workerfailure"
	"github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
	"github.com/h3nr1-d14z/hybridgrid/internal/toolchain"
)

// Service handles distributed compilation with preprocessing and caching.
type Service struct {
	cache        *cache.Store
	client       *client.Client
	fallback     *fallback.LocalFallback
	preprocessor *compiler.Preprocessor
	verbose      bool
	maxRetries   int
	retryDelay   time.Duration

	// probeIdentity reports the identity of the compiler that preprocesses
	// for this process; identityDir is where its result is cached on disk
	// ("" disables the disk cache). See compilerIdentity.
	probeIdentity func(ctx context.Context, compiler, cacheDir string) (toolchain.Identity, error)
	identityDir   string

	// hedgeDir holds the lock files that bound concurrent local hedges
	// across hgbuild processes ("" disables hedging); see hedge.go.
	hedgeDir string
}

// Config holds build service configuration.
type Config struct {
	DisableCache    bool
	CacheDir        string
	CacheMaxSize    int64
	CacheTTLHours   int
	CoordinatorAddr string
	Insecure        bool
	Timeout         time.Duration
	FallbackEnabled bool
	Verbose         bool
	MaxRetries      int           // Max retries for transient failures
	RetryDelay      time.Duration // Initial delay between retries
}

// defaultCacheDir is <home>/.hybridgrid/cache. When the home directory cannot
// be resolved (on Windows: %USERPROFILE% unset, e.g. a service or a scrubbed
// environment) the old code joined onto "" and silently used a cache relative
// to the current directory, which differs per make subdirectory and so never
// hits. Fall back to an absolute per-user location and say so.
func defaultCacheDir() string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return filepath.Join(home, ".hybridgrid", "cache")
	}
	base, cacheErr := os.UserCacheDir()
	if cacheErr != nil || base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "hybridgrid", "cache")
	log.Warn().Err(err).Str("cache_dir", dir).Msg("Cannot resolve home directory, using fallback cache directory")
	return dir
}

// DefaultConfig returns sensible defaults.
func DefaultConfig() Config {
	return Config{
		CacheDir:        defaultCacheDir(),
		CacheMaxSize:    10 * 1024, // 10GB, in megabytes — cache.NewStore takes MB
		CacheTTLHours:   168,       // 1 week
		CoordinatorAddr: "localhost:9000",
		Insecure:        true,
		Timeout:         5 * time.Minute,
		FallbackEnabled: true,
		Verbose:         false,
		MaxRetries:      3,
		RetryDelay:      100 * time.Millisecond,
	}
}

// New creates a new build service.
func New(cfg Config) (*Service, error) {
	// Initialize cache
	var cacheStore *cache.Store
	if !cfg.DisableCache {
		var err error
		cacheStore, err = cache.NewStore(cfg.CacheDir, cfg.CacheMaxSize, cfg.CacheTTLHours)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to initialize cache, continuing without cache")
			cacheStore = nil
		}
	}

	if cfg.Verbose {
		// Two runs' -v logs can then be diffed in the field: a different
		// directory here is the first thing to rule out for "never hits".
		log.Info().
			Str("cache_dir", cfg.CacheDir).
			Bool("cache_enabled", cacheStore != nil).
			Msg("[cache] Cache directory")
	}

	// Initialize preprocessor
	preprocessor := compiler.NewPreprocessor(compiler.DefaultPreprocessorConfig())

	// Initialize local fallback
	fb := fallback.New(fallback.Config{
		Enabled:    cfg.FallbackEnabled,
		MaxTimeout: cfg.Timeout,
	})

	identityDir := cfg.CacheDir
	if cfg.DisableCache {
		identityDir = ""
	}
	return &Service{
		cache:         cacheStore,
		preprocessor:  preprocessor,
		fallback:      fb,
		verbose:       cfg.Verbose,
		maxRetries:    cfg.MaxRetries,
		retryDelay:    cfg.RetryDelay,
		probeIdentity: toolchain.ProbeCached,
		identityDir:   identityDir,
		hedgeDir:      filepath.Join(cfg.CacheDir, "hedge"),
	}, nil
}

// SetClient sets the gRPC client for remote compilation.
func (s *Service) SetClient(c *client.Client) {
	s.client = c
}

// Close closes the build service.
func (s *Service) Close() error {
	// Persist hit counters: this process exits right after one compile, so
	// without a flush the cache stats would never see its hits.
	if s.cache != nil {
		if err := s.cache.Close(); err != nil {
			// Not fatal for the compile, but the hit counters and index
			// entries of this process are lost: say so (shows without -v).
			log.Warn().Err(err).Msg("Failed to persist cache index")
		}
	}
	if s.client != nil {
		return s.client.Close()
	}
	return nil
}

// Request represents a build request.
type Request struct {
	TaskID string
	// BuildID groups this compile with the other translation units of one
	// logical build (HG_BUILD_ID). Empty means "not part of a build".
	BuildID    string
	SourceFile string
	OutputFile string
	Args       *compiler.ParsedArgs
	TargetArch pb.Architecture
	// RawCrossArch sends raw source + project includes instead of a
	// locally preprocessed .i: local preprocessing bakes this machine's
	// headers into the translation unit, silently wrong for another arch.
	RawCrossArch bool
	Timeout      time.Duration
}

// Result represents a build result.
type Result struct {
	ObjectFile      []byte
	ExitCode        int
	Stdout          string
	Stderr          string
	CacheHit        bool
	Fallback        bool
	FallbackReason  string
	Duration        time.Duration
	PreprocessTime  time.Duration
	CompilationTime time.Duration
	WorkerID        string
}

// Build compiles a source file using the distributed build system.
func (s *Service) Build(ctx context.Context, req *Request) (*Result, error) {
	startTime := time.Now()
	result := &Result{}

	// Step 1: Read raw source file (for cross-compilation support)
	rawSource, err := os.ReadFile(req.SourceFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read source file: %w", err)
	}

	// Collect project include files from -I paths
	includeFiles, err := CollectIncludeFiles(req.Args)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to collect include files, continuing without them")
		includeFiles = nil
	}

	if s.verbose {
		log.Debug().
			Str("file", req.SourceFile).
			Int("source_size", len(rawSource)).
			Int("include_files", len(includeFiles)).
			Msg("Source loaded for cross-compilation")
	}

	// Step 2: Check the cache, keyed on everything the compiler reads. A
	// same-arch compile is preprocessed first, so the key covers every
	// header the source includes (the .i is what a worker compiles
	// anyway). A raw cross-arch compile sends the raw source plus the
	// project's include files, so those are keyed instead.
	var prep *compiler.PreprocessResult
	var prepErr error
	cacheKey := ""
	if req.RawCrossArch {
		cacheKey = CacheKey(req.Args, req.TargetArch, "", rawSource, includeFiles)
	} else {
		prep, prepErr = s.preprocessor.Preprocess(ctx, req.Args, req.SourceFile)
		if prepErr == nil {
			cacheKey = CacheKey(req.Args, req.TargetArch, s.compilerID(req.Args.Compiler), prep.PreprocessedSource, nil)
		} else {
			// Without the expanded source the inputs cannot be keyed
			// safely: compile without the cache.
			log.Warn().Err(prepErr).Str("file", req.SourceFile).Msg("Preprocessing failed; compiling without the cache")
		}
	}
	if s.cache != nil && cacheKey != "" {
		if cached, ok := s.cache.GetBytes(cacheKey); ok {
			// Preprocessing above already wrote any -MD/-MF dependency
			// file; a raw cross-arch compile has not preprocessed yet.
			if req.RawCrossArch && req.Args.GeneratesDependencies() {
				if _, err := s.preprocessor.Preprocess(ctx, req.Args, req.SourceFile); err != nil {
					return nil, fmt.Errorf("failed to generate dependencies for cached object: %w", err)
				}
			}
			result.ObjectFile = cached
			result.CacheHit = true
			result.ExitCode = 0
			result.Duration = time.Since(startTime)

			// Report cache hit to coordinator (for dashboard stats)
			// Must be synchronous because process exits immediately after return
			if s.client != nil {
				// One RPC (500ms cap) carrying what the coordinator needs
				// to record the hit as a from_cache task of this build;
				// a failed report never fails the compile. The cache keeps
				// no original compile time, so the time saved is 0.
				_ = s.client.ReportCacheHits(ctx, s.buildSessionID(req), []*pb.CacheHitEntry{{
					TaskId:         req.TaskID,
					SourceFilename: filepath.Base(req.SourceFile),
					Command:        strings.TrimSpace(req.Args.Compiler + " " + strings.Join(s.buildRemoteArgs(req.Args), " ")),
				}})
			}

			if s.verbose {
				log.Info().
					Str("file", req.SourceFile).
					Str("cache_key", cacheKey).
					Msg("[cache] Cache hit")
			}
			return result, nil
		}
		if s.verbose {
			// The key is the whole story of a miss: log it so two runs of
			// the same file can be compared.
			log.Info().
				Str("file", req.SourceFile).
				Str("cache_key", cacheKey).
				Msg("[cache] Cache miss")
		}
	}

	// Step 3: Try remote compilation of the preprocessed .i from step 2:
	// a self-contained translation unit any worker can compile, even on a
	// different OS (via Docker).
	if s.client != nil {
		var compileResult *remoteResult
		switch {
		case req.RawCrossArch:
			compileResult, err = s.compileRemoteRaw(ctx, req, rawSource, includeFiles)
		case prepErr == nil:
			compileResult, err = s.compileRemotePreprocessed(ctx, req, prep.PreprocessedSource)
		default:
			// Preprocessing failed, try raw source mode as fallback
			log.Warn().Err(prepErr).Msg("Preprocessing failed, trying raw source mode")
			compileResult, err = s.compileRemoteRaw(ctx, req, rawSource, includeFiles)
		}
		if err == nil && compileResult.ExitCode == 0 {
			result.ObjectFile = compileResult.ObjectFile
			result.ExitCode = compileResult.ExitCode
			result.Stdout = compileResult.Stdout
			result.Stderr = compileResult.Stderr
			result.CompilationTime = compileResult.CompilationTime
			result.WorkerID = compileResult.WorkerID
			result.Duration = time.Since(startTime)

			// Store in cache on success
			if s.cache != nil && cacheKey != "" && len(result.ObjectFile) > 0 {
				if err := s.cache.PutBytes(cacheKey, result.ObjectFile); err != nil {
					log.Warn().Err(err).Msg("Failed to store in cache")
				}
			}

			if s.verbose {
				msg := "[remote] Compilation complete"
				if result.WorkerID == hedgeWorkerID {
					msg = "[hedge] The worker was late; compiled locally first"
				}
				log.Info().
					Str("file", req.SourceFile).
					Str("worker", result.WorkerID).
					Dur("compile_time", result.CompilationTime).
					Msg(msg)
			}
			return result, nil
		}

		// Remote failed, log warning and try fallback
		if err != nil {
			log.Warn().Err(err).Str("file", req.SourceFile).Msg("Remote compilation failed, trying fallback")
			result.FallbackReason = fmt.Sprintf("remote error: %v", err)
		} else {
			log.Warn().Int("exit_code", compileResult.ExitCode).Str("stderr", compileResult.Stderr).Msg("Remote compilation returned non-zero exit code")
			// If remote compilation failed with exit code, return that error (not a fallback case)
			result.ObjectFile = compileResult.ObjectFile
			result.ExitCode = compileResult.ExitCode
			result.Stdout = compileResult.Stdout
			result.Stderr = compileResult.Stderr
			result.Duration = time.Since(startTime)
			return result, nil
		}
	} else {
		result.FallbackReason = "no coordinator connection"
	}

	// Step 4: Local fallback (needs preprocessing for local compilation).
	// A cross-arch request cannot fall back: the local toolchain builds
	// for the local architecture, which is exactly what was opted out of.
	if req.RawCrossArch {
		return nil, fmt.Errorf("cross-arch compile failed and local fallback would target the wrong architecture: %s", result.FallbackReason)
	}
	if !s.fallback.IsEnabled() {
		return nil, fmt.Errorf("remote compilation failed and local fallback is disabled: %s", result.FallbackReason)
	}

	m := metrics.Default()
	m.RecordFallback(result.FallbackReason)

	// Local fallback compiles the .i preprocessed in step 2.
	if prepErr != nil {
		return nil, fmt.Errorf("preprocessing for fallback failed: %w", prepErr)
	}

	fallbackResult, err := s.compileLocal(ctx, req, prep.PreprocessedSource)
	if err != nil {
		return nil, fmt.Errorf("local fallback failed: %w", err)
	}

	result.ObjectFile = fallbackResult.ObjectCode
	result.ExitCode = fallbackResult.ExitCode
	result.Stdout = fallbackResult.Stdout
	result.Stderr = fallbackResult.Stderr
	result.Fallback = true
	result.CompilationTime = fallbackResult.CompilationTime
	result.Duration = time.Since(startTime)

	// Store in cache on success
	if s.cache != nil && cacheKey != "" && result.ExitCode == 0 && len(result.ObjectFile) > 0 {
		if err := s.cache.PutBytes(cacheKey, result.ObjectFile); err != nil {
			log.Warn().Err(err).Msg("Failed to store in cache")
		}
	}

	if s.verbose {
		log.Info().
			Str("file", req.SourceFile).
			Dur("compile_time", result.CompilationTime).
			Str("reason", result.FallbackReason).
			Msg("[local] Fallback compilation complete")
	}

	return result, nil
}

// isRetryableError checks if an error is transient and worth retrying.
func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	// Retry on network/timeout errors
	return strings.Contains(errStr, "connection") ||
		strings.Contains(errStr, "timeout") ||
		strings.Contains(errStr, "deadline") ||
		strings.Contains(errStr, "unavailable") ||
		strings.Contains(errStr, "reset") ||
		strings.Contains(errStr, "EOF")
}

type remoteResult struct {
	ObjectFile      []byte
	ExitCode        int
	Stdout          string
	Stderr          string
	CompilationTime time.Duration
	WorkerID        string
}

// buildRemoteArgs builds compiler arguments for remote compilation.
func (s *Service) buildRemoteArgs(args *compiler.ParsedArgs) []string {
	var remoteArgs []string

	// Add compile-only flag
	remoteArgs = append(remoteArgs, "-c")

	// Keep code generation flags; include paths and dependency output belong to
	// the client's preprocessing step.
	remoteArgs = append(remoteArgs, args.CompileFlags()...)
	switch args.Language {
	case "c":
		remoteArgs = append(remoteArgs, "-x", "cpp-output")
	case "c++":
		remoteArgs = append(remoteArgs, "-x", "c++-cpp-output")
	}

	// Add standard if specified
	if args.Standard != "" {
		remoteArgs = append(remoteArgs, "-std="+args.Standard)
	}

	return remoteArgs
}

// compileLocal compiles using local fallback.
func (s *Service) compileLocal(ctx context.Context, req *Request, preprocessed []byte) (*fallback.CompileResult, error) {
	job := &fallback.CompileJob{
		TaskID:             req.TaskID,
		Compiler:           req.Args.Compiler,
		Args:               s.buildRemoteArgs(req.Args),
		PreprocessedSource: preprocessed,
		Timeout:            req.Timeout,
	}

	return s.fallback.Execute(ctx, job)
}

// IsDistributable checks if the compilation can be distributed.
func IsDistributable(args *compiler.ParsedArgs) bool {
	return args.IsDistributable()
}

// getClientOS returns the current operating system name.
func getClientOS() string {
	return runtime.GOOS
}

// getClientArch returns the current architecture as protobuf enum.
func getClientArch() pb.Architecture {
	switch runtime.GOARCH {
	case "amd64":
		return pb.Architecture_ARCH_X86_64
	case "arm64":
		return pb.Architecture_ARCH_ARM64
	case "arm":
		return pb.Architecture_ARCH_ARMV7
	default:
		return pb.Architecture_ARCH_UNSPECIFIED
	}
}

// compileRemotePreprocessed sends preprocessed source to a remote worker.
// Preprocessed source is self-contained (all #includes resolved), so any worker
// can compile it, even on a different OS via Docker.
// buildSessionID prefers the caller-provided BuildID and falls back to the
// HG_BUILD_ID environment (set by hgbuild and the compiler wrappers).
func (s *Service) buildSessionID(req *Request) string {
	if req.BuildID != "" {
		return req.BuildID
	}
	// Pass through an explicit HG_BUILD_ID (set by the compiler wrappers
	// and experiment scripts) without minting one: lone cc calls must not
	// each become a build in the history — same contract as
	// wrappedBuildID in cmd/hgbuild.
	return os.Getenv(taskid.BuildIDEnvVar)
}

// newPreprocessedRequest builds the wire request for a preprocessed compile.
func (s *Service) newPreprocessedRequest(req *Request, preprocessed []byte) *pb.CompileRequest {
	return &pb.CompileRequest{
		TaskId:             req.TaskID,
		BuildId:            s.buildSessionID(req),
		Compiler:           req.Args.Compiler,
		CompilerArgs:       s.buildRemoteArgs(req.Args),
		PreprocessedSource: preprocessed,
		SourceFilename:     filepath.Base(req.SourceFile),
		TargetArch:         req.TargetArch,
		TimeoutSeconds:     int32(req.Timeout.Seconds()),
		ClientOs:           getClientOS(),
		ClientArch:         getClientArch(),
		CompilerIdentity:   s.compilerIdentity(req.Args.Compiler),
	}
}

// compilerIdentity reports which compiler the local preprocessing ran with,
// so the coordinator only hands the preprocessed text to workers whose
// compiler matches (its headers are baked into the text). It is probed once
// per process and cached on disk across processes. nil when the compiler
// cannot be identified: the coordinator then does not filter on toolchain,
// exactly as for a client that predates the field.
func (s *Service) compilerIdentity(compilerName string) *pb.CompilerIdentity {
	if compilerName == "" {
		compilerName = "gcc" // what Preprocess runs for an empty compiler
	}
	probe := s.probeIdentity
	if probe == nil {
		probe = toolchain.ProbeCached
	}
	id, err := probe(context.Background(), compilerName, s.identityDir)
	if err != nil {
		log.Debug().Err(err).Str("compiler", compilerName).Msg("Compiler identity unknown; toolchain matching disabled for this request")
		return nil
	}
	return id.ToProto()
}

func (s *Service) compileRemotePreprocessed(ctx context.Context, req *Request, preprocessed []byte) (*remoteResult, error) {
	compileReq := s.newPreprocessedRequest(req, preprocessed)
	if hedge := s.localHedge(req, preprocessed); hedge != nil {
		ctx = client.WithLocalHedge(ctx, hedge)
	}

	var lastErr error
	delay := s.retryDelay
	maxRetries := s.maxRetries
	if maxRetries <= 0 {
		maxRetries = 1
	}

	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			if s.verbose {
				log.Debug().
					Int("attempt", attempt+1).
					Str("task_id", req.TaskID).
					Msg("Retrying remote compilation")
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		}

		resp, err := s.client.Compile(ctx, compileReq)
		if err != nil {
			lastErr = err
			if workerfailure.Is(err) {
				// The coordinator already failed this compile over to
				// other workers; asking it again only repeats that.
				// Return now so Build falls back to local compilation.
				return nil, err
			}
			if isRetryableError(err) {
				continue
			}
			return nil, err
		}

		return &remoteResult{
			ObjectFile:      resp.ObjectFile,
			ExitCode:        int(resp.ExitCode),
			Stdout:          resp.Stdout,
			Stderr:          resp.Stderr,
			CompilationTime: time.Duration(resp.CompilationTimeMs) * time.Millisecond,
			WorkerID:        resp.WorkerId,
		}, nil
	}

	return nil, fmt.Errorf("remote compilation failed after %d attempts: %w", maxRetries, lastErr)
}

// compileRemoteRaw sends raw source to a remote worker for cross-compilation.
// newRawRequest builds the wire request for a raw-source compile.
func (s *Service) newRawRequest(req *Request, rawSource []byte, includeFiles map[string][]byte) *pb.CompileRequest {
	return &pb.CompileRequest{
		TaskId:         req.TaskID,
		BuildId:        s.buildSessionID(req),
		Compiler:       req.Args.Compiler,
		CompilerArgs:   s.buildRemoteArgsForRaw(req.Args),
		RawSource:      rawSource,
		SourceFilename: filepath.Base(req.SourceFile),
		IncludeFiles:   includeFiles,
		TargetArch:     req.TargetArch,
		TimeoutSeconds: int32(req.Timeout.Seconds()),
		ClientOs:       getClientOS(),
		ClientArch:     getClientArch(),
	}
}

func (s *Service) compileRemoteRaw(ctx context.Context, req *Request, rawSource []byte, includeFiles map[string][]byte) (*remoteResult, error) {
	compileReq := s.newRawRequest(req, rawSource, includeFiles)

	var lastErr error
	delay := s.retryDelay
	maxRetries := s.maxRetries
	if maxRetries <= 0 {
		maxRetries = 1
	}

	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			if s.verbose {
				log.Debug().
					Int("attempt", attempt+1).
					Int("max_retries", maxRetries).
					Dur("delay", delay).
					Str("task_id", req.TaskID).
					Msg("Retrying remote compilation")
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		}

		resp, err := s.client.Compile(ctx, compileReq)
		if err != nil {
			lastErr = err
			if workerfailure.Is(err) {
				// The coordinator already failed this compile over to
				// other workers; asking it again only repeats that.
				// Return now so Build falls back to local compilation.
				return nil, err
			}
			if isRetryableError(err) {
				continue
			}
			return nil, err
		}

		return &remoteResult{
			ObjectFile:      resp.ObjectFile,
			ExitCode:        int(resp.ExitCode),
			Stdout:          resp.Stdout,
			Stderr:          resp.Stderr,
			CompilationTime: time.Duration(resp.CompilationTimeMs) * time.Millisecond,
			WorkerID:        resp.WorkerId,
		}, nil
	}

	return nil, fmt.Errorf("remote compilation failed after %d attempts: %w", maxRetries, lastErr)
}

// buildRemoteArgsForRaw builds compiler arguments for raw source mode.
// Keeps -I, -D flags since source is not preprocessed.
func (s *Service) buildRemoteArgsForRaw(args *compiler.ParsedArgs) []string {
	var remoteArgs []string

	// Add compile-only flag
	remoteArgs = append(remoteArgs, "-c")

	// Keep all flags including -I and -D (needed for raw source compilation)
	remoteArgs = append(remoteArgs, args.RawCompileFlags()...)
	if args.Language != "" {
		remoteArgs = append(remoteArgs, "-x", args.Language)
	}

	// Add standard if specified
	if args.Standard != "" {
		remoteArgs = append(remoteArgs, "-std="+args.Standard)
	}

	return remoteArgs
}

// CollectIncludeFiles gathers project-local headers referenced via -I paths so
// raw-source (cross-arch) requests can carry them. Package-level: the hgbuild
// CLI reuses it for its cross-arch path. System paths (/usr, /opt, ...) are
// skipped — the worker's own toolchain provides system headers.
func CollectIncludeFiles(args *compiler.ParsedArgs) (map[string][]byte, error) {
	includeFiles := make(map[string][]byte)

	// Include paths arrive in two forms: bare "-I<dir>" flags kept in
	// Flags, and dirs the parser already split into IncludeDirs (both
	// "-I<dir>" and "-I <dir>"). Union both so every -I form is bundled.
	includePaths := make([]string, 0, len(args.Flags)+len(args.IncludeDirs))
	for _, flag := range args.Flags {
		if strings.HasPrefix(flag, "-I") && flag != "-I" {
			includePaths = append(includePaths, strings.TrimPrefix(flag, "-I"))
		}
	}
	includePaths = append(includePaths, args.IncludeDirs...)

	for _, includePath := range includePaths {
		// Skip system paths
		if strings.HasPrefix(includePath, "/usr") ||
			strings.HasPrefix(includePath, "/opt") ||
			strings.HasPrefix(includePath, "/Library") ||
			strings.Contains(includePath, "sdk") {
			continue
		}

		// Check if it's a relative path (project-local)
		if !filepath.IsAbs(includePath) || strings.HasPrefix(includePath, ".") {
			root, err := os.OpenRoot(includePath)
			if err != nil {
				log.Debug().Err(err).Str("path", includePath).Msg("Error opening include path")
				continue
			}

			// Collect all headers from this directory using root-scoped APIs.
			err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil // Skip errors
				}
				if d.IsDir() {
					return nil
				}

				ext := filepath.Ext(path)
				if ext == ".h" || ext == ".hpp" || ext == ".hxx" || ext == ".hh" {
					file, err := root.Open(path)
					if err != nil {
						return nil // Skip unreadable files
					}

					content, err := io.ReadAll(file)
					_ = file.Close()
					if err != nil {
						return nil // Skip unreadable files
					}

					relPath := filepath.Clean(path)
					if relPath == "." {
						relPath = filepath.Base(path)
					}
					includeFiles[relPath] = content
				}
				return nil
			})
			_ = root.Close()
			if err != nil {
				log.Debug().Err(err).Str("path", includePath).Msg("Error walking include path")
			}
		}
	}

	return includeFiles, nil
}

// cacheKeyVersion changes whenever what CacheKey covers changes, so
// entries stored under an older, weaker key are never served.
const cacheKeyVersion = "unit-v2"

// CacheKey builds the client-side cache key for one translation unit from
// everything the compiler reads:
//
//   - unit is the preprocessed source (every #include expanded) for a
//     compile on this machine's architecture, or the raw source for a
//     raw cross-arch compile, whose project headers are then includeFiles;
//   - compilerID names the exact compiler that produced unit
//     (toolchain.Identity.String()), empty when unknown;
//   - plus the compiler command, target architecture, flags and the
//     ordered preprocessing flags.
//
// It used to hash the raw source file alone, so editing a header the file
// includes kept the key and served the old object.
func CacheKey(args *compiler.ParsedArgs, arch pb.Architecture, compilerID string, unit []byte, includeFiles map[string][]byte) string {
	// CompilationKey sorts Flags and Defines. Hash the ordered preprocessing
	// stream separately so -D FOO -U FOO cannot reuse -U FOO -D FOO.
	parts := []string{cacheKeyVersion, cache.HashBytes(unit), cache.HashStrings(args.PreprocessFlags...)}
	for _, path := range slices.Sorted(maps.Keys(includeFiles)) {
		parts = append(parts, path, cache.HashBytes(includeFiles[path]))
	}
	key := &cache.CompilationKey{
		Compiler:    args.Compiler,
		CompilerVer: compilerID,
		TargetArch:  arch.String(),
		Flags:       args.Flags,
		Defines:     args.Defines,
		SourceHash:  cache.HashStrings(parts...),
	}
	return key.Build()
}

// compilerID is the identity CacheKey records for the compiler that
// preprocesses locally, or "" when it cannot be probed.
func (s *Service) compilerID(compilerName string) string {
	id := s.compilerIdentity(compilerName)
	if id == nil {
		return ""
	}
	return toolchain.FromProto(id).String()
}
