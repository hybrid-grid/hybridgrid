package unpack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name, data string
	typ        byte
}

func tarOf(t *testing.T, gz bool, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w *tar.Writer
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(&buf)
		w = tar.NewWriter(zw)
	} else {
		w = tar.NewWriter(&buf)
	}
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Mode: 0o755, Typeflag: typ}
		if typ == tar.TypeReg {
			hdr.Size = int64(len(e.data))
		} else if typ == tar.TypeSymlink {
			hdr.Linkname = e.data
		}
		if err := w.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := w.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if zw != nil {
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

func TestOutputs_KeepsTree(t *testing.T) {
	for _, gz := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "out", "nested") // created on demand
		files, err := Outputs(tarOf(t, gz,
			entry{name: "Build/Game.x86_64", data: "ELF"},
			entry{name: "Build/Game_Data/level0", data: "L0"},
			entry{name: "Build/Game_Data/Managed/a.so", data: "SO"},
			entry{name: "app-release.apk", data: "APK"},
		), dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 4 {
			t.Fatalf("gz=%v: wrote %d files", gz, len(files))
		}
		if data, _ := os.ReadFile(filepath.Join(dir, "Build", "Game_Data", "Managed", "a.so")); string(data) != "SO" {
			t.Fatalf("gz=%v: nested file not written", gz)
		}
		if files[3] != filepath.Join(dir, "app-release.apk") {
			t.Fatalf("gz=%v: reported path %q", gz, files[3])
		}
	}
}

func TestOutputs_Empty(t *testing.T) {
	files, err := Outputs(nil, t.TempDir())
	if err != nil || files != nil {
		t.Fatalf("files=%v err=%v", files, err)
	}
}

func TestOutputs_SkipsNonRegularEntries(t *testing.T) {
	dir := t.TempDir()
	files, err := Outputs(tarOf(t, false,
		entry{name: "link", data: "/etc/passwd", typ: tar.TypeSymlink},
		entry{name: "sub/", typ: tar.TypeDir},
		entry{name: "a.txt", data: "A"},
	), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("wrote %v", files)
	}
	if _, err := os.Lstat(filepath.Join(dir, "link")); !os.IsNotExist(err) {
		t.Fatal("a symlink entry was created")
	}
}

func TestOutputs_RefusesEscapes(t *testing.T) {
	for _, name := range []string{"../evil", "a/../../evil", "/etc/evil"} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "out")
			_, err := Outputs(tarOf(t, false, entry{name: name, data: "x"}), dir)
			if err == nil || !strings.Contains(err.Error(), "escapes") {
				t.Fatalf("err = %v", err)
			}
			if _, err := os.Stat(filepath.Join(parent, "evil")); !os.IsNotExist(err) {
				t.Fatal("file written outside the output directory")
			}
		})
	}
}

func TestOutputs_DoesNotFollowSymlinkOutOfDir(t *testing.T) {
	// A symlink already inside the output directory (left by an earlier
	// build, say) must not let an entry write through it.
	outside := t.TempDir()
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "lib")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Outputs(tarOf(t, false, entry{name: "lib/evil.so", data: "x"}), dir); err == nil {
		t.Fatal("wrote through a symlink leading out of the output directory")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.so")); !os.IsNotExist(err) {
		t.Fatal("file written outside the output directory")
	}
}

func TestOutputs_SizeLimit(t *testing.T) {
	archive := tarOf(t, true, entry{name: "a", data: strings.Repeat("x", 600)}, entry{name: "b", data: strings.Repeat("y", 600)})

	if _, err := extract(bytes.NewReader(archive), t.TempDir(), 1000); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if _, err := extract(bytes.NewReader(archive), t.TempDir(), 1200); err != nil {
		t.Fatalf("archive exactly at the limit: %v", err)
	}
}

func TestFile_StreamsFromDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outputs")
	if err := os.WriteFile(path, tarOf(t, true, entry{name: "Player/game.bin", data: "GAME"}), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files, err := File(path, dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("files=%v err=%v", files, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "Player", "game.bin")); string(data) != "GAME" {
		t.Fatalf("content %q", data)
	}
	if files, err := File("", dir); files != nil || err != nil {
		t.Fatal("no outputs file must be a no-op")
	}
}
