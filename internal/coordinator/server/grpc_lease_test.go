package server

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/lease"
)

func TestCompile_ProxiedRequestCarriesLease(t *testing.T) {
	const token = "cluster-secret"
	s, _, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 10 * time.Second, AuthToken: token})
	defer cleanup()
	got := make(chan string, 1)
	addr, stop := setupTestCompileWorker(t, func(_ context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
		got <- req.GetLease()
		return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte("o")}, nil
	})
	defer stop()
	if err := s.registry.Add(&registry.WorkerInfo{
		ID: "w1", Address: addr, MaxParallel: 4,
		Capabilities: &pb.WorkerCapabilities{WorkerId: "w1", Os: "linux", NativeArch: pb.Architecture_ARCH_X86_64, Cpp: &pb.CppCapability{Compilers: []string{"gcc"}}},
	}); err != nil {
		t.Fatal(err)
	}

	req := &pb.CompileRequest{TaskId: "proxy-1", Compiler: "gcc", ClientOs: "linux", PreprocessedSource: []byte("int x;")}
	if _, err := s.Compile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := lease.Verify([]byte(token), <-got, "proxy-1", "w1", time.Now()); err != nil {
		t.Fatalf("proxied compile carried no valid lease: %v", err)
	}
}

// setupTestCompileWorker serves a test worker answering Compile with fn.
func setupTestCompileWorker(t *testing.T, fn func(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error)) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, &mockWorkerBuildService{compileFn: fn})
	go func() { _ = srv.Serve(lis) }()
	return lis.Addr().String(), srv.Stop
}
