package executor

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareWorkDir_UsesAssembledProjectAsIs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pubspec.yaml"), []byte("name: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, cleanup, err := prepareWorkDir(&Request{TaskID: "t", SourceDir: dir, SourceArchive: []byte("ignored")}, "flutter")
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if got != dir {
		t.Fatalf("work dir = %s, want the assembled project %s", got, dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "pubspec.yaml")); err != nil {
		t.Fatal("cleanup removed the server's directory; the server owns it")
	}
}

func TestPrepareWorkDir_ExtractsArchiveIntoTempDir(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "src/a.ts", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("x=1"))
	_ = tw.Close()

	dir, cleanup, err := prepareWorkDir(&Request{TaskID: "t", SourceArchive: buf.Bytes()}, "tsc")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "src", "a.ts")); err != nil || string(data) != "x=1" {
		t.Fatalf("extracted %q, err %v", data, err)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("temp work dir not removed")
	}
}

func TestCollectFlutterArtifacts_WritesOutputsFile(t *testing.T) {
	workDir := t.TempDir()
	apk := filepath.Join(workDir, "build", "app", "outputs", "flutter-apk", "app-release.apk")
	if err := os.MkdirAll(filepath.Dir(apk), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(apk, []byte("APK"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "outputs.tar")

	list, archive, err := collectFlutterArtifacts(dst, workDir, flutterOutputAPK)
	if err != nil {
		t.Fatal(err)
	}
	if archive != nil {
		t.Fatal("outputs returned in memory although a file was given")
	}
	if len(list) != 1 || list[0].SizeBytes != 3 {
		t.Fatalf("list = %v", list)
	}
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	hdr, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(tr)
	if hdr.Name != "build/app/outputs/flutter-apk/app-release.apk" || string(body) != "APK" {
		t.Fatalf("outputs file holds %s = %q", hdr.Name, body)
	}
}
