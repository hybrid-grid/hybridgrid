package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func lookup(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := env[k]; return v, ok }
}

const fullConfig = `
version: 1
client:
  coordinator: ${HG_COORDINATOR:-auto}
  token: ${HG_TOKEN}
  timeout: 90s
  compile_timeout: 10m
  build_timeout: 45m
  direct: false
  fallback: true
  verbose: true
  tls: { cert: certs/c.pem, key: certs/k.pem, ca: certs/ca.pem }
  tracing: { enabled: true, endpoint: "otel:4317", sample_rate: 0.5 }
cache:
  enabled: true
  dir: .hgcache
  max_size_mb: 2048
  ttl_hours: 24
env:
  CFLAGS: -O2
default: app
targets:
  lib:
    type: make
    dir: lib
    args: ["-j8"]
  app:
    description: the binary
    type: cmake
    build_dir: out
    configure_args: ["-G", "Ninja"]
    depends_on: [lib]
    output: dist
    artifacts: ["out/app"]
    publish: true
  android:
    type: flutter
    project: mobile
    flutter: { target: appbundle, mode: release, distribute_abis: true, abis: [arm64] }
    output: dist/android
  game:
    type: unity
    unity: { platform: linux, build_method: BuildScript.Build, version: "2022.3.1f1" }
    output: dist/game
  docs:
    type: plugin
    builder: mkdocs
    output: dist/docs
  tool:
    type: wrap
    command: [bazel, build]
    args: ["//:tool"]
`

func TestParse_FullConfig(t *testing.T) {
	cfg, err := Parse([]byte(fullConfig), lookup(map[string]string{"HG_TOKEN": "s3cret"}))
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Client
	if c.Coordinator != "auto" || c.Token != "s3cret" || time.Duration(c.Timeout) != 90*time.Second || time.Duration(c.CompileTimeout) != 10*time.Minute || time.Duration(c.BuildTimeout) != 45*time.Minute {
		t.Fatalf("client = %+v", c)
	}
	if c.Direct == nil || *c.Direct || c.Fallback == nil || !*c.Fallback || c.TLS.CA != "certs/ca.pem" || *c.Tracing.SampleRate != 0.5 {
		t.Fatalf("client = %+v", c)
	}
	if cfg.Cache.Dir != ".hgcache" || cfg.Cache.MaxSizeMB != 2048 || cfg.Env["CFLAGS"] != "-O2" {
		t.Fatalf("cache/env = %+v %v", cfg.Cache, cfg.Env)
	}
	if len(cfg.Targets) != 6 || cfg.Targets["app"].Name != "app" || cfg.Targets["android"].Flutter.Target != "appbundle" {
		t.Fatalf("targets = %v", cfg.TargetNames())
	}
}

func TestParse_Errors(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        map[string]string
		want       string
	}{
		{"unknown key (typo)", "targets:\n  a:\n    type: make\n    outptu: dist\n", nil, "field outptu not found"},
		{"unset variable", "client:\n  token: ${HG_TOKEN}\n", nil, "HG_TOKEN"},
		{"bad duration", "client:\n  timeout: soon\n", nil, `invalid duration "soon"`},
		{"bad type", "targets:\n  a:\n    type: gradle\n", nil, `type "gradle" is not one of`},
		{"missing dependency", "targets:\n  a:\n    type: make\n    depends_on: [b]\n", nil, `depends on undefined target "b"`},
		{"cycle", "targets:\n  a: {type: make, depends_on: [b]}\n  b: {type: make, depends_on: [a]}\n", nil, "dependency cycle"},
		{"default undefined", "default: x\ntargets:\n  a: {type: make}\n", nil, `default target "x"`},
		{"wrap without command", "targets:\n  a: {type: wrap}\n", nil, "wrap needs command"},
		{"unity without method", "targets:\n  a: {type: unity, unity: {platform: linux}}\n", nil, "unity needs"},
		{"plugin without builder", "targets:\n  a: {type: plugin}\n", nil, "plugin needs builder"},
		{"publish without outputs", "targets:\n  a: {type: make, publish: true}\n", nil, "publish needs output"},
		{"artifacts without output", "targets:\n  a: {type: make, artifacts: [app]}\n", nil, "set output"},
		{"tls half set", "client:\n  tls: {cert: a.pem}\n", nil, "set together"},
		{"version", "version: 2\n", nil, "version 2"},
		{"flutter target", "targets:\n  a: {type: flutter, flutter: {target: ipa}}\n", nil, "apk or appbundle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml), lookup(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestExpand(t *testing.T) {
	got, err := expand("a=${A} b=${B:-dflt} c=${C:-} cost=$$5", lookup(map[string]string{"A": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if got != "a=1 b=dflt c= cost=$5" {
		t.Fatalf("expand = %q", got)
	}
}

func TestParse_Empty(t *testing.T) {
	cfg, err := Parse(nil, lookup(nil))
	if err != nil || cfg.Version != 1 || len(cfg.Targets) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestOrder(t *testing.T) {
	cfg, err := Parse([]byte(`
targets:
  app: {type: make, depends_on: [lib, gen]}
  lib: {type: make, depends_on: [gen]}
  gen: {type: make}
  other: {type: make}
`), lookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	order, err := cfg.Order([]string{"app", "lib"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tg := range order {
		names = append(names, tg.Name)
	}
	if strings.Join(names, ",") != "gen,lib,app" {
		t.Fatalf("order = %v", names)
	}
	if _, err := cfg.Order([]string{"nope"}); err == nil || !strings.Contains(err.Error(), "have: app, gen, lib, other") {
		t.Fatalf("unknown target err = %v", err)
	}
}

func TestFind(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvFile, "")
	if _, err := Find(sub); err != ErrNotFound {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	cfgPath := filepath.Join(root, "hgbuild.yaml")
	if err := os.WriteFile(cfgPath, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Find(sub)
	if err != nil || got != cfgPath {
		t.Fatalf("Find = %q, %v; want the parent's file", got, err)
	}

	t.Setenv(EnvFile, "/elsewhere/hgbuild.yaml")
	if got, _ := Find(sub); got != "/elsewhere/hgbuild.yaml" {
		t.Fatalf("Find = %q, want the env override", got)
	}
	t.Setenv(EnvFile, "off")
	if _, err := Find(sub); err != ErrNotFound {
		t.Fatalf("off: err = %v", err)
	}
}

func TestLoad_ResolvesAgainstFileDir(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "hgbuild.yaml")
	if err := os.WriteFile(p, []byte("targets:\n  a: {type: make, output: dist}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Resolve("dist"); got != filepath.Join(cfg.Dir, "dist") {
		t.Fatalf("Resolve = %q", got)
	}
	// Windows has no unix-rooted paths, so an absolute path there must
	// carry a volume or UNC prefix for Resolve to leave it alone.
	abs := filepath.Join(cfg.Dir, "abs")
	if got := cfg.Resolve(abs); got != abs {
		t.Fatalf("Resolve abs = %q, want %q", got, abs)
	}
}
