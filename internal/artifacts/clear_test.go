package artifacts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStore_UsageAndClear(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"build-1", "build-2"} {
		if _, err := s.Put(b, "app", "client", strings.NewReader("binary"), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.txt"), []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}
	if builds, n, bytes := s.Usage(); builds != 2 || n != 2 || bytes != 12 {
		t.Fatalf("usage = %d builds, %d artifacts, %d bytes", builds, n, bytes)
	}
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if builds, _, _ := s.Usage(); builds != 0 {
		t.Fatalf("%d builds left", builds)
	}
	if _, err := os.Stat(filepath.Join(dir, "README.txt")); err != nil {
		t.Fatal("Clear removed a file that is not an artifact build")
	}
	if list, _ := s.List("build-1"); len(list) != 0 {
		t.Fatal("artifacts still listed")
	}
}
