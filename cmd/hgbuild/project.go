package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/h3nr1-d14z/hybridgrid/internal/cli/build"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/buildtimeout"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/project"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/rustwrap"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/taskid"
)

// Cache settings for the compiler wrappers, set from hgbuild.yaml's cache
// section or by the user.
const (
	cacheDirEnv      = "HG_CACHE_DIR"
	noCacheEnv       = "HG_NO_CACHE"
	cacheMaxMBEnv    = "HG_CACHE_MAX_MB"
	cacheTTLHoursEnv = "HG_CACHE_TTL_HOURS"
)

var (
	// projectCfg is the hgbuild.yaml in effect, nil without one.
	projectCfg *project.Config
	// projectFile is --file: an explicit hgbuild.yaml for this run.
	projectFile string
)

// commandsWithoutProject do not read hgbuild.yaml: init creates it, and a
// broken file must not stop version or init from running.
var commandsWithoutProject = map[string]bool{"init": true, "version": true}

// loadProjectConfig finds hgbuild.yaml (from --file, $HG_PROJECT_CONFIG, or
// the working directory upwards) and applies its client settings. A file
// that exists but does not parse is an error for every command: silently
// building with different settings than the project declares is worse.
func loadProjectConfig(cmd *cobra.Command) error {
	if commandsWithoutProject[cmd.Name()] {
		return nil
	}
	path := projectFile
	if path == "" {
		p, err := project.Find(".")
		if errors.Is(err, project.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		path = p
	}
	cfg, err := project.Load(path)
	if err != nil {
		return err
	}
	projectCfg = cfg
	applyProjectClient(func(name string) bool { return flagChanged(cmd, name) }, cfg)
	return nil
}

// flagChanged reports whether the user set the global flag name. Cobra
// records a global flag as changed on the flag set it parsed it with: the
// subcommand's (which inherits the root's persistent flags) or, before the
// subcommand name with TraverseChildren, the root's.
func flagChanged(cmd *cobra.Command, name string) bool {
	for _, fs := range []*pflag.FlagSet{cmd.Flags(), cmd.InheritedFlags(), cmd.Root().PersistentFlags(), cmd.Root().Flags()} {
		if fs.Changed(name) {
			return true
		}
	}
	return false
}

// applyProjectClient sets hgbuild's options from cfg wherever neither a
// command-line flag nor the matching HG_* environment variable did:
// flags > environment > hgbuild.yaml > built-in defaults. Settings that
// the wrapped build tools' compiler invocations need are exported to the
// environment, which those child processes inherit.
func applyProjectClient(changed func(flag string) bool, cfg *project.Config) {
	c := cfg.Client
	unset := func(flag string, envs ...string) bool {
		if flag != "" && changed(flag) {
			return false
		}
		for _, e := range envs {
			if strings.TrimSpace(os.Getenv(e)) != "" {
				return false
			}
		}
		return true
	}
	setenv := func(key, value string) {
		if os.Getenv(key) == "" {
			_ = os.Setenv(key, value)
		}
	}

	if c.Coordinator != "" && c.Coordinator != "auto" && unset("coordinator", "HG_COORDINATOR") {
		coordinator = c.Coordinator
	}
	if c.Token != "" {
		setenv("HG_TOKEN", c.Token)
	}
	if c.Timeout > 0 && unset("timeout") {
		timeout = time.Duration(c.Timeout)
	}
	if c.CompileTimeout > 0 {
		setenv(timeoutEnv, time.Duration(c.CompileTimeout).String())
	}
	if c.BuildTimeout > 0 {
		setenv(buildtimeout.Env, time.Duration(c.BuildTimeout).String())
	}
	if c.RustcTimeout > 0 {
		setenv(rustwrap.TimeoutEnv, time.Duration(c.RustcTimeout).String())
	}
	if c.Direct != nil && unset("direct", noDirectEnv) {
		direct = *c.Direct
	}
	if c.Fallback != nil && unset("no-fallback", noFallbackEnv) {
		noFallback = !*c.Fallback
	}
	if c.Verbose != nil && unset("verbose", "HG_VERBOSE") {
		verbose = *c.Verbose
	}
	if c.Insecure != nil && unset("insecure") {
		insecure = *c.Insecure
	}
	if c.TLS.Cert != "" && unset("tls-cert") {
		tlsCert = cfg.Resolve(c.TLS.Cert)
	}
	if c.TLS.Key != "" && unset("tls-key") {
		tlsKey = cfg.Resolve(c.TLS.Key)
	}
	if c.TLS.CA != "" && unset("tls-ca") {
		tlsCA = cfg.Resolve(c.TLS.CA)
	}
	if c.Tracing.Enabled != nil && unset("tracing-enable") {
		tracingEnable = *c.Tracing.Enabled
	}
	if c.Tracing.Endpoint != "" && unset("tracing-endpoint") {
		tracingEndpoint = c.Tracing.Endpoint
	}
	if c.Tracing.SampleRate != nil && unset("tracing-sample-rate") {
		tracingSampleRate = *c.Tracing.SampleRate
	}

	cc := cfg.Cache
	if cc.Enabled != nil && !*cc.Enabled {
		setenv(noCacheEnv, "1")
	}
	if cc.Dir != "" {
		setenv(cacheDirEnv, cfg.Resolve(cc.Dir))
	}
	if cc.MaxSizeMB > 0 {
		setenv(cacheMaxMBEnv, strconv.FormatInt(cc.MaxSizeMB, 10))
	}
	if cc.TTLHours > 0 {
		setenv(cacheTTLHoursEnv, strconv.Itoa(cc.TTLHours))
	}
}

// clientBuildConfig is the compile service configuration with the cache
// settings from the environment (HG_CACHE_*, HG_NO_CACHE).
func clientBuildConfig() build.Config {
	cfg := build.DefaultConfig()
	if v := strings.TrimSpace(os.Getenv(cacheDirEnv)); v != "" {
		cfg.CacheDir = v
	}
	if v := strings.TrimSpace(os.Getenv(noCacheEnv)); v != "" && v != "0" {
		cfg.DisableCache = true
	}
	if n, err := strconv.ParseInt(os.Getenv(cacheMaxMBEnv), 10, 64); err == nil && n > 0 {
		cfg.CacheMaxSize = n
	}
	if n, err := strconv.Atoi(os.Getenv(cacheTTLHoursEnv)); err == nil && n > 0 {
		cfg.CacheTTLHours = n
	}
	return cfg
}

func newRunCmd() *cobra.Command {
	var list, dryRun bool
	cmd := &cobra.Command{
		Use:   "run [target...] [-- tool-args...]",
		Short: "Build targets declared in hgbuild.yaml",
		Long: `Builds the targets declared in hgbuild.yaml (found in the working
directory or a parent; see hgbuild init). Each target runs the matching
hgbuild command (make, ninja, cmake, cargo, tsc, flutter, unity or a plugin
builder) with the project's client settings, after its depends_on targets;
its outputs are gathered into its output directory and, with publish, also
uploaded to the coordinator for download from the dashboard.

Without a target the default one is built. Arguments after -- are passed to
the build tool of the targets named on the command line.`,
		Example: `  hgbuild run                 # the default target
  hgbuild run app web         # two targets (and their dependencies)
  hgbuild run app -- -j64     # extra arguments for make/ninja/cargo/...
  hgbuild run --list
  hgbuild run --dry-run       # print the commands without running them

  # package.json
  "scripts": { "build": "hgbuild run", "build:android": "hgbuild run android" }`,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if projectCfg == nil {
				return errors.New("no hgbuild.yaml found here or in a parent directory (create one with: hgbuild init)")
			}
			targets, extra := args, []string(nil)
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				targets, extra = args[:dash], args[dash:]
			}
			if list {
				printTargets(cmd, projectCfg)
				return nil
			}
			self, err := os.Executable()
			if err != nil {
				return fmt.Errorf("cannot locate the hgbuild executable: %w", err)
			}
			r := &project.Runner{
				Config:     projectCfg,
				Self:       self,
				GlobalArgs: changedRootFlags(cmd),
				Env:        os.Environ(),
				ExtraArgs:  extra,
				DryRun:     dryRun,
				Stdout:     cmd.OutOrStdout(),
				Stderr:     cmd.ErrOrStderr(),
				Publish:    uploadArtifacts,
				NewBuildID: taskid.BuildSessionID,
			}
			_, err = r.Run(cmd.Context(), targets)
			return err
		},
	}
	cmd.Flags().BoolVar(&list, "list", false, "list the targets and exit")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the commands without running them")
	return cmd
}

