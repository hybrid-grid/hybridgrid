package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Runner builds targets by running hgbuild's own subcommands (hgbuild make,
// hgbuild tsc, hgbuild flutter build, ...) in a child process per target,
// then gathers each target's outputs into its output directory and
// optionally publishes them to the coordinator.
type Runner struct {
	Config *Config
	// Self is the hgbuild executable the targets run.
	Self string
	// GlobalArgs are hgbuild flags placed before every subcommand (the
	// flags given to `hgbuild run` itself, so they reach the targets).
	GlobalArgs []string
	// Env is the base environment of every target (usually os.Environ()).
	Env []string
	// ExtraArgs are appended to the tool arguments of the targets named
	// on the command line (`hgbuild run app -- -j8`), not to their
	// dependencies.
	ExtraArgs []string
	DryRun    bool
	Stdout    io.Writer
	Stderr    io.Writer

	// Exec runs a prepared command (default: cmd.Run).
	Exec func(cmd *exec.Cmd) error
	// Publish uploads files under buildID (required for publish targets).
	Publish func(buildID string, files []string) error
	// NewBuildID returns the build session id for one target.
	NewBuildID func() string
}

// Result is the outcome of one target.
type Result struct {
	Target  *Target
	BuildID string
	Took    time.Duration
	// Outputs are the files gathered into the target's output directory.
	Outputs []string
}

// Run builds names (or the default target) with their dependencies.
func (r *Runner) Run(ctx context.Context, names []string) ([]Result, error) {
	names, err := r.requested(names)
	if err != nil {
		return nil, err
	}
	order, err := r.Config.Order(names)
	if err != nil {
		return nil, err
	}
	explicit := map[string]bool{}
	for _, n := range names {
		explicit[n] = true
	}
	var results []Result
	for _, t := range order {
		res, err := r.runTarget(ctx, t, explicit[t.Name])
		if err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

// requested resolves which targets to build when none are named.
func (r *Runner) requested(names []string) ([]string, error) {
	if len(names) > 0 {
		return names, nil
	}
	if r.Config.Default != "" {
		return []string{r.Config.Default}, nil
	}
	all := r.Config.TargetNames()
	switch len(all) {
	case 0:
		return nil, errors.New("no targets defined in " + r.Config.Path)
	case 1:
		return all, nil
	}
	return nil, fmt.Errorf("several targets and no default: name one (%s) or set default", strings.Join(all, ", "))
}

func (r *Runner) runTarget(ctx context.Context, t *Target, explicit bool) (Result, error) {
	res := Result{Target: t}
	dir := r.Config.Resolve(t.Dir)
	if dir == "" {
		dir = r.Config.Dir
	}
	output := r.Config.Resolve(t.Output)
	extra := []string(nil)
	if explicit {
		extra = r.ExtraArgs
	}
	steps, err := t.Commands(dir, output, extra)
	if err != nil {
		return res, err
	}
	res.BuildID = r.buildID()
	env := r.env(t, output, res.BuildID)

	fmt.Fprintf(r.Stdout, "▶ %s (%s) in %s\n", t.Name, t.Type, rel(r.Config.Dir, dir))
	start := time.Now()
	for _, step := range steps {
		if step.Skip != nil && step.Skip() {
			continue
		}
		argv := append(append([]string{}, r.GlobalArgs...), step.Args...)
		fmt.Fprintf(r.Stdout, "  $ hgbuild %s\n", strings.Join(quoteAll(argv), " "))
		if r.DryRun {
			continue
		}
		cmd := exec.CommandContext(ctx, r.Self, argv...)
		cmd.Dir, cmd.Env = dir, env
		cmd.Stdout, cmd.Stderr, cmd.Stdin = r.Stdout, r.Stderr, os.Stdin
		run := r.Exec
		if run == nil {
			run = (*exec.Cmd).Run
		}
		if err := run(cmd); err != nil {
			return res, fmt.Errorf("target %q failed: %w", t.Name, err)
		}
	}
	if r.DryRun {
		r.describeOutputs(t, dir, output)
		return res, nil
	}

	outputs, err := r.gather(t, dir, output, start)
	if err != nil {
		return res, fmt.Errorf("target %q: %w", t.Name, err)
	}
	res.Outputs = outputs
	if t.Publish {
		if len(outputs) == 0 {
			return res, fmt.Errorf("target %q: publish is set but the build produced no outputs in %s", t.Name, rel(r.Config.Dir, output))
		}
		if r.Publish == nil {
			return res, errors.New("publishing is not available")
		}
		if err := r.Publish(res.BuildID, outputs); err != nil {
			return res, fmt.Errorf("target %q: %w", t.Name, err)
		}
	}
	res.Took = time.Since(start)
	summary := fmt.Sprintf("✓ %s in %.1fs", t.Name, res.Took.Seconds())
	if output != "" {
		summary += fmt.Sprintf(" → %s (%d file(s), %s)", rel(r.Config.Dir, output), len(outputs), sizeOf(outputs))
	}
	if t.Publish {
		summary += fmt.Sprintf(", published to build %s", res.BuildID)
	}
	fmt.Fprintln(r.Stdout, summary)
	return res, nil
}

func (r *Runner) buildID() string {
	for _, kv := range r.Env {
		if v, ok := strings.CutPrefix(kv, "HG_BUILD_ID="); ok && v != "" {
			return v
		}
	}
	if r.NewBuildID != nil {
		return r.NewBuildID()
	}
	return fmt.Sprintf("build-%d", time.Now().UnixNano())
}

// env is the target's environment: the base, the config's env, the
// target's env, its build session and (plugin targets) its output dir.
// HG_PROJECT_CONFIG points the child hgbuild at this same file.
func (r *Runner) env(t *Target, output, buildID string) []string {
	env := append([]string{}, r.Env...)
	set := func(k, v string) {
		prefix := k + "="
		for i, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				env[i] = prefix + v
				return
			}
		}
		env = append(env, prefix+v)
	}
	for _, m := range []map[string]string{r.Config.Env, t.Env} {
		for _, k := range sortedKeys(m) {
			set(k, m[k])
		}
	}
	set("HG_BUILD_ID", buildID)
	set(EnvFile, r.Config.Path)
	if t.Type == "plugin" && output != "" {
		set("HG_OUTPUT_DIR", output)
	}
	return env
}

