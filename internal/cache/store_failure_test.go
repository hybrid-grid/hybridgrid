package cache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A stuck index lock must not lose the object: the blob is stored and
// readable, and the Put reports (rather than hides) the index failure.
func TestStore_PutBytesReportsIndexFailureButKeepsBlob(t *testing.T) {
	old := indexLockTimeout
	indexLockTimeout = 150 * time.Millisecond
	t.Cleanup(func() { indexLockTimeout = old })

	dir := t.TempDir()
	s, err := NewStore(dir, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	// A directory named index.lock can never be created exclusively nor
	// reclaimed as a stale lock file within the timeout.
	if err := os.Mkdir(filepath.Join(dir, "index.lock"), 0o755); err != nil {
		t.Fatal(err)
	}

	key := HashString("blob-survives-index-failure")
	err = s.PutBytes(key, []byte("object bytes"))
	if err == nil {
		t.Fatal("PutBytes returned nil although the index update failed")
	}
	if !strings.Contains(err.Error(), "index update failed") || !strings.Contains(err.Error(), key) {
		t.Errorf("error %q should name the key and say the index update failed", err)
	}

	got, ok := s.GetBytes(key)
	if !ok || string(got) != "object bytes" {
		t.Fatalf("object not retrievable after index failure: ok=%v got=%q", ok, got)
	}

	// A fresh process (new Store) must find it by the blob alone.
	s2, err := NewStore(dir, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := s2.GetBytes(key); !ok || string(got) != "object bytes" {
		t.Fatalf("fresh store missed the blob: ok=%v got=%q", ok, got)
	}
}

// Atomic writes go through temp files; none may outlive a successful Put.
func TestStore_PutBytesLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	key := HashString("no-temp-files")
	for i := 0; i < 5; i++ {
		if err := s.PutBytes(key, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Put(key, strings.NewReader("w")); err != nil {
		t.Fatal(err)
	}
	var stray []string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(p, ".tmp") {
			stray = append(stray, p)
		}
		return nil
	})
	if len(stray) != 0 {
		t.Errorf("temp files left behind: %v", stray)
	}
}
