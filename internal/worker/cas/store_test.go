package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func key(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func put(t *testing.T, s *Store, data string, pin bool) string {
	t.Helper()
	k := key(data)
	w, err := s.NewWriter(k, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(pin); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestStore_PutOpenMaterialize(t *testing.T) {
	s, err := Open(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	k := put(t, s, "hello", false)
	if !s.Has(k) {
		t.Fatal("blob not held after commit")
	}
	f, size, err := s.Open(k)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(f)
	f.Close()
	if string(data) != "hello" || size != 5 {
		t.Fatalf("read %q (%d)", data, size)
	}

	dest := filepath.Join(t.TempDir(), "gradlew")
	if err := s.Materialize(k, dest, 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("materialized file: %v", err)
	}
	// Windows has no executable-bit equivalent: a file created with 0600
	// still reports 0666, so the mode contract only holds on unix.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Fatalf("materialized mode = %v, want 0755", info.Mode())
	}
	// A build rewriting its copy must not change the stored blob.
	if err := os.WriteFile(dest, []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	f, _, _ = s.Open(k)
	data, _ = io.ReadAll(f)
	f.Close()
	if string(data) != "hello" {
		t.Fatalf("stored blob changed to %q through a materialized copy", data)
	}

	if st := s.Stats(); st.Blobs != 1 || st.Bytes != 5 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestStore_RejectsWrongContentAndKeys(t *testing.T) {
	s, err := Open(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.NewWriter(key("expected"), -1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("something else"))
	if err := w.Commit(false); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("err = %v, want ErrHashMismatch", err)
	}
	if s.Has(key("expected")) || s.Stats().Blobs != 0 {
		t.Fatal("mismatching content was stored")
	}
	for _, bad := range []string{"", "../etc/passwd", key("x")[:63], "ABCDEF" + key("x")[6:]} {
		if _, err := s.NewWriter(bad, 0); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("key %q: err = %v", bad, err)
		}
	}

	w, _ = s.NewWriter(key("toolong"), 3)
	if _, err := w.Write([]byte("toolong")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	w.Abort()

	// An empty file accepts no bytes at all.
	w, _ = s.NewWriter(key(""), 0)
	if _, err := w.Write([]byte("x")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("empty blob accepted data: %v", err)
	}
	// The rejected write left the file empty, which matches key("").
	if err := w.Commit(false); err != nil || !s.Has(key("")) {
		t.Fatalf("empty blob not stored: %v", err)
	}
}

func TestStore_EvictsLeastRecentlyUsedButNotPinned(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 10)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1000, 0)
	s.now = func() time.Time { clock = clock.Add(time.Second); return clock }

	pinned := put(t, s, "aaaa", true) // oldest, but pinned
	old := put(t, s, "bbbb", false)
	recent := put(t, s, "cccc", false) // 12 bytes > 10: evict to <= 9
	if !s.Has(pinned) {
		t.Fatal("a pinned blob was evicted")
	}
	if s.Has(old) {
		t.Fatal("the least recently used unpinned blob was kept")
	}
	if !s.Has(recent) {
		t.Fatal("the newest blob was evicted")
	}
	if _, err := os.Stat(filepath.Join(dir, old[:2], old)); !os.IsNotExist(err) {
		t.Fatal("evicted blob left on disk")
	}

	s.Unpin([]string{pinned})
	put(t, s, "dddd", false)
	if s.Has(pinned) {
		t.Fatal("unpinned oldest blob survived eviction")
	}
}

func TestStore_PinReportsHeld(t *testing.T) {
	s, _ := Open(t.TempDir(), 0)
	k := put(t, s, "x", false)
	held := s.Pin([]string{k, key("missing"), k})
	if !held[k] || held[key("missing")] || len(held) != 1 {
		t.Fatalf("held = %v", held)
	}
}

func TestStore_ReopenIndexesAndCleansTemps(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, 0)
	k := put(t, s, "persist", false)
	w, _ := s.NewWriter(key("half"), -1)
	_, _ = w.Write([]byte("ha")) // interrupted: never committed
	tmp := w.f.Name()
	_ = w.f.Close()

	s2, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Has(k) || s2.Stats().Bytes != int64(len("persist")) {
		t.Fatalf("reopened store: %+v", s2.Stats())
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("temp file of an interrupted write survived reopening")
	}
}

func TestStore_PutFile(t *testing.T) {
	s, _ := Open(t.TempDir(), 0)
	path := filepath.Join(t.TempDir(), "outputs.tar")
	if err := os.WriteFile(path, []byte("tar"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PutFile(key("tar"), path); err != nil {
		t.Fatal(err)
	}
	if !s.Has(key("tar")) {
		t.Fatal("PutFile did not store the file")
	}
	if _, _, err := s.Open(key("absent")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestStore_OpenLeavesForeignFilesAlone(t *testing.T) {
	dir := t.TempDir()
	foreign := filepath.Join(dir, "builds", "job", "main.c")
	if err := os.MkdirAll(filepath.Dir(foreign), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(foreign, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("opening the store removed a file it does not own")
	}
	if s.Stats().Blobs != 0 {
		t.Fatalf("indexed a foreign file: %+v", s.Stats())
	}
	tmp, err := s.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("tar"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PutFile(key("tar"), tmp); err != nil || !s.Has(key("tar")) {
		t.Fatalf("PutFile of a store temp file: %v", err)
	}
}