// Step is one hgbuild invocation of a target.
type Step struct {
	// Args follow the hgbuild executable (after the global flags).
	Args []string
	// Skip, when set and true, skips the step (e.g. CMake is configured).
	Skip func() bool
}

// Commands returns the hgbuild invocations that build t in dir, writing
// outputs that hgbuild places itself into output.
func (t *Target) Commands(dir, output string, extra []string) ([]Step, error) {
	args := append(append([]string{}, t.Args...), extra...)
	project := t.Project
	if project == "" {
		project = "."
	}
	switch t.Type {
	case "make":
		return []Step{{Args: append([]string{"make"}, args...)}}, nil
	case "ninja":
		return []Step{{Args: append([]string{"ninja"}, args...)}}, nil
	case "wrap":
		return []Step{{Args: append(append([]string{"wrap"}, t.Command...), args...)}}, nil
	case "cmake":
		buildDir := t.BuildDir
		if buildDir == "" {
			buildDir = "build"
		}
		configure := Step{
			Args: append([]string{"wrap", "cmake", "-S", ".", "-B", buildDir}, t.ConfigureArgs...),
			Skip: func() bool { return exists(filepath.Join(dir, buildDir, "CMakeCache.txt")) },
		}
		build := []string{"wrap", "cmake", "--build", buildDir}
		if len(args) == 0 {
			args = []string{"--parallel", strconv.Itoa(2 * runtime.NumCPU())}
		}
		return []Step{configure, {Args: append(build, args...)}}, nil
	case "cargo":
		if len(args) == 0 {
			args = []string{"build", "--release"}
		}
		return []Step{{Args: append([]string{"cargo"}, args...)}}, nil
	case "tsc":
		return []Step{{Args: append([]string{"tsc", "-b", project}, args...)}}, nil
	case "flutter":
		f := t.Flutter
		mode := f.Mode
		if mode == "" {
			mode = "release"
		}
		a := []string{"flutter", "build", f.Target, "--project", project, "--build-mode", mode}
		if f.Flavor != "" {
			a = append(a, "--flavor", f.Flavor)
		}
		if f.Distribute {
			a = append(a, "--distribute-abis")
			if len(f.ABIs) > 0 {
				a = append(a, "--abis", strings.Join(f.ABIs, ","))
			}
		}
		if output != "" {
			a = append(a, "--output", output)
		}
		return []Step{{Args: append(a, args...)}}, nil
	case "unity":
		u := t.Unity
		a := []string{"unity", "build", u.Platform, "--project", project, "--build-method", u.BuildMethod}
		if u.Version != "" {
			a = append(a, "--unity-version", u.Version)
		}
		if u.ScriptingBackend != "" {
			a = append(a, "--scripting-backend", u.ScriptingBackend)
		}
		if u.DistributedIL2CPP {
			a = append(a, "--distributed-il2cpp")
		}
		if output != "" {
			a = append(a, "--output", output)
		}
		return []Step{{Args: append(a, args...)}}, nil
	case "plugin":
		a := []string{"build", "-t", t.Builder, project}
		return []Step{{Args: append(a, args...)}}, nil
	}
	return nil, fmt.Errorf("target %q: unknown type %q", t.Name, t.Type)
}

