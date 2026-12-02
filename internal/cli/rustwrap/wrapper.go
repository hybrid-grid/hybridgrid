package rustwrap

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/taskid"
	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
	"github.com/h3nr1-d14z/hybridgrid/internal/rustdist"
)

// maxInputBytes bounds what one crate's inputs may add up to; bigger
// crates compile locally. Workers keep inputs by content, so only the
// ones they lack (usually the crate's own sources) cross the network.
const maxInputBytes = 1 << 30

// Client sends one rustc task to the coordinator.
type Client interface {
	BuildProject(ctx context.Context, req *pb.BuildRequest, proj *projectsync.Project) (*projectsync.Result, error)
	Close() error
}

// DefaultTimeout is how long one crate may compile on a worker unless
// TimeoutEnv says otherwise.
const DefaultTimeout = 15 * time.Minute

// TimeoutEnv sets how long one crate may compile on a worker (a Go
// duration such as 30m); hgbuild.yaml's rustc_timeout sets it.
const TimeoutEnv = "HG_RUSTC_TIMEOUT"

// TimeoutFromEnv returns TimeoutEnv, or DefaultTimeout when it is unset.
// A value that is not a positive duration is an error; the caller still
// gets DefaultTimeout, so a typo never stops a cargo build.
func TimeoutFromEnv() (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv(TimeoutEnv))
	if value == "" {
		return DefaultTimeout, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return DefaultTimeout, fmt.Errorf("invalid %s %q, using %v", TimeoutEnv, value, DefaultTimeout)
	}
	return d, nil
}

// Deps wires the wrapper to the coordinator.
type Deps struct {
	CoordinatorAddr func() string
	NewClient       func(addr string) (Client, error)
	// Timeout is how long one crate may compile on a worker (zero means
	// DefaultTimeout). The client built by NewClient must wait longer:
	// the inputs and the outputs also cross the network in that time.
	Timeout time.Duration
	// Verbose, when set, receives one line per crate saying where it
	// compiled and why (HG_RUST_VERBOSE=1).
	Verbose io.Writer
}

func (d Deps) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	return DefaultTimeout
}

