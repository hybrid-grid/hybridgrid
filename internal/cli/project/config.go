// Package project reads hgbuild.yaml, the per-project configuration that
// lets an application integrate Hybrid-Grid with one file and one command:
// it sets every hgbuild client option (coordinator, token, timeouts, direct
// mode, fallback, TLS, cache, ...) and declares build targets whose outputs
// land in a chosen directory, so `"build": "hgbuild run"` in package.json,
// a Makefile or a CI step is the whole integration.
package project

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// FileNames are the names hgbuild looks for, in order, in the working
// directory and each parent.
var FileNames = []string{"hgbuild.yaml", "hgbuild.yml", ".hgbuild.yaml"}

// EnvFile names a config file explicitly; "off" disables lookup.
const EnvFile = "HG_PROJECT_CONFIG"

// ErrNotFound is returned by Find when no config file exists.
var ErrNotFound = errors.New("no hgbuild.yaml found")

// Config is a parsed hgbuild.yaml.
type Config struct {
	Version int `yaml:"version"`
	// Client holds hgbuild's own options. Command-line flags and HG_*
	// environment variables override them.
	Client Client `yaml:"client"`
	Cache  Cache  `yaml:"cache"`
	// Env is exported to every target's command.
	Env map[string]string `yaml:"env"`
	// Default is the target `hgbuild run` builds without arguments.
	Default string             `yaml:"default"`
	Targets map[string]*Target `yaml:"targets"`

	// Path is the file the config was read from; Dir its directory, which
	// relative paths in it are resolved against.
	Path string `yaml:"-"`
	Dir  string `yaml:"-"`
}

// Client mirrors hgbuild's global flags.
type Client struct {
	// Coordinator is host:port, or "auto" (or empty) for mDNS discovery.
	Coordinator string `yaml:"coordinator"`
	Token       string `yaml:"token"`
	// Timeout bounds one coordinator request, including one remote
	// compile (--timeout).
	Timeout Duration `yaml:"timeout"`
	// CompileTimeout bounds one remote compile of the compiler wrappers
	// (HG_TIMEOUT).
	CompileTimeout Duration `yaml:"compile_timeout"`
	// BuildTimeout bounds one Flutter or Unity build on a worker
	// (HG_BUILD_TIMEOUT, --build-timeout).
	BuildTimeout Duration `yaml:"build_timeout"`
	// RustcTimeout bounds one crate compiled on a worker by the cargo
	// wrapper (HG_RUSTC_TIMEOUT).
	RustcTimeout Duration `yaml:"rustc_timeout"`
	// Direct sends sources straight to the scheduled worker (--direct).
	Direct *bool `yaml:"direct"`
	// Fallback compiles locally when the cluster is unavailable.
	Fallback *bool   `yaml:"fallback"`
	Verbose  *bool   `yaml:"verbose"`
	Insecure *bool   `yaml:"insecure"`
	TLS      TLS     `yaml:"tls"`
	Tracing  Tracing `yaml:"tracing"`
}

// TLS configures mutual TLS to the coordinator.
type TLS struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
	CA   string `yaml:"ca"`
}

// Tracing configures OpenTelemetry export.
type Tracing struct {
	Enabled    *bool    `yaml:"enabled"`
	Endpoint   string   `yaml:"endpoint"`
	SampleRate *float64 `yaml:"sample_rate"`
}

// Cache configures the client's local compile cache.
type Cache struct {
	Enabled   *bool  `yaml:"enabled"`
	Dir       string `yaml:"dir"`
	MaxSizeMB int64  `yaml:"max_size_mb"`
	TTLHours  int    `yaml:"ttl_hours"`
}

