package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/rustdist"
)

// fakeRustcCompiler answers -vV and, for a compile, writes an rlib and a
// dep-info file into --out-dir and reports its input path on stderr,
// like rustc does with absolute paths.
func fakeRustcCompiler(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake rustc is a /bin/sh shim and the test uses POSIX client paths")
	}
	path := filepath.Join(t.TempDir(), "rustc")
	script := `#!/bin/sh
if [ "$1" = "-vV" ]; then echo "rustc 1.99.0 (fake)"; exit 0; fi
out=""; input=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out-dir) out="$2"; shift ;;
    --remap-path-prefix=*) ;;
    -*) ;;
    *) input="$1" ;;
  esac
  shift
done
test -f "$input" || { echo "missing input $input" >&2; exit 1; }
echo rlib > "$out/libmylib.rlib"
echo "$out/mylib.d: $input" > "$out/mylib.d"
echo "{\"artifact\":\"$out/libmylib.rlib\"}" >&2
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func rustRequest(t *testing.T, version string) *Request {
	return &Request{
		TaskID: "r1",
		RustConfig: &pb.RustConfig{
			RustcArgs:    []string{"--crate-name", "mylib", rustdist.RootPlaceholder + "/proj/src/lib.rs", "--out-dir", rustdist.RootPlaceholder + "/proj/target/deps"},
			Cwd:          "/proj",
			OutDir:       "/proj/target/deps",
			RustcVersion: version,
			Env:          map[string]string{"CARGO_PKG_NAME": "mylib"},
		},
		// Inputs at their absolute client paths, without the leading "/".
		SourceArchive: tarFiles(t, map[string]string{
			"proj/src/lib.rs":                 "pub fn f() {}",
			"proj/target/deps/libdep-1.rmeta": "dep",
		}),
	}
}

func TestRustcExecutor_CompilesAndRestoresClientPaths(t *testing.T) {
	e := &RustcExecutor{rustc: fakeRustcCompiler(t)}
	res, err := e.Execute(context.Background(), rustRequest(t, "rustc 1.99.0 (fake)"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Success {
		t.Fatalf("failed: %s", res.Stderr)
	}
	// Only what the compile wrote, relative to the out dir; the shipped
	// dependency metadata in the same dir is not sent back.
	names := strings.Join(archiveNames(t, res.ArtifactArchive), ",")
	if names != "libmylib.rlib,mylib.d" {
		t.Fatalf("outputs = %s", names)
	}
	if res.Stderr != `{"artifact":"/proj/target/deps/libmylib.rlib"}`+"\n" {
		t.Fatalf("stderr keeps the work dir: %q", res.Stderr)
	}
}

func TestRustcExecutor_RejectsOtherRustc(t *testing.T) {
	e := &RustcExecutor{rustc: fakeRustcCompiler(t)}
	_, err := e.Execute(context.Background(), rustRequest(t, "rustc 1.98.0 (other)"))
	if !errors.Is(err, ErrRustcMismatch) {
		t.Fatalf("err = %v, want ErrRustcMismatch", err)
	}
}

func TestRustcEnvKeepsOnlyClientBuildVariables(t *testing.T) {
	env := rustcEnv([]string{"PATH=/bin", "CARGO_PKG_NAME=worker", "OUT_DIR=/w", "HOME=/h"}, map[string]string{"CARGO_PKG_NAME": "client", "HOME": "/c"})
	got := strings.Join(env, " ")
	for _, want := range []string{"PATH=/bin", "CARGO_PKG_NAME=client", "HOME=/c"} {
		if !strings.Contains(got, want) {
			t.Errorf("env missing %s: %s", want, got)
		}
	}
	for _, gone := range []string{"CARGO_PKG_NAME=worker", "OUT_DIR=/w", "HOME=/h"} {
		if strings.Contains(got, gone) {
			t.Errorf("env keeps %s: %s", gone, got)
		}
	}
}
