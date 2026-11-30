package server

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	coord "github.com/h3nr1-d14z/hybridgrid/internal/coordinator/server"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/cas"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/executor"
)

// cluster is a coordinator and one worker (serving the concat plugin)
// on real TCP ports, as hgbuild meets them.
type cluster struct {
	coord      *coord.Server
	coordAddr  string
	worker     *Server
	workerAddr string
}

func freeAddr(t *testing.T) (string, int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String(), l.Addr().(*net.TCPAddr).Port
}

func newCluster(t *testing.T, withStore bool) *cluster {
	t.Helper()
	pw := newProjectWorker(t, Config{})
	w := pw.srv
	if !withStore {
		w.projects = nil
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	pb.RegisterBuildServiceServer(gs, w)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	addr, port := freeAddr(t)
	c := coord.New(coord.Config{Port: port, HeartbeatTTL: time.Minute, RequestTimeout: time.Minute, BuilderCacheDir: t.TempDir()})
	if err := c.Registry().Add(&registry.WorkerInfo{
		ID: "w1", Address: lis.Addr().String(), MaxParallel: 4,
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: "w1", Os: "linux", NativeArch: pb.Architecture_ARCH_X86_64,
			CustomBuilders: []string{"concat"}, CustomBuilderVersions: map[string]string{"concat": "v1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	go func() { _ = c.Start() }()
	t.Cleanup(c.Stop)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if conn, err := net.Dial("tcp", addr); err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("coordinator did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return &cluster{coord: c, coordAddr: addr, worker: w, workerAddr: lis.Addr().String()}
}

func (c *cluster) client(t *testing.T, disableDirect bool) *client.Client {
	t.Helper()
	cl, err := client.New(client.Config{Address: c.coordAddr, Insecure: true, Timeout: time.Minute, DisableDirect: disableDirect})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })
	return cl
}

func project(t *testing.T, files map[string]string) *projectsync.Project {
	t.Helper()
	root := t.TempDir()
	for name, data := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proj, err := projectsync.FromDir(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return proj
}

var taskSeq int

func buildConcat(t *testing.T, cl *client.Client, proj *projectsync.Project) (*pb.BuildResponse, string) {
	t.Helper()
	taskSeq++
	res, err := cl.BuildProject(context.Background(), &pb.BuildRequest{
		TaskId: "task-" + strconv.Itoa(taskSeq), BuildId: "build-e2e", CustomBuilder: "concat",
	}, proj)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(res.Remove)
	if res.Response.GetStatus() != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("build failed: %s", res.Response.GetStderr())
	}
	data, err := os.ReadFile(res.OutputsPath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := executor.ExtractSourceArchive(dir, data); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(filepath.Join(dir, "out", "all.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return res.Response, string(out)
}

func TestProjectBuild_DirectThroughTheCluster(t *testing.T) {
	useHashCacheDir(t)
	c := newCluster(t, true)
	cl := c.client(t, false)

	resp, out := buildConcat(t, cl, project(t, map[string]string{"src/a.txt": "A", "src/b.txt": "B"}))
	if out != "AB" || resp.GetWorkerId() != "w1" {
		t.Fatalf("outputs %q from %q", out, resp.GetWorkerId())
	}
	if resp.GetOutputsRef() == nil {
		t.Fatal("direct build reported no outputs kept by the worker")
	}
	blobs := c.worker.projects.Stats().Blobs // 2 sources + outputs

	// One file changed: the worker receives that file only.
	resp, out = buildConcat(t, cl, project(t, map[string]string{"src/a.txt": "A", "src/b.txt": "C"}))
	if out != "AC" || resp.GetFromCache() {
		t.Fatalf("rebuild outputs %q (cache %v)", out, resp.GetFromCache())
	}
	if got := c.worker.projects.Stats().Blobs; got != blobs+2 {
		t.Fatalf("store grew by %d blobs, want 2 (the changed file and the new outputs)", got-blobs)
	}

	// The same project again: a cache hit, fetched from the worker.
	resp, out = buildConcat(t, cl, project(t, map[string]string{"src/a.txt": "A", "src/b.txt": "C"}))
	if out != "AC" || !resp.GetFromCache() {
		t.Fatalf("cached build outputs %q (cache %v)", out, resp.GetFromCache())
	}

	// The worker lost the cached outputs: the client builds again.
	store, err := cas.Open(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	c.worker.projects = store
	resp, out = buildConcat(t, cl, project(t, map[string]string{"src/a.txt": "A", "src/b.txt": "C"}))
	if out != "AC" || resp.GetFromCache() {
		t.Fatalf("after losing the cached outputs: %q (cache %v)", out, resp.GetFromCache())
	}
}

func TestProjectBuild_WorkerWithoutStoreIsRelayed(t *testing.T) {
	useHashCacheDir(t)
	c := newCluster(t, false)
	resp, out := buildConcat(t, c.client(t, false), project(t, map[string]string{"src/a.txt": "X"}))
	if out != "X" || resp.GetOutputsRef() != nil {
		t.Fatalf("relayed build: outputs %q, ref %v", out, resp.GetOutputsRef())
	}
}

func TestProjectBuild_ThroughTheCoordinatorWhenDirectIsOff(t *testing.T) {
	useHashCacheDir(t)
	c := newCluster(t, true)
	resp, out := buildConcat(t, c.client(t, true), project(t, map[string]string{"src/a.txt": "Y"}))
	if out != "Y" || resp.GetOutputsRef() != nil {
		t.Fatalf("archive build: outputs %q, ref %v", out, resp.GetOutputsRef())
	}
	if c.worker.projects.Stats().Blobs != 0 {
		t.Fatal("the archive path used the worker's project store")
	}
}

func useHashCacheDir(t *testing.T) {
	t.Helper()
	t.Setenv("HG_HASH_CACHE_DIR", t.TempDir())
}
