package build

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/compiler"
)

// TestBuild_HeaderChangeMissesCache is the regression test for the cache
// key covering only the .c file: after a header it includes changed, the
// next build was served the object compiled against the old header.
func TestBuild_HeaderChangeMissesCache(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc not available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "m.c")
	hdr := filepath.Join(dir, "v.h")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(src, "#include \"v.h\"\nint get(void) { return V; }\n")

	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(dir, "cache")
	svc, err := New(cfg) // no coordinator: compiles through the local fallback
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	build := func() *Result {
		t.Helper()
		parsed := compiler.Parse([]string{"gcc", "-O2", "-c", src, "-o", filepath.Join(dir, "m.o")})
		res, err := svc.Build(context.Background(), &Request{
			TaskID: "t", SourceFile: src, OutputFile: parsed.OutputFile, Args: parsed,
			TargetArch: pb.Architecture_ARCH_UNSPECIFIED,
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != 0 || len(res.ObjectFile) == 0 {
			t.Fatalf("build failed: exit %d: %s", res.ExitCode, res.Stderr)
		}
		return res
	}

	write(hdr, "#define V 1\n")
	first := build()
	if first.CacheHit {
		t.Fatal("first build hit an empty cache")
	}
	if again := build(); !again.CacheHit {
		t.Fatal("an unchanged rebuild missed the cache")
	}

	write(hdr, "#define V 2\n")
	changed := build()
	if changed.CacheHit {
		t.Fatal("a build after the header changed was served from the cache")
	}
	if bytes.Equal(changed.ObjectFile, first.ObjectFile) {
		t.Fatal("the object did not change with the header")
	}
	if again := build(); !again.CacheHit || !bytes.Equal(again.ObjectFile, changed.ObjectFile) {
		t.Fatal("the rebuilt object was not cached under the new header")
	}
}
