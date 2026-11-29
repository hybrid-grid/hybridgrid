package build

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/compiler"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/workerfailure"
)

// scriptedCoordinator answers every Compile with fn and counts the calls.
type scriptedCoordinator struct {
	pb.UnimplementedBuildServiceServer
	calls atomic.Int32
	fn    func() (*pb.CompileResponse, error)
}

func (c *scriptedCoordinator) Compile(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error) {
	c.calls.Add(1)
	return c.fn()
}

// newScriptedService returns a Service wired to a fake coordinator, with
// remote retries enabled so a wrongly retried failure shows up as extra calls.
func newScriptedService(t *testing.T, fallbackEnabled bool, fn func() (*pb.CompileResponse, error)) (*Service, *scriptedCoordinator, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	coord := &scriptedCoordinator{fn: fn}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, coord)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	tmp := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(tmp, "cache")
	cfg.FallbackEnabled = fallbackEnabled
	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	c, err := client.New(client.Config{Address: lis.Addr().String(), Insecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	svc.SetClient(c)
	svc.maxRetries = 3
	svc.retryDelay = time.Millisecond
	return svc, coord, tmp
}

func requireGCC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc not available")
	}
}

func scriptedRequest(t *testing.T, tmp, body string) *Request {
	t.Helper()
	src := filepath.Join(tmp, "unit.c")
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Request{
		TaskID:     "task-worker-failure",
		SourceFile: src,
		OutputFile: filepath.Join(tmp, "unit.o"),
		Args: &compiler.ParsedArgs{
			Compiler:      "gcc",
			IsCompileOnly: true,
			InputFiles:    []string{src},
		},
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    30 * time.Second,
	}
}

// All workers failed on the coordinator: no client-side retry storm, and the
// compile falls back to local gcc.
func TestService_Build_WorkerFailureFallsBackLocally(t *testing.T) {
	requireGCC(t)
	svc, coord, tmp := newScriptedService(t, true, func() (*pb.CompileResponse, error) {
		return nil, workerfailure.New("compile failed on 2 worker(s) (a, b) for infrastructure reasons: connection refused")
	})

	result, err := svc.Build(context.Background(), scriptedRequest(t, tmp, "int main(void) { return 0; }"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !result.Fallback || result.ExitCode != 0 {
		t.Fatalf("Fallback=%v ExitCode=%d stderr=%q, want a successful local fallback", result.Fallback, result.ExitCode, result.Stderr)
	}
	if !strings.Contains(result.FallbackReason, "infrastructure reasons") {
		t.Errorf("FallbackReason = %q, want the coordinator's explanation", result.FallbackReason)
	}
	if got := coord.calls.Load(); got != 1 {
		t.Errorf("coordinator calls = %d, want 1 (a worker-failure error must not be retried by the client)", got)
	}
}

// --no-fallback still fails, and says why.
func TestService_Build_WorkerFailureWithoutFallbackFails(t *testing.T) {
	svc, coord, tmp := newScriptedService(t, false, func() (*pb.CompileResponse, error) {
		return nil, workerfailure.New("compile failed on 1 worker(s) (a) for infrastructure reasons: boom")
	})

	_, err := svc.Build(context.Background(), scriptedRequest(t, tmp, "int main(void) { return 0; }"))
	if err == nil {
		t.Fatal("Build succeeded with fallback disabled")
	}
	if !strings.Contains(err.Error(), "fallback is disabled") || !strings.Contains(err.Error(), "infrastructure reasons") {
		t.Errorf("err = %v, want the disabled-fallback error with the reason", err)
	}
	if got := coord.calls.Load(); got != 1 {
		t.Errorf("coordinator calls = %d, want 1", got)
	}
}

// A genuine compile error from the worker is the user's bug: returned as is,
// no fallback, no retry.
func TestService_Build_CompileErrorDoesNotFallBack(t *testing.T) {
	requireGCC(t)
	svc, coord, tmp := newScriptedService(t, true, func() (*pb.CompileResponse, error) {
		return &pb.CompileResponse{
			Status:   pb.TaskStatus_STATUS_FAILED,
			ExitCode: 1,
			Stderr:   "unit.c:1:1: error: expected ';'",
		}, nil
	})

	// Valid source: a local fallback would succeed, so exit 1 proves none ran.
	result, err := svc.Build(context.Background(), scriptedRequest(t, tmp, "int main(void) { return 0; }"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if result.Fallback || result.ExitCode != 1 || !strings.Contains(result.Stderr, "expected ';'") {
		t.Fatalf("Fallback=%v ExitCode=%d stderr=%q, want the worker's compile error untouched", result.Fallback, result.ExitCode, result.Stderr)
	}
	if got := coord.calls.Load(); got != 1 {
		t.Errorf("coordinator calls = %d, want 1", got)
	}
}
