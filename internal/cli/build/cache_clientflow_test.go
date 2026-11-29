package build

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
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
}