// IsRustc reports whether path names a rustc binary, i.e. whether
// hgbuild was started as `hgbuild <rustc> <args>` by cargo.
func IsRustc(path string) bool {
	base := path[strings.LastIndexAny(path, `/\`)+1:] // either separator, on any OS
	return strings.TrimSuffix(base, ".exe") == "rustc"
}

// Main runs one rustc invocation (args[0] is rustc) and returns the
// process exit code. Library crates compile on a worker when possible;
// every other case, and every failure of the remote path, runs the
// local rustc, whose result is authoritative.
func Main(ctx context.Context, deps Deps, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	rustc, rustcArgs := args[0], args[1:]
	logf := func(format string, a ...any) {
		if deps.Verbose != nil {
			fmt.Fprintf(deps.Verbose, "hgbuild rustc: "+format+"\n", a...)
		}
	}
	cwd, err := os.Getwd()
	if err == nil && runtime.GOOS != "windows" {
		if inv, ok := parse(rustcArgs, cwd); ok {
			start := time.Now()
			resp, worker, st, err := remote(ctx, deps, rustc, inv, cwd)
			switch {
			case err != nil:
				logf("%s local (%v)", inv.crateName, err)
			case resp.GetStatus() != pb.TaskStatus_STATUS_COMPLETED:
				// Rerun locally: the local compiler's verdict is the one
				// reported, so a remote-only failure never fails a build.
				logf("%s local (remote rustc exit %d)", inv.crateName, resp.GetExitCode())
			default:
				if err := extractOutputs(resp.GetArtifacts(), inv.outDir); err != nil {
					logf("%s local (%v)", inv.crateName, err)
					break
				}
				where := "on " + worker
				if resp.GetFromCache() {
					where = "from cache"
				}
				logf("%s %s in %.1fs (dep-info %.1fs, %d inputs %.1f MiB, remote %.1fs)",
					inv.crateName, where, time.Since(start).Seconds(),
					st.depInfo.Seconds(), st.inputs, float64(st.bytes)/(1<<20), st.remote.Seconds())
				// The artifacts are already extracted, so a failure to relay
				// rustc's diagnostics (e.g. cargo closed the pipe) must not
				// fail or rerun the build; record it in verbose output only.
				if _, err := io.WriteString(stdout, resp.GetStdout()); err != nil {
					logf("%s: failed to relay rustc stdout: %v", inv.crateName, err)
				}
				if _, err := io.WriteString(stderr, resp.GetStderr()); err != nil {
					logf("%s: failed to relay rustc stderr: %v", inv.crateName, err)
				}
				return 0
			}
		}
	}
	return runLocal(ctx, rustc, rustcArgs, stdin, stdout, stderr)
}

func runLocal(ctx context.Context, rustc string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := exec.CommandContext(ctx, rustc, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(stderr, "hgbuild: failed to run %s: %v\n", rustc, err)
		return 1
	}
	return 0
}

// remoteStats breaks down where a remote compile's time went.
type remoteStats struct {
	depInfo, remote time.Duration
	inputs          int
	bytes           int
}

// remote compiles inv on a worker and returns its response and worker.
func remote(ctx context.Context, deps Deps, rustc string, inv *invocation, cwd string) (*pb.BuildResponse, string, remoteStats, error) {
	var st remoteStats
	resp, worker, err := remoteCompile(ctx, deps, rustc, inv, cwd, &st)
	return resp, worker, st, err
}

func remoteCompile(ctx context.Context, deps Deps, rustc string, inv *invocation, cwd string, st *remoteStats) (*pb.BuildResponse, string, error) {
	if deps.CoordinatorAddr == nil || deps.NewClient == nil {
		return nil, "", errors.New("no coordinator configured")
	}
	addr := strings.TrimSpace(deps.CoordinatorAddr())
	if addr == "" {
		return nil, "", errors.New("no coordinator found")
	}

	version, err := output(ctx, rustc, "-vV")
	if err != nil {
		return nil, "", err
	}
	sysroot, err := output(ctx, rustc, "--print", "sysroot")
	if err != nil {
		return nil, "", err
	}
	t := time.Now()
	info, err := depInfo(ctx, rustc, inv)
	st.depInfo = time.Since(t)
	if err != nil {
		return nil, "", err
	}
	inputs := inv.inputs(info.files, cwd, sysroot)
	if outDir := os.Getenv("OUT_DIR"); outDir != "" {
		for _, f := range inputs {
			if within(outDir, f) {
				// include!(concat!(env!("OUT_DIR"), ..)) reads the client
				// path, which does not exist on the worker.
				return nil, "", errors.New("includes build-script output")
			}
		}
	}
	names := make(map[string]string, len(inputs))
	for _, p := range inputs {
		names[strings.TrimPrefix(filepath.ToSlash(p), "/")] = p
	}
	proj, err := projectsync.FromPaths(names)
	if err != nil {
		return nil, "", err
	}
	if proj.Bytes() > maxInputBytes {
		return nil, "", fmt.Errorf("inputs exceed %d MiB", maxInputBytes>>20)
	}
	proj.Gzip = true
	st.inputs, st.bytes = len(proj.Files), int(proj.Bytes())

	client, err := deps.NewClient(addr)
	if err != nil {
		return nil, "", err
	}
	defer client.Close()
	t = time.Now()
	defer func() { st.remote = time.Since(t) }()
	res, err := client.BuildProject(ctx, &pb.BuildRequest{
		TaskId:         taskid.NewTaskID(),
		BuildId:        os.Getenv(taskid.BuildIDEnvVar),
		BuildType:      pb.BuildType_BUILD_TYPE_RUST,
		TimeoutSeconds: int32(deps.timeout().Seconds()),
		Config: &pb.BuildRequest_RustConfig{RustConfig: &pb.RustConfig{
			RustcArgs:    inv.remoteArgs(cwd, rustdist.RootPlaceholder),
			Cwd:          cwd,
			Env:          rustcEnv(info.envDeps),
			RustcVersion: version,
			OutDir:       inv.outDir,
		}},
	}, proj)
	if err != nil {
		return nil, "", err
	}
	defer res.Remove()
	resp := res.Response
	if resp.Artifacts, err = res.ReadOutputs(maxOutputBytes); err != nil {
		return nil, "", err
	}
	return resp, resp.GetWorkerId(), nil
}

func output(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// depFiles is what rustc's dep-info says a crate reads.
type depFiles struct {
	files   []string // as written by rustc (absolute or cwd-relative)
	envDeps []string // variables read with env!/option_env!
}

// depInfo runs the invocation reduced to --emit=dep-info with every
// loaded crate listed. RUSTC_BOOTSTRAP enables -Z binary-dep-depinfo on
// stable for this one call; the real compile never sees it.
func depInfo(ctx context.Context, rustc string, inv *invocation) (*depFiles, error) {
	dir, err := os.MkdirTemp("", "hg-depinfo-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, rustc, inv.depInfoArgs(dir)...)
	cmd.Env = append(os.Environ(), "RUSTC_BOOTSTRAP=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("dep-info pass failed: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*.d"))
	if len(matches) != 1 {
		return nil, fmt.Errorf("dep-info pass wrote %d files", len(matches))
	}
	f, err := os.Open(matches[0])
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseDepInfo(f)
}

// parseDepInfo reads a make-style dep-info file: the first rule lists
// every input; "# env-dep:NAME[=value]" lines list tracked variables.
func parseDepInfo(r io.Reader) (*depFiles, error) {
	out := &depFiles{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "# env-dep:"); ok {
			name, _, _ := strings.Cut(rest, "=")
			out.envDeps = append(out.envDeps, name)
			continue
		}
		if !first || strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		first = false
		_, deps, ok := cutRule(line)
		if !ok {
			return nil, fmt.Errorf("malformed dep-info line")
		}
		out.files = splitEscaped(deps)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if first {
		return nil, errors.New("empty dep-info")
	}
	return out, nil
}

// cutRule splits "target: deps" at the first unescaped ": ".
func cutRule(line string) (string, string, bool) {
	for i := 0; i+1 < len(line); i++ {
		if line[i] == '\\' {
			i++
			continue
		}
		if line[i] == ':' && (i+1 == len(line) || line[i+1] == ' ') {
			return line[:i], line[i+1:], true
		}
	}
	return "", "", false
}

// splitEscaped splits on spaces not escaped with a backslash.
func splitEscaped(s string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == ' ':
			cur.WriteByte(' ')
			i++
		case s[i] == ' ':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(s[i])
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// inputs lists the absolute paths of every file the compile reads,
// except the standard library (the worker's identical rustc has it).
func (inv *invocation) inputs(depFiles []string, cwd, sysroot string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		p = filepath.Clean(p)
		if seen[p] || (sysroot != "" && within(sysroot, p)) {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(inv.input)
	for _, f := range depFiles {
		add(f)
	}
	for _, e := range inv.externs {
		add(e)
	}
	sort.Strings(out)
	return out
}

func within(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// rustcEnv is what the compile may read from the environment: cargo's
// variables (CARGO_PKG_*, CARGO_MANIFEST_DIR, ...), OUT_DIR, and those
// the crate reads with env!/option_env!.
func rustcEnv(envDeps []string) map[string]string {
	env := make(map[string]string)
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if (strings.HasPrefix(name, "CARGO_") && name != "CARGO_MAKEFLAGS") || name == "OUT_DIR" {
			env[name] = value
		}
	}
	for _, name := range envDeps {
		if value, ok := os.LookupEnv(name); ok {
			env[name] = value
		}
	}
	return env
}

// extractOutputs writes the worker's outputs (paths relative to the
// out dir) into outDir. Files are written to a temp name and renamed, so
// cargo never sees a partial rlib.
func extractOutputs(archive []byte, outDir string) error {
	return extractOutputsLimit(archive, outDir, maxOutputBytes)
}

// maxOutputBytes caps the total size of the outputs extractOutputs
// writes. It matches the 512 MiB gRPC message limit the archive travelled
// in; the archive is uncompressed tar, so only sparse entries could
// expand past it, and those would otherwise fill the disk.
const maxOutputBytes = 512 << 20

// ErrOutputTooLarge is returned when the worker's outputs exceed the limit.
var ErrOutputTooLarge = errors.New("worker outputs exceed the size limit")

func extractOutputsLimit(archive []byte, outDir string, limit int64) error {
	if len(archive) == 0 {
		return errors.New("worker returned no outputs")
	}
	tr := tar.NewReader(bytes.NewReader(archive))
	budget := limit
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		dest := filepath.Join(outDir, filepath.FromSlash(hdr.Name))
		if !within(outDir, dest) || filepath.IsAbs(hdr.Name) {
			return fmt.Errorf("output %q escapes the out dir", hdr.Name)
		}
		if hdr.Size > budget {
			return fmt.Errorf("output %q: %w", hdr.Name, ErrOutputTooLarge)
		}
		budget -= hdr.Size
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(dest), ".hg-out-*")
		if err != nil {
			return err
		}
		_, err = io.CopyN(tmp, tr, hdr.Size)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), dest)
		}
		if err != nil {
			os.Remove(tmp.Name())
			return err
		}
	}
}
