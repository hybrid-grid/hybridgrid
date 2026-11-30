package unity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tarOf(t *testing.T, gz bool, files map[string]string) []byte {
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
	for name, data := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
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

func TestExtractOutputs_KeepsPlayerTree(t *testing.T) {
	for _, gz := range []bool{false, true} {
		dir := t.TempDir()
		files, err := extractOutputs(tarOf(t, gz, map[string]string{
			"Build/Game.x86_64":            "ELF",
			"Build/Game_Data/level0":       "L0",
			"Build/Game_Data/Managed/a.so": "SO",
		}), dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 3 {
			t.Fatalf("gz=%v: wrote %d files", gz, len(files))
		}
		if data, _ := os.ReadFile(filepath.Join(dir, "Build", "Game_Data", "Managed", "a.so")); string(data) != "SO" {
			t.Fatalf("gz=%v: nested file not written", gz)
		}
	}
}

func TestExtractOutputs_RefusesEscapes(t *testing.T) {
	_, err := extractOutputs(tarOf(t, false, map[string]string{"../evil": "x"}), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("err = %v", err)
	}
}
