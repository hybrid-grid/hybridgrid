package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/cli/buildtimeout"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/project"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/rustwrap"
)

// resetClientGlobals restores hgbuild's option globals after a test.
func resetClientGlobals(t *testing.T) {
	t.Helper()
	saved := struct {
		coordinator              string
		timeout                  time.Duration
		direct, noFallback, verb bool
		insecure                 bool
		tlsCert, tlsKey, tlsCA   string
	}{coordinator, timeout, direct, noFallback, verbose, insecure, tlsCert, tlsKey, tlsCA}
	t.Cleanup(func() {
		coordinator, timeout, direct, noFallback, verbose = saved.coordinator, saved.timeout, saved.direct, saved.noFallback, saved.verb
		insecure, tlsCert, tlsKey, tlsCA = saved.insecure, saved.tlsCert, saved.tlsKey, saved.tlsCA
		projectCfg = nil
	})
	for _, k := range []string{"HG_COORDINATOR", "HG_TOKEN", timeoutEnv, buildtimeout.Env, rustwrap.TimeoutEnv, noDirectEnv, noFallbackEnv, "HG_VERBOSE", cacheDirEnv, noCacheEnv, cacheMaxMBEnv, cacheTTLHoursEnv} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func projectFromYAML(t *testing.T, yaml string) *project.Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hgbuild.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := project.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

const clientYAML = `
client:
  coordinator: cfg-host:9000
  token: cfg-token
  timeout: 45s
  compile_timeout: 7m
  build_timeout: 50m
  rustc_timeout: 25m
  direct: false
  fallback: false
  verbose: true
  insecure: false
  tls: {cert: c.pem, key: k.pem, ca: ca.pem}
cache:
  enabled: false
  dir: .hgcache
  max_size_mb: 512
  ttl_hours: 12
`

func TestApplyProjectClient_FillsUnsetOptions(t *testing.T) {
	resetClientGlobals(t)
	cfg := projectFromYAML(t, clientYAML)
	root := newRootCmd()
	if err := root.ParseFlags(nil); err != nil {
		t.Fatal(err)
	}
	applyProjectClient(root.PersistentFlags().Changed, cfg)

	if coordinator != "cfg-host:9000" || timeout != 45*time.Second || direct || !noFallback || !verbose || insecure {
		t.Fatalf("globals: coord=%q timeout=%v direct=%v noFallback=%v verbose=%v insecure=%v", coordinator, timeout, direct, noFallback, verbose, insecure)
	}
	if tlsCert != filepath.Join(cfg.Dir, "c.pem") || tlsCA != filepath.Join(cfg.Dir, "ca.pem") {
		t.Fatalf("tls paths not resolved against the config: %q %q", tlsCert, tlsCA)
	}
	if os.Getenv("HG_TOKEN") != "cfg-token" || os.Getenv(timeoutEnv) != "7m0s" {
		t.Fatalf("token/compile timeout not exported: %q %q", os.Getenv("HG_TOKEN"), os.Getenv(timeoutEnv))
	}
	if got := os.Getenv(buildtimeout.Env); got != "50m0s" {
		t.Fatalf("build timeout not exported: %q", got)
	}
	if got := os.Getenv(rustwrap.TimeoutEnv); got != "25m0s" {
		t.Fatalf("rustc timeout not exported: %q", got)
	}
	bc := clientBuildConfig()
	if !bc.DisableCache || bc.CacheDir != filepath.Join(cfg.Dir, ".hgcache") || bc.CacheMaxSize != 512 || bc.CacheTTLHours != 12 {
		t.Fatalf("cache config = %+v", bc)
	}
}

func TestApplyProjectClient_FlagsAndEnvWin(t *testing.T) {
	resetClientGlobals(t)
	cfg := projectFromYAML(t, clientYAML)
	t.Setenv("HG_TOKEN", "env-token")
	t.Setenv("HG_VERBOSE", "1")
	t.Setenv(cacheDirEnv, "/env/cache")
	root := newRootCmd()
	if err := root.ParseFlags([]string{"--coordinator=flag-host:9000", "--timeout=3m", "--direct=true"}); err != nil {
		t.Fatal(err)
	}
	verbose = false
	applyProjectClient(root.PersistentFlags().Changed, cfg)

	if coordinator != "flag-host:9000" || timeout != 3*time.Minute || !direct {
		t.Fatalf("flags lost: coord=%q timeout=%v direct=%v", coordinator, timeout, direct)
	}
	if verbose {
		t.Fatal("hgbuild.yaml overrode HG_VERBOSE")
	}
	if os.Getenv("HG_TOKEN") != "env-token" || clientBuildConfig().CacheDir != "/env/cache" {
		t.Fatal("hgbuild.yaml overrode the environment")
	}
}

func TestApplyProjectClient_AutoCoordinatorKeepsDiscovery(t *testing.T) {
	resetClientGlobals(t)
	cfg := projectFromYAML(t, "client:\n  coordinator: ${HG_COORDINATOR:-auto}\n")
	root := newRootCmd()
	_ = root.ParseFlags(nil)
	coordinator = ""
	applyProjectClient(root.PersistentFlags().Changed, cfg)
	if coordinator != "" {
		t.Fatalf("auto set coordinator to %q", coordinator)
	}
}

// TestRunCommand_FlagsBeatProjectConfig drives the real command line:
// a global flag given to `hgbuild run` must win over hgbuild.yaml and be
// passed on to the targets (it was silently overridden once).
func TestRunCommand_FlagsBeatProjectConfig(t *testing.T) {
	resetClientGlobals(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "hgbuild.yaml")
	if err := os.WriteFile(cfgPath, []byte("client:\n  direct: true\n  timeout: 45s\ntargets:\n  a: {type: make}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(project.EnvFile, cfgPath)

	root := newRootCmd()
	var out strings.Builder
	root.SetOut(&out)
	root.SetArgs([]string{"--direct=false", "run", "--dry-run"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if direct {
		t.Fatal("hgbuild.yaml overrode --direct=false")
	}
	if timeout != 45*time.Second {
		t.Fatalf("timeout = %v, want the config's 45s", timeout)
	}
	if !strings.Contains(out.String(), "hgbuild --direct=false make") {
		t.Fatalf("the flag was not passed to the target:\n%s", out.String())
	}
}
