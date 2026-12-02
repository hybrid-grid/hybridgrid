package rustwrap

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// cargoLib is how cargo invokes rustc for a library crate.
func cargoLib(outDir string) []string {
	return []string{
		"--crate-name", "mylib", "--edition=2021", "src/lib.rs",
		"--error-format=json", "--json=diagnostic-rendered-ansi,artifacts,future-incompat",
		"--crate-type", "lib", "--emit=dep-info,metadata,link",
		"-C", "opt-level=3", "-C", "metadata=abc123", "-C", "extra-filename=-abc123",
		"-Cincremental=/proj/target/release/incremental",
		"--out-dir", outDir,
		"-L", "dependency=/proj/target/release/deps",
		"--extern", "serde=/proj/target/release/deps/libserde-1.rmeta",
		"--extern", "noprelude:alloc=/proj/target/release/deps/liballoc-2.rlib",
		"--cap-lints", "allow",
	}
}

// skipOnWindows skips tests of the remote path: Main only distributes
// rustc on POSIX hosts (these tests use "/proj"-style client paths, which
// are not absolute on Windows) and fake compilers are /bin/sh scripts.
func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("remote rustc is POSIX-only; uses POSIX paths and /bin/sh shims")
	}
}

func TestParseDistributesOnlyLibraryCrates(t *testing.T) {
	skipOnWindows(t)
	inv, ok := parse(cargoLib("/proj/target/release/deps"), "/proj")
	if !ok {
		t.Fatal("library crate not distributable")
	}
	if inv.crateName != "mylib" || inv.input != "/proj/src/lib.rs" || inv.outDir != "/proj/target/release/deps" {
		t.Fatalf("parsed %+v", inv)
	}
	if strings.Join(inv.externs, ",") != "/proj/target/release/deps/libserde-1.rmeta,/proj/target/release/deps/liballoc-2.rlib" {
		t.Fatalf("externs %v", inv.externs)
	}

	local := map[string][]string{
		"version query":   {"-vV"},
		"print":           {"-", "--crate-name", "___", "--print=file-names", "--crate-type", "lib"},
		"binary":          {"--crate-name", "app", "src/main.rs", "--crate-type", "bin", "--out-dir", "/o"},
		"default bin":     {"--crate-name", "app", "src/main.rs", "--out-dir", "/o"},
		"proc macro":      {"--crate-name", "derive", "src/lib.rs", "--crate-type", "proc-macro", "--out-dir", "/o"},
		"build script":    {"--crate-name", "build_script_build", "build.rs", "--crate-type", "lib", "--out-dir", "/o"},
		"tests":           {"--crate-name", "mylib", "src/lib.rs", "--test", "--out-dir", "/o"},
		"explicit output": {"--crate-name", "mylib", "src/lib.rs", "--crate-type", "lib", "--emit=link=/x.rlib", "--out-dir", "/o"},
		"arg file":        {"@/tmp/args"},
	}
	for name, args := range local {
		if _, ok := parse(args, "/proj"); ok {
			t.Errorf("%s: distributable, want local", name)
		}
	}
}

func TestRemoteArgsPlaceholdersPathsAndDropsIncremental(t *testing.T) {
	skipOnWindows(t)
	inv, _ := parse(cargoLib("target/release/deps"), "/proj")
	got := strings.Join(inv.remoteArgs("/proj", "{R}"), " ")
	for _, want := range []string{
		"{R}/proj/src/lib.rs",
		"--out-dir {R}/proj/target/release/deps",
		"-L dependency={R}/proj/target/release/deps",
		"--extern serde={R}/proj/target/release/deps/libserde-1.rmeta",
		"--extern noprelude:alloc={R}/proj/target/release/deps/liballoc-2.rlib",
		"--emit dep-info,metadata,link",
		"-C metadata=abc123",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("remote args missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "incremental") {
		t.Errorf("incremental not dropped:\n%s", got)
	}
}

func TestDepInfoArgs(t *testing.T) {
	inv, _ := parse(cargoLib("/proj/target/release/deps"), "/proj")
	got := strings.Join(inv.depInfoArgs("/tmp/d"), " ")
	if !strings.Contains(got, "--emit dep-info --out-dir /tmp/d -Z binary-dep-depinfo") {
		t.Fatalf("dep-info args:\n%s", got)
	}
	for _, gone := range []string{"metadata,link", "--error-format", "incremental", "--out-dir /proj"} {
		if strings.Contains(got, gone) {
			t.Errorf("dep-info args keep %q:\n%s", gone, got)
		}
	}
}

func TestParseDepInfo(t *testing.T) {
	d := `/tmp/d/mylib-abc.d: src/lib.rs src/my\ file.rs /proj/target/release/deps/libserde-1.rmeta /sysroot/lib/rustlib/libstd-x.rlib

src/lib.rs:
src/my\ file.rs:

# env-dep:CARGO_PKG_VERSION=0.1.0
# env-dep:MY_FLAG
`
	got, err := parseDepInfo(strings.NewReader(d))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.files, "|") != "src/lib.rs|src/my file.rs|/proj/target/release/deps/libserde-1.rmeta|/sysroot/lib/rustlib/libstd-x.rlib" {
		t.Fatalf("files %q", got.files)
	}
	if strings.Join(got.envDeps, ",") != "CARGO_PKG_VERSION,MY_FLAG" {
		t.Fatalf("env deps %v", got.envDeps)
	}

	skipOnWindows(t) // inputs() resolves the POSIX client paths above
	inv, _ := parse(cargoLib("/proj/target/release/deps"), "/proj")
	inputs := inv.inputs(got.files, "/proj", "/sysroot")
	want := "/proj/src/lib.rs|/proj/src/my file.rs|/proj/target/release/deps/liballoc-2.rlib|/proj/target/release/deps/libserde-1.rmeta"
	if strings.Join(inputs, "|") != want {
		t.Fatalf("inputs %q\nwant   %q", inputs, want)
	}
}

func outputsOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(content))
	}
	tw.Close()
	return buf.Bytes()
}

func TestExtractOutputs(t *testing.T) {
	dir := t.TempDir()
	if err := extractOutputs(outputsOf(t, map[string]string{"libmylib-abc.rlib": "rlib"}), dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "libmylib-abc.rlib")); string(got) != "rlib" {
		t.Fatalf("rlib = %q", got)
	}
	if err := extractOutputs(outputsOf(t, map[string]string{"../escape.rlib": "x"}), dir); err == nil {
		t.Fatal("escaping output accepted")
	}
	if err := extractOutputs(nil, dir); err == nil {
		t.Fatal("empty outputs accepted")
	}
}

func TestExtractOutputsLimit(t *testing.T) {
	archive := outputsOf(t, map[string]string{"liba.rlib": "12345", "libb.rlib": "12345"})
	tests := []struct {
		name    string
		limit   int64
		wantErr bool
	}{
		{"within limit", 10, false},
		{"total over limit", 9, true},
		{"single file over limit", 4, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			err := extractOutputsLimit(archive, dir, tt.limit)
			if tt.wantErr && !errors.Is(err, ErrOutputTooLarge) {
				t.Fatalf("err = %v, want ErrOutputTooLarge", err)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// fakeRustc writes a script that records its arguments and succeeds,
// or fails when FAKE_RUSTC_FAIL is set.
func fakeRustc(t *testing.T) (path, record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "calls")
	path = filepath.Join(dir, "rustc")
	script := "#!/bin/sh\necho \"$@\" >> " + record + "\n[ -n \"$FAKE_RUSTC_FAIL\" ] && exit 3\nexit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, record
}

func TestMainRunsLocallyWhenNotDistributable(t *testing.T) {
	skipOnWindows(t)
	rustc, record := fakeRustc(t)
	var out, errOut bytes.Buffer
	code := Main(context.Background(), Deps{}, []string{rustc, "-vV"}, nil, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if calls, _ := os.ReadFile(record); strings.TrimSpace(string(calls)) != "-vV" {
		t.Fatalf("local rustc calls %q", calls)
	}

	t.Setenv("FAKE_RUSTC_FAIL", "1")
	if code := Main(context.Background(), Deps{}, []string{rustc, "-vV"}, nil, &out, &errOut); code != 3 {
		t.Fatalf("local exit code not propagated: %d", code)
	}
}

func TestIsRustc(t *testing.T) {
	for path, want := range map[string]bool{
		"rustc": true, "/Users/me/.rustup/toolchains/stable/bin/rustc": true, `C:\rust\rustc.exe`: true,
		"cargo": false, "rustc-wrapper": false, "build": false,
	} {
		if got := IsRustc(path); got != want {
			t.Errorf("IsRustc(%q) = %v", path, got)
		}
	}
}

func TestTimeoutFromEnv(t *testing.T) {
	tests := []struct {
		env     string
		want    time.Duration
		wantErr bool
	}{
		{env: "", want: DefaultTimeout},
		{env: "30m", want: 30 * time.Minute},
		{env: " 2h ", want: 2 * time.Hour},
		{env: "soon", want: DefaultTimeout, wantErr: true},
		{env: "0s", want: DefaultTimeout, wantErr: true},
		{env: "-5m", want: DefaultTimeout, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.env, func(t *testing.T) {
			t.Setenv(TimeoutEnv, tt.env)
			got, err := TimeoutFromEnv()
			if (err != nil) != tt.wantErr {
				t.Fatalf("TimeoutFromEnv() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("TimeoutFromEnv() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDepsTimeoutDefault(t *testing.T) {
	if got := (Deps{}).timeout(); got != DefaultTimeout {
		t.Errorf("zero Deps timeout = %v, want %v", got, DefaultTimeout)
	}
	if got := (Deps{Timeout: time.Minute}).timeout(); got != time.Minute {
		t.Errorf("timeout = %v, want 1m", got)
	}
}