// Target is one buildable thing.
type Target struct {
	Description string `yaml:"description"`
	// Type is make, ninja, cmake, wrap, cargo, tsc, flutter, unity or
	// plugin.
	Type string `yaml:"type"`
	// Dir is where the build runs, relative to the config file.
	Dir string `yaml:"dir"`
	// Args are passed to the build tool.
	Args []string `yaml:"args"`
	// Command is the program and arguments a wrap target runs under
	// hgbuild (e.g. ["cmake", "--build", "build"]).
	Command []string          `yaml:"command"`
	Env     map[string]string `yaml:"env"`
	// Output is where this target's finished outputs are gathered on
	// this machine, relative to the config file.
	Output string `yaml:"output"`
	// Artifacts are files (globs, relative to Dir) copied into Output
	// after the build. Flutter, Unity and plugin targets write their
	// outputs into Output themselves.
	Artifacts []string `yaml:"artifacts"`
	// Publish uploads the gathered outputs to the coordinator, to download
	// from the dashboard's build page.
	Publish   bool     `yaml:"publish"`
	DependsOn []string `yaml:"depends_on"`

	// Project is the project path for tsc, flutter, unity and plugin
	// targets, relative to Dir.
	Project string `yaml:"project"`
	// BuildDir is the CMake build directory (cmake targets, default
	// build); ConfigureArgs go to the configure step, which runs only
	// while BuildDir has no CMakeCache.txt.
	BuildDir      string   `yaml:"build_dir"`
	ConfigureArgs []string `yaml:"configure_args"`
	Flutter       *Flutter `yaml:"flutter"`
	Unity         *Unity   `yaml:"unity"`
	// Builder is the plugin builder id (plugin targets).
	Builder string `yaml:"builder"`

	// Name is the target's key in targets.
	Name string `yaml:"-"`
}

// Flutter configures a flutter target.
type Flutter struct {
	// Target is apk or appbundle.
	Target string `yaml:"target"`
	// Mode is debug, profile or release.
	Mode       string   `yaml:"mode"`
	Flavor     string   `yaml:"flavor"`
	Distribute bool     `yaml:"distribute_abis"`
	ABIs       []string `yaml:"abis"`
}

// Unity configures a unity target.
type Unity struct {
	Platform          string `yaml:"platform"`
	BuildMethod       string `yaml:"build_method"`
	Version           string `yaml:"version"`
	ScriptingBackend  string `yaml:"scripting_backend"`
	DistributedIL2CPP bool   `yaml:"distributed_il2cpp"`
}

// Duration is a time.Duration written as "90s" or "5m" in YAML.
type Duration time.Duration

// UnmarshalYAML parses a Go duration string.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("line %d: invalid duration %q (use e.g. 90s, 5m)", n.Line, s)
	}
	*d = Duration(v)
	return nil
}

// TargetTypes lists the supported target types.
var TargetTypes = []string{"make", "ninja", "cmake", "wrap", "cargo", "tsc", "flutter", "unity", "plugin"}

// Find returns the config file for dir: $HG_PROJECT_CONFIG when set, else
// the first of FileNames in dir or a parent directory.
func Find(dir string) (string, error) {
	if p := strings.TrimSpace(os.Getenv(EnvFile)); p != "" {
		if p == "off" {
			return "", ErrNotFound
		}
		return p, nil
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		for _, name := range FileNames {
			p := filepath.Join(dir, name)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNotFound
		}
		dir = parent
	}
}

// Load reads, expands and validates the config file at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	cfg, err := Parse(raw, os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	cfg.Path, cfg.Dir = abs, filepath.Dir(abs)
	return cfg, nil
}

// Parse expands ${VAR} references with lookup, decodes the YAML strictly
// (an unknown key is an error, so a typo does not silently do nothing) and
// validates the result.
func Parse(raw []byte, lookup func(string) (string, bool)) (*Config, error) {
	expanded, err := expand(string(raw), lookup)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(expanded)))
	dec.KnownFields(true)
	cfg := &Config{}
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) { // io.EOF: empty file
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

var refRe = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// expand replaces ${VAR} and ${VAR:-default}; $$ is a literal $. A
// reference to an unset variable without a default is an error, so a
// missing secret fails loudly instead of becoming an empty token.
func expand(s string, lookup func(string) (string, bool)) (string, error) {
	var missing []string
	out := refRe.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$$" {
			return "$"
		}
		sub := refRe.FindStringSubmatch(m)
		if v, ok := lookup(sub[1]); ok && v != "" {
			return v
		}
		if sub[2] != "" {
			return sub[3]
		}
		missing = append(missing, sub[1])
		return ""
	})
	if len(missing) > 0 {
		slices.Sort(missing)
		return "", fmt.Errorf("environment variable(s) not set: %s (set them, or give a default as ${VAR:-value})", strings.Join(slices.Compact(missing), ", "))
	}
	return out, nil
}

