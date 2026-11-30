package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/blobcache"
)

func tarOfFiles(t *testing.T, mtime time.Time, mode int64, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(content)), ModTime: mtime, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(content))
	}
	tw.Close()
	return buf.Bytes()
}

func gzipped(data []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(data)
	zw.Close()
	return buf.Bytes()
}

func TestArchiveDigestIsByContent(t *testing.T) {
	files := map[string]string{"src/lib.rs": "pub fn f() {}", "a.rmeta": "meta"}
	base, err := archiveDigest(tarOfFiles(t, time.Unix(1, 0), 0o644, files))
	if err != nil {
		t.Fatal(err)
	}
	same := [][]byte{
		tarOfFiles(t, time.Unix(999999, 0), 0o644, files), // other mtimes
		gzipped(tarOfFiles(t, time.Unix(1, 0), 0o644, files)),
	}
	for i, a := range same {
		if d, _ := archiveDigest(a); d != base {
			t.Errorf("variant %d digests differently", i)
		}
	}
	different := [][]byte{
		tarOfFiles(t, time.Unix(1, 0), 0o644, map[string]string{"src/lib.rs": "pub fn g() {}", "a.rmeta": "meta"}),
		tarOfFiles(t, time.Unix(1, 0), 0o755, files),
		tarOfFiles(t, time.Unix(1, 0), 0o644, map[string]string{"src/main.rs": "pub fn f() {}", "a.rmeta": "meta"}),
	}
	for i, a := range different {
		if d, _ := archiveDigest(a); d == base {
			t.Errorf("change %d not reflected in the digest", i)
		}
	}
}

func TestArchiveDigestLimit(t *testing.T) {
	plain := tarOfFiles(t, time.Unix(1, 0), 0o644, map[string]string{"a.rs": strings.Repeat("x", 4096)})
	small := gzipped(tarOfFiles(t, time.Unix(1, 0), 0o644, map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"}))
	tests := []struct {
		name    string
		archive []byte
		limit   int64
		wantErr bool
	}{
		{"plain within limit", plain, 1 << 20, false},
		{"gzip within limit", gzipped(plain), 1 << 20, false},
		{"plain over declared-size budget", plain, 1024, true},
		{"gzip over declared-size budget", gzipped(plain), 1024, true},
		// Entry sizes sum to 4 bytes, so only the decompressed-stream cap
		// (tar headers and padding) can trip here.
		{"gzip stream over limit with tiny entries", small, 1024, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := archiveDigestLimit(tt.archive, tt.limit)
			if tt.wantErr {
				if !errors.Is(err, ErrArchiveTooLarge) {
					t.Fatalf("err = %v, want ErrArchiveTooLarge", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestRustBuild_ServedFromResultCache(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	store, err := blobcache.New(blobcache.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s.SetResultCache(store)

	var calls atomic.Int64
	fail := atomic.Bool{}
	addr, stop := setupTestWorker(t, func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error) {
		calls.Add(1)
		if fail.Load() {
			return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_FAILED, ExitCode: 1}, nil
		}
		return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED, Artifacts: []byte("rlib"), Stderr: "artifact"}, nil
	})
	defer stop()
	addRustWorker(t, s, "w", addr, testRustc)

	req := func(id, content string) *pb.BuildRequest {
		r := rustcRequest(id)
		r.SourceArchive = tarOfFiles(t, time.Now(), 0o644, map[string]string{"p/src/lib.rs": content})
		r.GetRustConfig().Env = map[string]string{"CARGO_PKG_NAME": "mylib"}
		return r
	}
	ctx := context.Background()
	first, err := client.Build(ctx, req("r1", "pub fn f() {}"))
	if err != nil || first.FromCache {
		t.Fatalf("first: %v %+v", err, first)
	}
	// Same inputs from another task (other mtimes): no worker call.
	second, err := client.Build(ctx, req("r2", "pub fn f() {}"))
	if err != nil || !second.FromCache || string(second.Artifacts) != "rlib" || second.Stderr != "artifact" {
		t.Fatalf("second: %v %+v", err, second)
	}
	if calls.Load() != 1 {
		t.Fatalf("worker calls = %d, want 1", calls.Load())
	}

	// Changed source: compiled; failures are never cached.
	fail.Store(true)
	for i := 0; i < 2; i++ {
		resp, err := client.Build(ctx, req("r3", "pub fn changed() {}"))
		if err != nil || resp.FromCache || resp.Status != pb.TaskStatus_STATUS_FAILED {
			t.Fatalf("failed build %d: %v %+v", i, err, resp)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("worker calls = %d, want 3", calls.Load())
	}
}

func TestTscResultKeyNeedsAPinnedCompiler(t *testing.T) {
	req := tscRequest("t1")
	req.SourceArchive = tarOfFiles(t, time.Now(), 0o644, map[string]string{"a.ts": "x"})
	if key, err := (&Server{}).tscResultKey(context.Background(), req); err != nil || key == "" {
		t.Fatalf("with a dependency layer: %q %v", key, err)
	}
	req.DepsHash = ""
	if key, _ := (&Server{}).tscResultKey(context.Background(), req); key != "" {
		t.Fatal("cacheable without a dependency layer (worker tsc versions may differ)")
	}
}