// changedRootFlags are the global flags given to this invocation, passed on
// to the targets' hgbuild processes.
func changedRootFlags(cmd *cobra.Command) []string {
	var args []string
	cmd.Root().PersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Name == "project-config" || !flagChanged(cmd, f.Name) {
			return // the targets get the config through HG_PROJECT_CONFIG
		}
		args = append(args, "--"+f.Name+"="+f.Value.String())
	})
	return args
}

func printTargets(cmd *cobra.Command, cfg *project.Config) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Targets in %s:\n", cfg.Path)
	for _, name := range cfg.TargetNames() {
		t := cfg.Targets[name]
		mark := " "
		if name == cfg.Default {
			mark = "*"
		}
		line := fmt.Sprintf(" %s %-16s %-8s", mark, name, t.Type)
		if t.Output != "" {
			line += " → " + t.Output
		}
		if len(t.DependsOn) > 0 {
			line += "  (after " + strings.Join(t.DependsOn, ", ") + ")"
		}
		if t.Description != "" {
			line += "  " + t.Description
		}
		fmt.Fprintln(out, line)
	}
	if cfg.Default != "" {
		fmt.Fprintln(out, "(* default)")
	}
}

func newInitCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create hgbuild.yaml for this project",
		Long: `Detects the project's build systems (CMake, Make, Ninja, Cargo, a
TypeScript project, Flutter, Unity) and writes a commented hgbuild.yaml with
a target for each, plus the client settings (coordinator, token, timeouts,
cache). Edit it, then build with: hgbuild run`,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			path := filepath.Join(dir, project.FileNames[0])
			if _, err := os.Stat(path); err == nil && !force {
				return fmt.Errorf("%s already exists (use --force to overwrite)", path)
			}
			found := project.Detect(dir)
			if err := os.WriteFile(path, []byte(project.Template(found)), 0o644); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Created %s", path)
			if len(found) == 0 {
				fmt.Fprintln(out, " (no build system detected; edit the example target)")
			} else {
				names := make([]string, len(found))
				for i, d := range found {
					names[i] = d.Name + " (" + d.Why + ")"
				}
				fmt.Fprintf(out, " with targets: %s\n", strings.Join(names, ", "))
			}
			fmt.Fprintln(out, "Next: review it, then run `hgbuild run --dry-run` and `hgbuild run`.")
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing hgbuild.yaml")
	return cmd
}

