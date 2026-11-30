package server

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/telemetry"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startServing runs s.Start (the real serving path, with its own
// grpc.Server) and returns a client connection to it.
func startServing(t *testing.T, s *Server) *grpc.ClientConn {
	t.Helper()
	go func() { _ = s.Start() }()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(s.config.Port))
	deadline := time.Now().Add(3 * time.Second)
	for {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("coordinator did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// blockingWorker serves Compile with fn.
func blockingWorker(t *testing.T, fn func(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error)) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, &mockWorkerBuildService{compileFn: fn})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func stopWithin(t *testing.T, s *Server, limit time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("Stop did not return within %v", limit)
	}
}

func TestStop_DashboardStreamDoesNotHoldShutdown(t *testing.T) {
	s := New(Config{Port: freePort(t), HeartbeatTTL: 30 * time.Second})
	svc := telemetry.NewService(telemetry.NewStore(), s.NewStatsProvider())
	s.SetTelemetry(svc)
	conn := startServing(t, s)

	// A dashboard keeps this stream open for as long as it runs.
	stream, err := pb.NewTelemetryServiceClient(conn).StreamEvents(context.Background(), &pb.StreamTelemetryEventsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			if _, err := stream.Recv(); err != nil {
				return
			}
		}
	}()
	time.Sleep(100 * time.Millisecond) // the stream is established

	stopWithin(t, s, 5*time.Second)
}

func TestStop_HungRPCIsCutOffAfterTheTimeout(t *testing.T) {
	old := gracefulStopTimeout
	gracefulStopTimeout = 300 * time.Millisecond
	t.Cleanup(func() { gracefulStopTimeout = old })

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	workerAddr := blockingWorker(t, func(ctx context.Context, _ *pb.CompileRequest) (*pb.CompileResponse, error) {
		select { // a compile that never finishes on its own
		case <-release:
		case <-ctx.Done():
		}
		return nil, ctx.Err()
	})

	s := New(Config{Port: freePort(t), HeartbeatTTL: 30 * time.Second, RequestTimeout: time.Hour})
	if err := s.registry.Add(&registry.WorkerInfo{
		ID: "w1", Address: workerAddr, MaxParallel: 4,
		Capabilities: &pb.WorkerCapabilities{WorkerId: "w1", Os: "linux", NativeArch: pb.Architecture_ARCH_X86_64, Cpp: &pb.CppCapability{Compilers: []string{"gcc"}}},
	}); err != nil {
		t.Fatal(err)
	}
	conn := startServing(t, s)
	go func() {
		_, _ = pb.NewBuildServiceClient(conn).Compile(context.Background(), &pb.CompileRequest{
			TaskId: "hung", Compiler: "gcc", ClientOs: "linux", PreprocessedSource: []byte("int x;"),
		})
	}()
	time.Sleep(200 * time.Millisecond) // the compile is in flight

	stopWithin(t, s, 5*time.Second)
}
