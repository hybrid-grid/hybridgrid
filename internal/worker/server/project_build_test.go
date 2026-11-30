package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/lease"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/builders"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/executor"
)

// concatPlugin is a plugin builder that concatenates src/*.txt into
// out/all.txt, enough to see which sources a build received.
const concatPlugin = `#!/bin/sh
case "$1" in
capability) echo '{"id":"concat","api":"builderv1alpha1"}' ;;
execute)
  dir=$(sed -n 's/.*"work_dir":"\([^"]*\)".*/\1/p')
  mkdir -p "$dir/out"
  cat "$dir"/src/*.txt > "$dir/out/all.txt"
  echo '{"success":true,"outputs":["out/all.txt"]}' ;;
esac
`

func sha(data string) string {
	h := sha256.Sum256([]byte(data))
	return hex.EncodeToString(h[:])
}

type projectWorker struct {
	srv    *Server
	client pb.BuildServiceClient
}

func newProjectWorker(t *testing.T, cfg Config) *projectWorker {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell plugin builder")
	}
	pluginDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pluginDir, "hg-exec-concat"), []byte(concatPlugin), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := builders.NewRegistry()
	if ids := reg.Discover(pluginDir); len(ids) != 1 {
		t.Fatalf("plugin not discovered: %v", ids)
	}
	cfg.MaxConcurrent = 4
	cfg.DefaultTimeout = time.Minute
	cfg.ProjectStoreDir = t.TempDir()
	cfg.DepsCacheDir = t.TempDir()
	s := &Server{config: cfg, capabilities: &pb.WorkerCapabilities{WorkerId: "w1"}, builders: reg, deps: newDepsCache(cfg)}
	s.enableProjectStore()
	if s.projects == nil {
		t.Fatal("project store not opened")
	}

	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	pb.RegisterBuildServiceServer(gs, s)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &projectWorker{srv: s, client: pb.NewBuildServiceClient(conn)}
}

// run sends a project build: files maps paths to contents; send can
// replace the content uploaded for a key (to send corrupt data).
type runResult struct {
	need    []string
	resp    *pb.BuildResponse
	outputs []byte
}

func (w *projectWorker) run(t *testing.T, req *pb.BuildRequest, files map[string]string, leaseStr string, send func(key string) []byte) (*runResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := w.client.RunBuild(ctx)
	if err != nil {
		return nil, err
	}
	manifest := &pb.ProjectManifest{}
	content := map[string]string{}
	var paths []string
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		manifest.Files = append(manifest.Files, &pb.ProjectFile{Path: p, Sha256: sha(files[p]), Size: int64(len(files[p])), Mode: 0o644})
		content[sha(files[p])] = files[p]
	}
	if err := stream.Send(&pb.ProjectBuildUpload{Msg: &pb.ProjectBuildUpload_Open{Open: &pb.ProjectBuildOpen{Request: req, Manifest: manifest, Lease: leaseStr}}}); err != nil {
		return nil, err
	}
	res := &runResult{}
	msg, err := stream.Recv()
	if err != nil {
		return nil, err
	}
	res.need = msg.GetNeed().GetKeys()
	for _, k := range res.need {
		data := []byte(content[k])
		if send != nil {
			data = send(k)
		}
		// Two chunks per blob, to exercise reassembly.
		half := len(data) / 2
		for i, part := range [][]byte{data[:half], data[half:]} {
			if err := stream.Send(&pb.ProjectBuildUpload{Msg: &pb.ProjectBuildUpload_Chunk{Chunk: &pb.BlobChunk{Key: k, Data: part, Last: i == 1}}}); err != nil {
				return nil, err
			}
		}
	}
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return res, nil
		}
		if err != nil {
			return res, err
		}
		if r := msg.GetResult(); r != nil {
			res.resp = r
		}
		res.outputs = append(res.outputs, msg.GetOutputs()...)
	}
}

