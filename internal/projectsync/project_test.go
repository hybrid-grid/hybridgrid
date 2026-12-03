package projectsync

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func useTempCache(t *testing.T) {
	t.Helper()
	old := cacheDirOverride
	cacheDirOverride = t.TempDir()
	t.Cleanup(func() { cacheDirOverride = old })
}

func TestFromDir_ListsAndHashes(t *testing.T) {
	useTempCache(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "lib", "main.dart"), "void main() {}", 0o644)
	writeFile(t, filepath.Join(root, "gradlew"), "#!/bin/sh", 0o755)
	writeFile(t, filepath.Join(root, "build", "app.apk"), "APK", 0o644)
	writeFile(t, filepath.Join(root, "same-a.txt"), "dup", 0o644)
	writeFile(t, filepath.Join(root, "same-b.txt"), "dup", 0o644)
	if err := os.Symlink("lib/main.dart", filepath.Join(root, "link.dart")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	p, err := FromDir(root, func(rel string, isDir bool) bool { return isDir && rel == "build" })
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range p.Files {
		got = append(got, f.Path)
	}
	want := []string{"gradlew", "lib/main.dart", "same-a.txt", "same-b.txt"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("files = %v, want %v (excluded dir and symlink left out, sorted)", got, want)
	}
	if runtime.GOOS != "windows" && (p.Files[0].Mode != 0o755 || p.Files[1].Mode != 0o644) {
		t.Fatalf("modes = %o %o", p.Files[0].Mode, p.Files[1].Mode)
	}
	if p.Files[1].SHA256 != sum("void main() {}") {
		t.Fatalf("hash = %s", p.Files[1].SHA256)
	}
	if p.Bytes() != int64(len("void main() {}")+len("#!/bin/sh")+6) {
		t.Fatalf("bytes = %d", p.Bytes())
	}

	f, size, err := p.Open(sum("dup"))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(f)
	f.Close()
	if string(data) != "dup" || size != 3 {
		t.Fatalf("Open by hash read %q (%d)", data, size)
	}
	if _, _, err := p.Open(sum("missing")); err == nil {
		t.Fatal("opened content that is not in the project")
	}
}

func TestDigest_DependsOnContentNameAndMode(t *testing.T) {
	useTempCache(t)
	digestOf := func(name, data string, mode os.FileMode) string {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, name), data, mode)
		p, err := FromDir(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.Digest()
	}
	base := digestOf("a.c", "int x;", 0o644)
	if digestOf("a.c", "int x;", 0o644) != base {
		t.Fatal("same content in another directory digests differently")
	}
	for name, d := range map[string]string{
		"content": digestOf("a.c", "int y;", 0o644),
		"name":    digestOf("b.c", "int x;", 0o644),
		"mode":    digestOf("a.c", "int x;", 0o755),
	} {
		if d == base {
			t.Fatalf("a change of %s left the digest unchanged", name)
		}
	}
}

func TestHashCache_ReusesUnchangedAndRehashesChanged(t *testing.T) {
	useTempCache(t)
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	writeFile(t, path, "one", 0o644)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := FromDir(root, nil); err != nil {
		t.Fatal(err)
	}

	// Plant a wrong hash for the unchanged file: a cache hit returns it,
	// proving the file was not read again.
	hc := loadHashCache(cacheName("dir:" + root))
	entry := hc.entries[path]
	if entry.SHA256 != sum("one") {
		t.Fatalf("cache entry = %+v", entry)
	}
	entry.SHA256 = "planted"
	hc.entries[path] = entry
	hc.dirty = true
	hc.save()
	p, err := FromDir(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files[0].SHA256 != "planted" {
		t.Fatal("unchanged file was hashed again")
	}

	// Same size, new mtime: rehashed.
	writeFile(t, path, "two", 0o644)
	if err := os.Chtimes(path, old.Add(time.Minute), old.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	p, err = FromDir(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files[0].SHA256 != sum("two") {
		t.Fatalf("changed file kept hash %s", p.Files[0].SHA256)
	}
}

func TestHashCache_SkipsRacilyFreshFiles(t *testing.T) {
	useTempCache(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "fresh", 0o644) // mtime: now
	if _, err := FromDir(root, nil); err != nil {
		t.Fatal(err)
	}
	if hc := loadHashCache(cacheName("dir:" + root)); len(hc.entries) != 0 {
		t.Fatalf("a file written just now was cached: %+v", hc.entries)
	}
}

func TestFromPaths_NamesFiles(t *testing.T) {
	useTempCache(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "lib.rs"), "fn f() {}", 0o644)
	p, err := FromPaths(map[string]string{
		strings.TrimPrefix(filepath.ToSlash(filepath.Join(dir, "lib.rs")), "/"): filepath.Join(dir, "lib.rs"),
		"skipped/dir": dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || !strings.HasSuffix(p.Files[0].Path, "lib.rs") || strings.HasPrefix(p.Files[0].Path, "/") {
		t.Fatalf("files = %+v", p.Files)
	}
	if _, err := FromPaths(map[string]string{"x": filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("a missing input was accepted")
	}
}

func TestArchive_PacksFilesAndEnforcesLimit(t *testing.T) {
	useTempCache(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "b.txt"), "hello", 0o600)
	p, err := FromDir(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := p.Archive(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(data))
	hdr, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(tr)
	if hdr.Name != "a/b.txt" || string(body) != "hello" {
		t.Fatalf("archive entry %q = %q", hdr.Name, body)
	}
	if _, err := p.Archive(3); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}

	p.Gzip = true
	gz, err := p.Archive(0)
	if err != nil || len(gz) < 2 || gz[0] != 0x1f || gz[1] != 0x8b {
		t.Fatalf("gzip archive: err=%v", err)
	}
}

func TestExcluding_LeavesOutOutputAndCacheDirs(t *testing.T) {
	root := t.TempDir()
	ex := Excluding(func(rel string, isDir bool) bool { return rel == ".git" }, root,
		filepath.Join(root, "dist", "apk"), filepath.Join(root, ".hgcache"), t.TempDir(), "", root)
	for rel, want := range map[string]bool{
		"dist/apk":            true,
		"dist/apk/app.apk":    true,
		"dist/other.txt":      false,
		"dist":                false,
		".hgcache":            true,
		".git":                true,
		"lib/main.dart":       false,
		"dist/apk-debug/x.so": false,
	} {
		if got := ex(rel, false); got != want {
			t.Errorf("%s: excluded = %v, want %v", rel, got, want)
		}
	}
}
