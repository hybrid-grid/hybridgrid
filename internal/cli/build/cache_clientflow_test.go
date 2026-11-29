package build

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/compiler"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
)

// objectCoordinator answers every Compile with a fixed successful object.
type objectCoordinator struct {
	pb.UnimplementedBuildServiceServer
	calls  atomic.Int32
	object []byte

	mu      sync.Mutex
	reports []*pb.ReportCacheHitRequest
}

// ReportCacheHit records the report, as the real coordinator would count it.
func (c *objectCoordinator) ReportCacheHit(_ context.Context, req *pb.ReportCacheHitRequest) (*pb.ReportCacheHitResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, req)
	return &pb.ReportCacheHitResponse{Acknowledged: true}, nil
}

func (c *objectCoordinator) cacheHitReports() []*pb.ReportCacheHitRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*pb.ReportCacheHitRequest(nil), c.reports...)
}

func (c *objectCoordinator) Compile(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error) {
	c.calls.Add(1)
	return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: c.object}, nil
}

// newClientFlowService is one `hgbuild cc` process: a fresh Service on the
// shared cache dir, connected to the stub coordinator.
func newClientFlowService(t *testing.T, cacheDir, addr string) *Service {
	t.Helper()
	cfg := DefaultConfig()
	cfg.CacheDir = cacheDir
	cfg.FallbackEnabled = false // --no-fallback
	cfg.Verbose = true          // -v
	svc, err := New(cfg)
	if err != nil {
		t.Errorf("New: %v", err)
		return nil
	}
	c, err := client.New(client.Config{Address: addr, Insecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Errorf("client.New: %v", err)
		return nil
	}
	svc.SetClient(c)
	svc.maxRetries = 1
	return svc
}

func startObjectCoordinator(t *testing.T, object []byte) (*objectCoordinator, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	coord := &objectCoordinator{object: object}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, coord)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return coord, lis.Addr().String()
}

// runCC mirrors one `hgbuild -v cc --no-fallback -O2 -c src\X.c -o obj\X.o`.
func runCC(t *testing.T, svc *Service, src, out, buildID string) *Result {
	t.Helper()
	parsed := compiler.Parse([]string{"gcc", "-O2", "-c", src, "-o", out})
	if parsed == nil || !parsed.IsDistributable() {
		t.Errorf("args not distributable: %+v", parsed)
		return nil
	}
	res, err := svc.Build(context.Background(), &Request{
		TaskID:     "task-" + filepath.Base(src),
		BuildID:    buildID,
		SourceFile: parsed.InputFiles[0],
		OutputFile: parsed.OutputFile,
		Args:       parsed,
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    30 * time.Second,
	})
	if err != nil {
		t.Errorf("Build %s: %v", src, err)
		return nil
	}
	return res
}

