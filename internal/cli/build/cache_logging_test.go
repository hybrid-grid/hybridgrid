package build

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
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
