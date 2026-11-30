package project

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRun records each command and runs an optional side effect in its
// place (writing outputs as the real build would).
type fakeRun struct {
	cmds   []*exec.Cmd
	effect func(cmd *exec.Cmd) error
}

func (f *fakeRun) exec(cmd *exec.Cmd) error {
	f.cmds = append(f.cmds, cmd)
	if f.effect != nil {
		return f.effect(cmd)
	}
	return nil
}

func (f *fakeRun) argv(i int) string { return strings.Join(f.cmds[i].Args[1:], " ") }

func envOf(cmd *exec.Cmd, key string) string {
	for _, kv := range cmd.Env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

func loadTemp(t *testing.T, yaml string) *Config {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "hgbuild.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newRunner(cfg *Config, f *fakeRun) (*Runner, *bytes.Buffer) {
	out := &bytes.Buffer{}
	return &Runner{
		Config: cfg, Self: "/bin/hgbuild", Env: []string{"PATH=/usr/bin", "HG_BUILD_ID="},
		GlobalArgs: []string{"--coordinator=c:9000"},
		Stdout:     out, Stderr: out, Exec: f.exec,
		NewBuildID: func() string { return "build-test" },
	}, out
}

func TestCommands_PerType(t *testing.T) {
	cfg, err := Parse([]byte(fullConfig), lookup(map[string]string{"HG_TOKEN": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"lib":     {"make -j8"},
		"app":     {"wrap cmake -S . -B out -G Ninja", "wrap cmake --build out --parallel"},
		"android": {"flutter build appbundle --project mobile --build-mode release --distribute-abis --abis arm64 --output /o"},
		"game":    {"unity build linux --project . --build-method BuildScript.Build --unity-version 2022.3.1f1 --output /o"},
		"docs":    {"build -t mkdocs ."},
		"tool":    {"wrap bazel build //:tool"},
	}
	for name, want := range cases {
		steps, err := cfg.Targets[name].Commands("/p", "/o", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(steps) != len(want) {
			t.Fatalf("%s: %d steps, want %d", name, len(steps), len(want))
		}
		for i, w := range want {
			got := strings.Join(steps[i].Args, " ")
			if !strings.HasPrefix(got, w) {
				t.Errorf("%s step %d = %q, want prefix %q", name, i, got, w)
			}
		}
	}
	steps, _ := (&Target{Name: "c", Type: "cargo"}).Commands("/p", "", []string{"--locked"})
	if got := strings.Join(steps[0].Args, " "); got != "cargo --locked" {
		t.Errorf("cargo with extra args = %q", got)
	}
	steps, _ = (&Target{Name: "c", Type: "cargo"}).Commands("/p", "", nil)
	if got := strings.Join(steps[0].Args, " "); got != "cargo build --release" {
		t.Errorf("cargo default = %q", got)
	}
}

func TestRun_OrderEnvArtifactsAndPublish(t *testing.T) {
	cfg := loadTemp(t, `
env: {SHARED: "1"}
default: app
targets:
  lib:
    type: make
    dir: lib
  app:
    type: make
    depends_on: [lib]
    env: {OWN: "2"}
    output: dist
    artifacts: ["bin/app", "bin/assets"]
    publish: true
`)
	f := &fakeRun{effect: func(cmd *exec.Cmd) error {
		// The app build produces a binary and an asset directory.
		if cmd.Dir == cfg.Dir {
			for p, data := range map[string]string{"bin/app": "ELF", "bin/assets/a.txt": "A", "bin/assets/sub/b.txt": "B"} {
				full := filepath.Join(cmd.Dir, p)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
					return err
				}
			}
		}
		return nil
	}}
	if err := os.MkdirAll(filepath.Join(cfg.Dir, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, _ := newRunner(cfg, f)
	r.ExtraArgs = []string{"-j64"}
	var published []string
	var publishedBuild string
	r.Publish = func(buildID string, files []string) error {
		publishedBuild, published = buildID, files
		return nil
	}

	results, err := r.Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.cmds) != 2 || f.argv(0) != "--coordinator=c:9000 make" || f.argv(1) != "--coordinator=c:9000 make -j64" {
		t.Fatalf("commands = %q, %q (dependency first, extra args only for the named target)", f.argv(0), f.argv(1))
	}
	if f.cmds[0].Dir != filepath.Join(cfg.Dir, "lib") {
		t.Fatalf("lib ran in %s", f.cmds[0].Dir)
	}
	app := f.cmds[1]
	if envOf(app, "SHARED") != "1" || envOf(app, "OWN") != "2" || envOf(app, "HG_BUILD_ID") != "build-test" || envOf(app, EnvFile) != cfg.Path {
		t.Fatalf("app env = %v", app.Env)
	}
	dist := filepath.Join(cfg.Dir, "dist")
	for _, p := range []string{"app", "assets/a.txt", "assets/sub/b.txt"} {
		if _, err := os.Stat(filepath.Join(dist, p)); err != nil {
			t.Errorf("output lacks %s: %v", p, err)
		}
	}
	if len(results[1].Outputs) != 3 || len(published) != 3 || publishedBuild != "build-test" {
		t.Fatalf("outputs=%v published=%v build=%q", results[1].Outputs, published, publishedBuild)
	}
}

func TestRun_PluginOutputsAreGathered(t *testing.T) {
	cfg := loadTemp(t, "targets:\n  docs: {type: plugin, builder: mkdocs, output: site, publish: true}\n")
	f := &fakeRun{effect: func(cmd *exec.Cmd) error {
		out := envOf(cmd, "HG_OUTPUT_DIR")
		if out != filepath.Join(cfg.Dir, "site") {
			return errors.New("HG_OUTPUT_DIR not set to the target output: " + out)
		}
		if err := os.MkdirAll(out, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, "index.html"), []byte("<html>"), 0o644)
	}}
	r, _ := newRunner(cfg, f)
	var published []string
	r.Publish = func(_ string, files []string) error { published = files; return nil }
	if _, err := r.Run(context.Background(), []string{"docs"}); err != nil {
		t.Fatal(err)
	}
	if len(published) != 1 || filepath.Base(published[0]) != "index.html" {
		t.Fatalf("published = %v", published)
	}
}

func TestRun_Failures(t *testing.T) {
	t.Run("build fails", func(t *testing.T) {
		cfg := loadTemp(t, "targets:\n  a: {type: make}\n  b: {type: make, depends_on: [a]}\n")
		f := &fakeRun{effect: func(*exec.Cmd) error { return errors.New("exit status 2") }}
		r, _ := newRunner(cfg, f)
		if _, err := r.Run(context.Background(), []string{"b"}); err == nil || !strings.Contains(err.Error(), `target "a" failed`) {
			t.Fatalf("err = %v", err)
		}
		if len(f.cmds) != 1 {
			t.Fatal("kept going after a dependency failed")
		}
	})
	t.Run("artifact missing", func(t *testing.T) {
		cfg := loadTemp(t, "targets:\n  a: {type: make, output: dist, artifacts: [app]}\n")
		r, _ := newRunner(cfg, &fakeRun{})
		if _, err := r.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), `artifact "app" matched nothing`) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("publish with nothing built", func(t *testing.T) {
		cfg := loadTemp(t, "targets:\n  a: {type: flutter, output: dist, publish: true}\n")
		r, _ := newRunner(cfg, &fakeRun{})
		r.Publish = func(string, []string) error { return nil }
		if _, err := r.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "produced no outputs") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("ambiguous default", func(t *testing.T) {
		cfg := loadTemp(t, "targets:\n  a: {type: make}\n  b: {type: make}\n")
		r, _ := newRunner(cfg, &fakeRun{})
		if _, err := r.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "name one (a, b)") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRun_DryRunExecutesNothing(t *testing.T) {
	cfg := loadTemp(t, "targets:\n  a: {type: make, args: [-j4], output: dist, artifacts: [app], publish: true}\n")
	f := &fakeRun{}
	r, out := newRunner(cfg, f)
	r.DryRun = true
	if _, err := r.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(f.cmds) != 0 {
		t.Fatal("dry run executed a command")
	}
	for _, want := range []string{"$ hgbuild --coordinator=c:9000 make -j4", "copy app → dist", "publish dist"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run output lacks %q:\n%s", want, out)
		}
	}
}

func TestRun_CMakeConfiguresOnce(t *testing.T) {
	cfg := loadTemp(t, "targets:\n  a: {type: cmake}\n")
	f := &fakeRun{}
	r, _ := newRunner(cfg, f)
	if _, err := r.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(f.cmds) != 2 {
		t.Fatalf("first run: %d commands, want configure + build", len(f.cmds))
	}
	if err := os.MkdirAll(filepath.Join(cfg.Dir, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.Dir, "build", "CMakeCache.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f.cmds = nil
	if _, err := r.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(f.cmds) != 1 || !strings.Contains(f.argv(0), "cmake --build build") {
		t.Fatalf("configured run: %d commands", len(f.cmds))
	}
}