// printProjectSettings is the project part of `hgbuild config show`.
func printProjectSettings(cmd *cobra.Command) {
	out := cmd.OutOrStdout()
	if projectCfg == nil {
		fmt.Fprintln(out, "Project:     (no hgbuild.yaml; create one with `hgbuild init`)")
	} else {
		fmt.Fprintf(out, "Project:     %s (%d target(s))\n", projectCfg.Path, len(projectCfg.Targets))
	}
	coord := coordinator
	if coord == "" {
		coord = os.Getenv("HG_COORDINATOR")
	}
	if coord == "" {
		coord = "auto (mDNS)"
	}
	bc := clientBuildConfig()
	cacheState := bc.CacheDir
	if bc.DisableCache {
		cacheState = "disabled"
	}
	fmt.Fprintln(out, "Effective client settings (flags > HG_* env > hgbuild.yaml > defaults):")
	fmt.Fprintf(out, "  coordinator      %s\n", coord)
	fmt.Fprintf(out, "  token            %s\n", map[bool]string{true: "set", false: "not set"}[os.Getenv("HG_TOKEN") != ""])
	fmt.Fprintf(out, "  timeout          %s\n", timeout)
	fmt.Fprintf(out, "  compile timeout  %s\n", compileTimeout())
	fmt.Fprintf(out, "  direct           %t\n", directEnabled())
	fmt.Fprintf(out, "  fallback         %t\n", fallbackEnabled())
	fmt.Fprintf(out, "  tls              %t\n", tlsCert != "")
	fmt.Fprintf(out, "  cache            %s (%d MB, %dh)\n", cacheState, bc.CacheMaxSize, bc.CacheTTLHours)
}