func outputFile(t *testing.T, archive []byte) string {
	t.Helper()
	dir := t.TempDir()
	if err := executor.ExtractSourceArchive(dir, archive); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "out", "all.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRunBuild_SendsOnlyMissingFilesAndStreamsOutputs(t *testing.T) {
	w := newProjectWorker(t, Config{})
	req := func() *pb.BuildRequest { return &pb.BuildRequest{TaskId: "t1", CustomBuilder: "concat"} }

	res, err := w.run(t, req(), map[string]string{"src/a.txt": "A", "src/b.txt": "B", "src/same.txt": "A"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.need) != 2 {
		t.Fatalf("first build asked for %d blobs, want 2 (identical files sent once)", len(res.need))
	}
	if res.resp.GetStatus() != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("build failed: %s", res.resp.GetStderr())
	}
	if got := outputFile(t, res.outputs); got != "AAB" && got != "ABA" {
		t.Fatalf("outputs = %q", got)
	}
	ref := res.resp.GetOutputsRef()
	if ref.GetWorkerId() != "w1" || ref.GetSize() != int64(len(res.outputs)) || ref.GetSha256() != sha(string(res.outputs)) {
		t.Fatalf("outputs ref = %v (%d bytes received)", ref, len(res.outputs))
	}
	if len(res.resp.GetArtifacts()) != 0 {
		t.Fatal("outputs also sent inline in the response")
	}

	// A rebuild with one file changed sends only that file.
	res, err = w.run(t, req(), map[string]string{"src/a.txt": "A", "src/b.txt": "C", "src/same.txt": "A"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.need) != 1 || res.need[0] != sha("C") {
		t.Fatalf("rebuild asked for %v, want only the changed file", res.need)
	}
	if got := outputFile(t, res.outputs); got != "ACA" {
		t.Fatalf("rebuild outputs = %q", got)
	}

	// The outputs stay fetchable from the store.
	fs, err := w.client.FetchOutputs(context.Background(), &pb.FetchOutputsRequest{Sha256: res.resp.GetOutputsRef().GetSha256(), TaskId: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	var fetched []byte
	for {
		c, err := fs.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		fetched = append(fetched, c.GetData()...)
	}
	if string(fetched) != string(res.outputs) {
		t.Fatal("fetched outputs differ from the streamed ones")
	}

	entries, _ := os.ReadDir(w.srv.buildsDir)
	if len(entries) != 0 {
		t.Fatalf("build directories left behind: %v", entries)
	}
}

func TestRunBuild_RejectsBadInput(t *testing.T) {
	key := "cluster-secret"
	tests := []struct {
		name  string
		cfg   Config
		files map[string]string
		lease string
		send  func(string) []byte
		want  codes.Code
	}{
		{"corrupt content", Config{}, map[string]string{"src/a.txt": "A"}, "", func(string) []byte { return []byte("Z") }, codes.InvalidArgument},
		{"escaping path", Config{}, map[string]string{"../evil.txt": "A"}, "", nil, codes.InvalidArgument},
		{"absolute path", Config{}, map[string]string{"/etc/evil": "A"}, "", nil, codes.InvalidArgument},
		{"too large", Config{MaxProjectBytes: 3}, map[string]string{"src/a.txt": "ABCD"}, "", nil, codes.ResourceExhausted},
		{"no lease", Config{RequireLease: true, LeaseKey: key}, map[string]string{"src/a.txt": "A"}, "", nil, codes.PermissionDenied},
		{"lease for another worker", Config{RequireLease: true, LeaseKey: key}, map[string]string{"src/a.txt": "A"},
			lease.Sign([]byte(key), "t1", "w2", time.Now().Add(time.Minute)), nil, codes.PermissionDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newProjectWorker(t, tt.cfg)
			_, err := w.run(t, &pb.BuildRequest{TaskId: "t1", CustomBuilder: "concat"}, tt.files, tt.lease, tt.send)
			if status.Code(err) != tt.want {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}

	w := newProjectWorker(t, Config{RequireLease: true, LeaseKey: key})
	res, err := w.run(t, &pb.BuildRequest{TaskId: "t1", CustomBuilder: "concat"}, map[string]string{"src/a.txt": "A"},
		lease.Sign([]byte(key), "t1", "w1", time.Now().Add(time.Minute)), nil)
	if err != nil || res.resp.GetStatus() != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("valid lease: err=%v resp=%v", err, res.resp)
	}
}

func TestRunBuild_AsksForMissingDependencyLayer(t *testing.T) {
	w := newProjectWorker(t, Config{})
	req := &pb.BuildRequest{TaskId: "t1", CustomBuilder: "concat", DepsHash: "layer1"}
	res, err := w.run(t, req, map[string]string{"src/a.txt": "A"}, "", func(k string) []byte {
		if k == "deps:layer1" {
			return []byte("node_modules tar")
		}
		return []byte("A")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.need) != 2 || res.need[1] != "deps:layer1" {
		t.Fatalf("need = %v, want the file and the layer", res.need)
	}
	if !w.srv.deps.Has("layer1") {
		t.Fatal("dependency layer not stored")
	}
	res, err = w.run(t, &pb.BuildRequest{TaskId: "t2", CustomBuilder: "concat", DepsHash: "layer1"}, map[string]string{"src/a.txt": "A"}, "", nil)
	if err != nil || len(res.need) != 0 {
		t.Fatalf("second build: need=%v err=%v", res.need, err)
	}
}

func TestRunBuild_DisabledWithoutStore(t *testing.T) {
	s := &Server{config: Config{MaxConcurrent: 1}, capabilities: &pb.WorkerCapabilities{WorkerId: "w1"}}
	if err := s.RunBuild(nil); status.Code(err) != codes.Unimplemented {
		t.Fatalf("err = %v, want Unimplemented (the client then relays)", err)
	}
	if err := s.FetchOutputs(&pb.FetchOutputsRequest{}, nil); status.Code(err) != codes.Unimplemented {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenProjectStore_OneWorkerPerStore(t *testing.T) {
	dir := t.TempDir()
	first, err := openProjectStore(Config{ProjectStoreDir: dir})
	if err != nil || first == nil {
		t.Fatalf("first worker could not open the store: %v", err)
	}
	defer first.lock.Close()
	if _, err := openProjectStore(Config{ProjectStoreDir: dir}); err == nil {
		t.Fatal("a second worker opened a store already in use")
	}
	if none, err := openProjectStore(Config{}); none != nil || err != nil {
		t.Fatal("no directory must mean no store, without an error")
	}
}