// TestClientFlow_SecondRunHitsCache drives the real Service cache path the
// way two consecutive make runs do: relative source paths (filepath.Join
// yields backslashes on Windows, like src\X.c in cmd.exe), a different -o and
// HG_BUILD_ID on the second run, one fresh Service (as one process would
// be) per translation unit, 16 compiled concurrently.
func TestClientFlow_SecondRunHitsCache(t *testing.T) {
	const units = 32
	object := bytes.Repeat([]byte{0x7f, 'E', 'L', 'F', 0, 1, 2, 3}, 64)
	coord, addr := startObjectCoordinator(t, object)

	root := t.TempDir()
	cacheDir := filepath.Join(root, "home", ".hybridgrid", "cache")
	proj := filepath.Join(root, "proj")
	if err := os.MkdirAll(filepath.Join(proj, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	srcOf := func(i int) string { return filepath.Join("src", fmt.Sprintf("u%d.c", i)) }
	for i := 0; i < units; i++ {
		body := fmt.Sprintf("int f%d(void) { return %d; }\r\n", i, i)
		if err := os.WriteFile(filepath.Join(proj, srcOf(i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(proj)

	pass := func(objDir, buildID string) int {
		var wg sync.WaitGroup
		var hits atomic.Int32
		sem := make(chan struct{}, 16)
		for i := 0; i < units; i++ {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int) {
				defer wg.Done()
				defer func() { <-sem }()
				svc := newClientFlowService(t, cacheDir, addr)
				if svc == nil {
					return
				}
				res := runCC(t, svc, srcOf(i), filepath.Join(objDir, fmt.Sprintf("u%d.o", i)), buildID)
				if err := svc.Close(); err != nil {
					t.Errorf("unit %d: Close: %v", i, err)
				}
				if res == nil {
					return
				}
				if !bytes.Equal(res.ObjectFile, object) {
					t.Errorf("unit %d: object mismatch", i)
				}
				if res.CacheHit {
					hits.Add(1)
				}
			}(i)
		}
		wg.Wait()
		return int(hits.Load())
	}

	if hits := pass("obj", "build-one"); hits != 0 {
		t.Errorf("first pass: %d cache hits, want 0", hits)
	}
	if got := coord.calls.Load(); got != units {
		t.Fatalf("first pass: %d remote compiles, want %d", got, units)
	}

	// Second run: different -o dir and build id, the key must not care.
	if hits := pass("obj2", "build-two"); hits != units {
		t.Errorf("second pass: %d of %d cache hits (remote compiles total %d)", hits, units, coord.calls.Load())
	}
	if got := coord.calls.Load(); got != units {
		t.Errorf("second pass reached the coordinator: %d total remote compiles, want %d", got, units)
	}
	if reports := coord.cacheHitReports(); len(reports) != units {
		t.Errorf("second pass sent %d cache hit reports, want one per hit (%d)", len(reports), units)
	}
}

// TestClientFlow_CacheHitReportCarriesTaskDetail: a hit served from the
// local cache reports one entry with the build id, task id, source name and
// command, so the coordinator can show the build.
func TestClientFlow_CacheHitReportCarriesTaskDetail(t *testing.T) {
	object := bytes.Repeat([]byte{0x7f, 'E', 'L', 'F'}, 64)
	coord, addr := startObjectCoordinator(t, object)

	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	proj := filepath.Join(root, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "main.c"), []byte("int main(void) { return 0; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(proj)

	run := func(buildID string) *Result {
		svc := newClientFlowService(t, cacheDir, addr)
		if svc == nil {
			t.FailNow()
		}
		defer svc.Close()
		return runCC(t, svc, "main.c", "main.o", buildID)
	}

	if res := run("warmup-build"); res == nil || res.CacheHit {
		t.Fatalf("first run = %+v, want a remote compile", res)
	}
	if got := len(coord.cacheHitReports()); got != 0 {
		t.Fatalf("a miss reported %d cache hits", got)
	}

	if res := run("cachedonly-1"); res == nil || !res.CacheHit {
		t.Fatalf("second run = %+v, want a cache hit", res)
	}
	reports := coord.cacheHitReports()
	if len(reports) != 1 {
		t.Fatalf("%d cache hit reports, want exactly 1 per hit", len(reports))
	}
	r := reports[0]
	if r.GetHits() != 1 || r.GetBuildId() != "cachedonly-1" || len(r.GetEntries()) != 1 {
		t.Fatalf("report = %v, want hits=1 build_id=cachedonly-1 and one entry", r)
	}
	e := r.GetEntries()[0]
	if e.GetTaskId() != "task-main.c" || e.GetSourceFilename() != "main.c" || e.GetSavedMs() != 0 {
		t.Errorf("entry = %v, want task-main.c / main.c / saved 0", e)
	}
	if !strings.HasPrefix(e.GetCommand(), "gcc ") || !strings.Contains(e.GetCommand(), "-c") {
		t.Errorf("command = %q, want the compiler invocation summary", e.GetCommand())
	}
}
