package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/taskid"
)

// reportingCoordinator compiles every request to a fixed object and records
// the cache hit reports it receives.
type reportingCoordinator struct {
	pb.UnimplementedBuildServiceServer
	mu      sync.Mutex
	compile int
	reports []*pb.ReportCacheHitRequest
}

func (c *reportingCoordinator) Compile(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.compile++
	return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte("OBJECT-BYTES")}, nil
}

func (c *reportingCoordinator) ReportCacheHit(_ context.Context, req *pb.ReportCacheHitRequest) (*pb.ReportCacheHitResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, req)
	return &pb.ReportCacheHitResponse{Acknowledged: true}, nil
}

// TestBuildCmd_CacheHitReportCarriesBuildAndTasks: `hgbuild build a.c b.c`
// served entirely from the client cache sends one batched report naming the
// build, with one entry per file (task id, source name, command).
func TestBuildCmd_CacheHitReportCarriesBuildAndTasks(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	coord := &reportingCoordinator{}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, coord)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	proj := t.TempDir()
	for _, name := range []string{"a.c", "b.c"} {
		if err := os.WriteFile(filepath.Join(proj, name), []byte("int "+strings.TrimSuffix(name, ".c")+"(void) { return 1; }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(proj)

	oldCoordinator, oldInsecure := coordinator, insecure
	coordinator, insecure = lis.Addr().String(), true
	t.Cleanup(func() { coordinator, insecure = oldCoordinator, oldInsecure })

	run := func(buildID string) {
		t.Helper()
		t.Setenv(taskid.BuildIDEnvVar, buildID)
		cmd := newBuildCmd()
		cmd.SetArgs([]string{"a.c", "b.c"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("build %s: %v", buildID, err)
		}
	}

	run("warmup-build")
	if coord.compile != 2 || len(coord.reports) != 0 {
		t.Fatalf("warmup: %d compiles, %d reports; want 2 compiles and no report", coord.compile, len(coord.reports))
	}

	run("cachedonly-1")
	if coord.compile != 2 {
		t.Fatalf("second run reached Compile: %d total compiles, want 2", coord.compile)
	}
	if len(coord.reports) != 1 {
		t.Fatalf("%d reports, want one batched report", len(coord.reports))
	}
	r := coord.reports[0]
	if r.GetHits() != 2 || r.GetBuildId() != "cachedonly-1" || len(r.GetEntries()) != 2 {
		t.Fatalf("report = %v, want hits=2 build_id=cachedonly-1 and 2 entries", r)
	}
	seen := map[string]bool{}
	for _, e := range r.GetEntries() {
		if !strings.HasPrefix(e.GetTaskId(), "task-") || seen[e.GetTaskId()] {
			t.Errorf("entry task id %q: want a unique task- id", e.GetTaskId())
		}
		seen[e.GetTaskId()] = true
		if e.GetSourceFilename() != "a.c" && e.GetSourceFilename() != "b.c" {
			t.Errorf("entry source = %q, want a.c or b.c", e.GetSourceFilename())
		}
		if !strings.HasPrefix(e.GetCommand(), "gcc") {
			t.Errorf("entry command = %q, want the compiler invocation", e.GetCommand())
		}
	}
}