func (c *Config) validate() error {
	var errs []string
	if c.Version != 1 {
		errs = append(errs, fmt.Sprintf("version %d is not supported (use 1)", c.Version))
	}
	if c.Client.Tracing.SampleRate != nil && (*c.Client.Tracing.SampleRate < 0 || *c.Client.Tracing.SampleRate > 1) {
		errs = append(errs, "client.tracing.sample_rate must be between 0 and 1")
	}
	if (c.Client.TLS.Cert == "") != (c.Client.TLS.Key == "") {
		errs = append(errs, "client.tls.cert and client.tls.key must be set together")
	}
	if c.Cache.MaxSizeMB < 0 || c.Cache.TTLHours < 0 {
		errs = append(errs, "cache.max_size_mb and cache.ttl_hours must not be negative")
	}
	for _, name := range c.TargetNames() {
		t := c.Targets[name]
		if t == nil {
			errs = append(errs, fmt.Sprintf("target %q is empty", name))
			continue
		}
		t.Name = name
		errs = append(errs, t.validate(c)...)
	}
	if c.Default != "" && c.Targets[c.Default] == nil {
		errs = append(errs, fmt.Sprintf("default target %q is not defined", c.Default))
	}
	if len(errs) == 0 {
		if _, err := c.Order(c.TargetNames()); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid config:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}

func (t *Target) validate(c *Config) []string {
	var errs []string
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Sprintf("target %q: ", t.Name)+fmt.Sprintf(format, a...))
	}
	if !slices.Contains(TargetTypes, t.Type) {
		bad("type %q is not one of %s", t.Type, strings.Join(TargetTypes, ", "))
	}
	for _, dep := range t.DependsOn {
		if c.Targets[dep] == nil {
			bad("depends on undefined target %q", dep)
		}
	}
	if t.Publish && t.Output == "" && len(t.Artifacts) == 0 {
		bad("publish needs output or artifacts to know what to upload")
	}
	if len(t.Artifacts) > 0 && t.Output == "" {
		bad("artifacts are copied into output; set output")
	}
	switch t.Type {
	case "wrap":
		if len(t.Command) == 0 {
			bad("wrap needs command, e.g. command: [cmake, --build, build]")
		}
	case "flutter":
		if t.Flutter == nil {
			t.Flutter = &Flutter{}
		}
		if t.Flutter.Target == "" {
			t.Flutter.Target = "apk"
		}
		if t.Flutter.Target != "apk" && t.Flutter.Target != "appbundle" {
			bad("flutter.target must be apk or appbundle")
		}
		if t.Flutter.Mode != "" && !slices.Contains([]string{"debug", "profile", "release"}, t.Flutter.Mode) {
			bad("flutter.mode must be debug, profile or release")
		}
		if len(t.Flutter.ABIs) > 0 && !t.Flutter.Distribute {
			bad("flutter.abis applies only with flutter.distribute_abis: true")
		}
	case "unity":
		if t.Unity == nil || t.Unity.Platform == "" || t.Unity.BuildMethod == "" {
			bad("unity needs unity.platform and unity.build_method")
		}
	case "plugin":
		if t.Builder == "" {
			bad("plugin needs builder (the hg-exec-<id> builder id)")
		}
	}
	return errs
}

// TargetNames returns the target names, sorted.
func (c *Config) TargetNames() []string {
	names := make([]string, 0, len(c.Targets))
	for n := range c.Targets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Order returns the targets to build for names: each with its
// dependencies first, every target once. A dependency cycle is an error.
func (c *Config) Order(names []string) ([]*Target, error) {
	var order []*Target
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		t := c.Targets[name]
		if t == nil {
			return fmt.Errorf("target %q is not defined (have: %s)", name, strings.Join(c.TargetNames(), ", "))
		}
		switch state[name] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("dependency cycle: %s -> %s", strings.Join(path, " -> "), name)
		}
		state[name] = 1
		for _, dep := range t.DependsOn {
			if err := visit(dep, append(path, name)); err != nil {
				return err
			}
		}
		state[name] = 2
		order = append(order, t)
		return nil
	}
	for _, n := range names {
		if err := visit(n, nil); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// Resolve makes p absolute relative to the config's directory.
func (c *Config) Resolve(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.Dir, p)
}