// writesOutput reports whether hgbuild itself writes the target's outputs
// into its output directory (instead of the build tool writing them in
// the project, to be collected through artifacts).
func (t *Target) writesOutput() bool {
	return t.Type == "flutter" || t.Type == "unity" || t.Type == "plugin"
}

// gather collects the target's outputs into output: the files hgbuild
// wrote there during this run, plus every artifacts match copied in.
func (r *Runner) gather(t *Target, dir, output string, since time.Time) ([]string, error) {
	if output == "" {
		return nil, nil
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create output %s: %w", output, err)
	}
	var files []string
	if t.writesOutput() {
		written, err := filesSince(output, since)
		if err != nil {
			return nil, err
		}
		files = append(files, written...)
	}
	for _, pattern := range t.Artifacts {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			return nil, fmt.Errorf("artifact pattern %q: %w", pattern, err)
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("artifact %q matched nothing in %s", pattern, rel(r.Config.Dir, dir))
		}
		for _, m := range matches {
			copied, err := copyInto(m, output)
			if err != nil {
				return nil, err
			}
			files = append(files, copied...)
		}
	}
	return dedupe(files), nil
}

func (r *Runner) describeOutputs(t *Target, dir, output string) {
	if output == "" {
		return
	}
	for _, pattern := range t.Artifacts {
		fmt.Fprintf(r.Stdout, "  copy %s → %s\n", filepath.Join(rel(r.Config.Dir, dir), pattern), rel(r.Config.Dir, output))
	}
	if t.Publish {
		fmt.Fprintf(r.Stdout, "  publish %s to the coordinator\n", rel(r.Config.Dir, output))
	}
}

// filesSince lists the regular files under dir modified at or after since.
func filesSince(dir string, since time.Time) ([]string, error) {
	var files []string
	cutoff := since.Add(-2 * time.Second) // coarse filesystem timestamps
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.ModTime().Before(cutoff) {
			files = append(files, p)
		}
		return nil
	})
	return files, err
}

// copyInto copies src (a file, or a directory recursively) into dir and
// returns the files written.
func copyInto(src, dir string) ([]string, error) {
	info, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	dest := filepath.Join(dir, filepath.Base(src))
	if !info.IsDir() {
		return []string{dest}, copyFile(src, dest, info.Mode())
	}
	var files []string
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		r, _ := filepath.Rel(src, p)
		target := filepath.Join(dest, r)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, target)
		return copyFile(p, target, fi.Mode())
	})
	return files, err
}

func copyFile(src, dest string, mode fs.FileMode) error {
	if same, _ := sameFile(src, dest); same {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode.Perm()|0o200)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func sameFile(a, b string) (bool, error) {
	ia, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false, nil
	}
	return os.SameFile(ia, ib), nil
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func dedupe(files []string) []string {
	seen := map[string]bool{}
	out := files[:0]
	for _, f := range files {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

func sizeOf(files []string) string {
	var n int64
	for _, f := range files {
		if info, err := os.Stat(f); err == nil {
			n += info.Size()
		}
	}
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func rel(base, p string) string {
	if p == "" {
		return "."
	}
	if r, err := filepath.Rel(base, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

func quoteAll(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'$") {
			out[i] = strconv.Quote(a)
		} else {
			out[i] = a
		}
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
