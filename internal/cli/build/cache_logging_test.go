package build

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/compiler"
)

// A failed index flush at exit used to be dropped on the floor, leaving
// `hgbuild cache stats` at zero hits with nothing in the output to explain it.
func TestService_Close_LogsCacheIndexFailure(t *testing.T) {
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(t.TempDir(), "cache")
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The directory vanishing under a running process makes the index
	// update fail immediately on every OS.
	if err := os.RemoveAll(cfg.CacheDir); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Failed to persist cache index") || !strings.Contains(out, `"level":"warn"`) {
		t.Errorf("expected a warn-level log about the index flush failure, got %q", out)
	}
}

func TestDefaultCacheDir_IsAbsoluteWithoutHome(t *testing.T) {
	for _, env := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "LocalAppData"} {
		t.Setenv(env, "")
	}
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	dir := defaultCacheDir()
	if !filepath.IsAbs(dir) {
		t.Errorf("cache dir %q must be absolute so it does not depend on the working directory", dir)
	}
	if !strings.Contains(buf.String(), "Cannot resolve home directory") {
		t.Errorf("fallback should be announced in the log, got %q", buf.String())
	}
}

// With -v the client reports which cache directory it uses and, on a miss,
// the key it looked up, so two runs' logs can be diffed in the field.
func TestService_Verbose_LogsCacheDirAndMissKey(t *testing.T) {
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	dir := t.TempDir()
	src := filepath.Join(dir, "a.c")
	if err := os.WriteFile(src, []byte("int a(void) { return 1; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(dir, "cache")

	cfg := DefaultConfig()
	cfg.CacheDir = cacheDir
	cfg.FallbackEnabled = false
	cfg.Verbose = true
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	parsed := compiler.Parse([]string{"gcc", "-O2", "-c", src, "-o", filepath.Join(dir, "a.o")})
	req := &Request{SourceFile: src, OutputFile: parsed.OutputFile, Args: parsed, TargetArch: pb.Architecture_ARCH_X86_64}
	// No coordinator and no fallback: the build errors out after the miss.
	if _, err := svc.Build(context.Background(), req); err == nil {
		t.Fatal("expected the build to fail without a coordinator")
	}

	out := buf.String()
	prep, err := svc.preprocessor.Preprocess(context.Background(), parsed, src)
	if err != nil {
		t.Fatal(err)
	}
	wantKey := CacheKey(parsed, pb.Architecture_ARCH_X86_64, svc.compilerID(parsed.Compiler), prep.PreprocessedSource, nil)
	for _, want := range []string{
		`"message":"[cache] Cache directory"`,
		`"cache_dir":` + strconv.Quote(cacheDir),
		`"message":"[cache] Cache miss"`,
		`"cache_key":"` + wantKey + `"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %s:\n%s", want, out)
		}
	}

	// Without -v none of it is logged.
	buf.Reset()
	cfg.Verbose = false
	quiet, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.Close()
	_, _ = quiet.Build(context.Background(), req)
	if strings.Contains(buf.String(), "[cache]") {
		t.Errorf("non-verbose run logged cache details: %s", buf.String())
	}
}
