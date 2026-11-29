package server

import (
	"bytes"
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/lease"
)

const directToken = "cluster-secret"

// startDirectCoordinator serves s over TCP, as a client reaches it.
func startDirectCoordinator(t *testing.T, cfg Config) (*Server, *client.Client) {
	t.Helper()
	s := New(cfg)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, s)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	c, err := client.New(client.Config{Address: lis.Addr().String(), Insecure: true, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return s, c
}

// compileWorker is a test worker answering Compile with reply and recording
// what it received.
type compileWorker struct {
	id     string
	addr   string
	mu     sync.Mutex
	calls  int
	leases []string
	bytes  int
}

func startCompileWorker(t *testing.T, s *Server, id string, reply func(call int) (*pb.CompileResponse, error)) *compileWorker {
	t.Helper()
	w := &compileWorker{id: id}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, &mockWorkerBuildService{compileFn: func(_ context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
		w.mu.Lock()
		w.calls++
		call := w.calls
		w.leases = append(w.leases, req.GetLease())
		w.bytes += len(req.GetPreprocessedSource())
		w.mu.Unlock()
		return reply(call)
	}})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	w.addr = lis.Addr().String()
	if err := s.registry.Add(&registry.WorkerInfo{
		ID: id, Address: w.addr, MaxParallel: 4,
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: id, Os: "linux", CpuCores: 4, NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp: &pb.CppCapability{Compilers: []string{"gcc"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *compileWorker) snapshot() (calls int, leases []string, received int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls, append([]string(nil), w.leases...), w.bytes
}

func objectReply(obj string) func(int) (*pb.CompileResponse, error) {
	return func(int) (*pb.CompileResponse, error) {
		return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte(obj)}, nil
	}
}

func compileErrorReply(stderr string) func(int) (*pb.CompileResponse, error) {
	return func(int) (*pb.CompileResponse, error) {
		return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_FAILED, ExitCode: 1, Stderr: stderr}, nil
	}
}

func directRequest(task string) *pb.CompileRequest {
	return &pb.CompileRequest{
		TaskId: task, Compiler: "gcc", ClientOs: "linux",
		CompilerArgs:       []string{"-c", "-O2"},
		PreprocessedSource: bytes.Repeat([]byte("int x;\n"), 1000),
		SourceFilename:     "x.c",
	}
}

func TestCompileDirect_SourceGoesStraightToWorker(t *testing.T) {
	s, c := startDirectCoordinator(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 10 * time.Second, AuthToken: directToken})
	w := startCompileWorker(t, s, "w1", objectReply("object-w1"))
	req := directRequest("direct-1")

	resp, err := c.Compile(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != pb.TaskStatus_STATUS_COMPLETED || string(resp.ObjectFile) != "object-w1" {
		t.Fatalf("resp = %v %q, want the worker's object", resp.Status, resp.ObjectFile)
	}
	calls, leases, received := w.snapshot()
	if calls != 1 || received != len(req.PreprocessedSource) {
		t.Fatalf("worker calls=%d received=%d bytes, want 1 call with the full source", calls, received)
	}
	if err := lease.Verify([]byte(directToken), leases[0], "direct-1", "w1", time.Now()); err != nil {
		t.Fatalf("worker got no valid lease: %v", err)
	}
	if direct, relayed := s.DirectStats(); direct != 1 || relayed != 0 {
		t.Fatalf("direct=%d relayed=%d, want 1/0", direct, relayed)
	}
	if got, ok, active := atomic.LoadInt64(&s.totalTasks), atomic.LoadInt64(&s.successTasks), atomic.LoadInt64(&s.activeTasks); got != 1 || ok != 1 || active != 0 {
		t.Fatalf("total=%d success=%d active=%d", got, ok, active)
	}
	if wi, _ := s.registry.Get("w1"); wi.ActiveTasks != 0 {
		t.Fatalf("slot leaked: %d", wi.ActiveTasks)
	}
}

func TestCompileDirect_FailsOverOnWorkerFailure(t *testing.T) {
	s, c := startDirectCoordinator(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 10 * time.Second})
	bad := startCompileWorker(t, s, "bad", func(int) (*pb.CompileResponse, error) {
		return nil, status.Error(codes.FailedPrecondition, "compiler missing")
	})
	good := startCompileWorker(t, s, "good", objectReply("object-good"))
	bookOthers(t, s, "good") // bad is selected first

	resp, err := c.Compile(context.Background(), directRequest("direct-2"))
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.ObjectFile) != "object-good" {
		t.Fatalf("object = %q, want the failover worker's", resp.ObjectFile)
	}
	if bc, _, _ := bad.snapshot(); bc != 1 {
		t.Fatalf("bad worker calls = %d", bc)
	}
	if gc, _, _ := good.snapshot(); gc != 1 {
		t.Fatalf("good worker calls = %d", gc)
	}
	if direct, relayed := s.DirectStats(); direct != 2 || relayed != 0 {
		t.Fatalf("direct=%d relayed=%d, want 2/0", direct, relayed)
	}
}

