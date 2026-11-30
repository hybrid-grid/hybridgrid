package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
)

// A direct build's cache key comes from the client's manifest digest, an
// archive build's from archiveDigest; both must agree, or the same
// sources would miss the cache depending on how they travelled.
func TestManifestDigestMatchesArchiveDigest(t *testing.T) {
	t.Setenv("HG_HASH_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	for name, f := range map[string]struct {
		data string
		mode os.FileMode
	}{
		"src/main.rs":  {"fn main() {}", 0o644},
		"build.sh":     {"#!/bin/sh", 0o755},
		"assets/empty": {"", 0o600},
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.data), f.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	proj, err := projectsync.FromDir(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, gzip := range []bool{false, true} {
		proj.Gzip = gzip
		archive, err := proj.Archive(0)
		if err != nil {
			t.Fatal(err)
		}
		want, err := archiveDigest(archive)
		if err != nil {
			t.Fatal(err)
		}
		if got := proj.Digest(); got != want {
			t.Fatalf("gzip=%v: manifest digest %s, archive digest %s", gzip, got, want)
		}
	}
}
