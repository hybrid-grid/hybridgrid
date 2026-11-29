package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/rustdist"
)

// ErrRustcMismatch means the worker's rustc is not the exact compiler
// the client uses; its output could not be linked with the client's.
var ErrRustcMismatch = errors.New("rustc version mismatch")

// maxRustcLogBytes bounds captured rustc output. Cargo passes
// --error-format=json, so a crate with many warnings writes a lot.
const maxRustcLogBytes = 8 << 20

// RustcExecutor compiles one library crate for `hgbuild cargo`: the
// client's rustc invocation, run against the input files it shipped
// (sources and the metadata of every crate the compile reads).
//
// Inputs arrive at their absolute client paths under a fresh work
// directory, which replaces rustdist.RootPlaceholder in the arguments.
// --remap-path-prefix maps it away again, so paths embedded in the
// output (panic locations, debug info) are the client's own, and the
// work directory is also stripped from dep-info files and diagnostics.
type RustcExecutor struct {
	rustc string

	once       sync.Once
	version    string
	versionErr error
}

// NewRustcExecutor uses rustc from PATH.
func NewRustcExecutor() *RustcExecutor { return &RustcExecutor{rustc: "rustc"} }

func (e *RustcExecutor) Name() string { return "rustc" }

func (e *RustcExecutor) CanExecute(pb.Architecture, pb.Architecture) bool { return true }

// Version returns this worker's `rustc -vV`.
func (e *RustcExecutor) Version() (string, error) {
	e.once.Do(func() {
		out, err := exec.Command(e.rustc, "-vV").Output()
		if err != nil {
			e.versionErr = fmt.Errorf("failed to run rustc -vV: %w", err)
			return
		}
		e.version = strings.TrimSpace(string(out))
	})
	return e.version, e.versionErr
}

func (e *RustcExecutor) Execute(ctx context.Context, req *Request) (*Result, error) {
	cfg := req.RustConfig
	if cfg == nil || len(cfg.GetRustcArgs()) == 0 {
		return nil, errors.New("rust_config.rustc_args required")
	}
	if !filepath.IsAbs(cfg.GetCwd()) || !filepath.IsAbs(cfg.GetOutDir()) {
		return nil, errors.New("rust_config cwd and out_dir must be absolute")
	}
	version, err := e.Version()
	if err != nil {
		return nil, err
	}
	if version != strings.TrimSpace(cfg.GetRustcVersion()) {
		return nil, ErrRustcMismatch
	}

	tmp, err := os.MkdirTemp("", fmt.Sprintf("hg-rustc-%s-", req.TaskID))
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)
	// rustc reports canonical paths (/private/var/... on macOS).
	work, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		return nil, err
	}

	if err := extractSourceArchive(work, req.SourceArchive); err != nil {
		return nil, fmt.Errorf("failed to extract inputs: %w", err)
	}
	outDir := filepath.Join(work, cfg.GetOutDir())
	cwd := filepath.Join(work, cfg.GetCwd())
	for _, d := range []string{outDir, cwd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	before, err := snapshotFiles(outDir)
	if err != nil {
		return nil, err
	}

	args := make([]string, 0, len(cfg.GetRustcArgs())+1)
	for _, a := range cfg.GetRustcArgs() {
		args = append(args, strings.ReplaceAll(a, rustdist.RootPlaceholder, work))
	}
	args = append(args, "--remap-path-prefix="+work+"=")

	cmd := exec.CommandContext(ctx, e.rustc, args...)
	cmd.Dir = cwd
	cmd.Env = rustcEnv(os.Environ(), cfg.GetEnv())
	stdout := newLimitedBuffer(maxRustcLogBytes)
	stderr := newLimitedBuffer(maxRustcLogBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	strip := func(s string) string {
		s = strings.ReplaceAll(s, work, "")
		return strings.ReplaceAll(s, tmp, "")
	}
	start := time.Now()
	runErr := cmd.Run()
	result := &Result{
		Stdout:          strip(stdout.String()),
		Stderr:          strip(stderr.String()),
		CompilationTime: time.Since(start),
	}
	if runErr != nil {
		exitErr, ok := runErr.(*exec.ExitError)
		if !ok {
			return nil, fmt.Errorf("failed to run rustc: %w", runErr)
		}
		result.ExitCode = int32(exitErr.ExitCode())
		return result, nil
	}

	changed, err := changedFiles(outDir, before)
	if err != nil {
		return nil, err
	}
	entries := make([]flutterArtifact, 0, len(changed))
	for _, rel := range changed {
		abs := filepath.Join(outDir, filepath.FromSlash(rel))
		if strings.HasSuffix(rel, ".d") {
			if err := rewriteFile(abs, strip); err != nil {
				return nil, err
			}
		}
		sum, size, err := checksumFile(abs)
		if err != nil {
			return nil, err
		}
		entries = append(entries, flutterArtifact{
			info:    &pb.ArtifactInfo{Name: filepath.Base(rel), Path: rel, SizeBytes: size, Checksum: sum},
			absPath: abs,
		})
	}
	archive, err := archiveArtifacts(outDir, entries)
	if err != nil {
		return nil, fmt.Errorf("failed to archive outputs: %w", err)
	}
	result.Success = true
	result.ArtifactArchive = archive
	for _, en := range entries {
		result.Artifacts = append(result.Artifacts, en.info)
	}
	return result, nil
}

// rustcEnv is the worker environment without the client-specific build
// variables of a cargo running here, plus the client's variables.
func rustcEnv(base []string, client map[string]string) []string {
	out := make([]string, 0, len(base)+len(client))
	for _, kv := range base {
		name := kv[:max(strings.IndexByte(kv, '='), 0)]
		if strings.HasPrefix(name, "CARGO_") || name == "OUT_DIR" || name == "RUSTC_WRAPPER" || name == "RUSTC_BOOTSTRAP" {
			continue
		}
		if _, overridden := client[name]; overridden {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range client {
		out = append(out, k+"="+v)
	}
	return out
}

func rewriteFile(path string, f func(string) string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(f(string(data))), 0o644)
}