func TestCompileDirect_CompileErrorRetryKeepsTheRightAttempt(t *testing.T) {
	t.Run("retry succeeds: its object is kept", func(t *testing.T) {
		s, c := startDirectCoordinator(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 10 * time.Second})
		startCompileWorker(t, s, "first", compileErrorReply("bad toolchain"))
		startCompileWorker(t, s, "second", objectReply("object-second"))
		bookOthers(t, s, "second")

		resp, err := c.Compile(context.Background(), directRequest("direct-3"))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Status != pb.TaskStatus_STATUS_COMPLETED || string(resp.ObjectFile) != "object-second" {
			t.Fatalf("resp = %v %q", resp.Status, resp.ObjectFile)
		}
	})
	t.Run("both fail: the first attempt's diagnostics are kept", func(t *testing.T) {
		s, c := startDirectCoordinator(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 10 * time.Second})
		startCompileWorker(t, s, "first", compileErrorReply("error from first"))
		startCompileWorker(t, s, "second", compileErrorReply("error from second"))
		bookOthers(t, s, "second")

		resp, err := c.Compile(context.Background(), directRequest("direct-4"))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Status != pb.TaskStatus_STATUS_FAILED || resp.Stderr != "error from first" {
			t.Fatalf("resp = %v %q, want the first worker's error", resp.Status, resp.Stderr)
		}
	})
}

func TestCompileDirect_RelaysWhenClientCannotReachWorker(t *testing.T) {
	s, c := startDirectCoordinator(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 10 * time.Second})
	// The first call (the client's) fails as an unreachable worker does;
	// the coordinator's relayed call gets through.
	w := startCompileWorker(t, s, "w1", func(call int) (*pb.CompileResponse, error) {
		if call == 1 {
			return nil, status.Error(codes.Unavailable, "connection refused")
		}
		return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte("relayed-object")}, nil
	})

	resp, err := c.Compile(context.Background(), directRequest("direct-5"))
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.ObjectFile) != "relayed-object" {
		t.Fatalf("object = %q, want the relayed attempt's", resp.ObjectFile)
	}
	if calls, _, _ := w.snapshot(); calls != 2 {
		t.Fatalf("worker calls = %d, want the client's and the relayed one", calls)
	}
	if direct, relayed := s.DirectStats(); direct != 0 || relayed != 1 {
		t.Fatalf("direct=%d relayed=%d, want 0/1", direct, relayed)
	}
}

func TestCompileDirect_NoWorker(t *testing.T) {
	_, c := startDirectCoordinator(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 2 * time.Second, DispatchQueueTimeout: 0})
	resp, err := c.Compile(context.Background(), directRequest("direct-6"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED || len(resp.ObjectFile) != 0 {
		t.Fatalf("resp = %v, want a failure without object", resp.Status)
	}
}
