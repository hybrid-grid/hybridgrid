package server

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

// slowHealthWorker answers HealthCheck after delay, standing in for a
// worker that far away on the network.
type slowHealthWorker struct {
	pb.UnimplementedBuildServiceServer
	delay time.Duration
}

func (w *slowHealthWorker) HealthCheck(context.Context, *pb.HealthRequest) (*pb.HealthResponse, error) {
	time.Sleep(w.delay)
	return &pb.HealthResponse{Healthy: true}, nil
}

func startHealthWorker(t *testing.T, delay time.Duration) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, &slowHealthWorker{delay: delay})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func TestProbeWorkers_MeasuresRoundTripPerWorker(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: time.Minute, SchedulerType: "hybrid-linucb"})
	t.Cleanup(s.Stop)
	for id, delay := range map[string]time.Duration{"near": 0, "far": 25 * time.Millisecond} {
		if err := s.registry.Add(&registry.WorkerInfo{
			ID: id, Address: startHealthWorker(t, delay), MaxParallel: 4,
			Capabilities: &pb.WorkerCapabilities{WorkerId: id, Os: "linux", NativeArch: pb.Architecture_ARCH_X86_64, Cpp: &pb.CppCapability{Compilers: []string{"gcc"}}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	for i := 0; i < 3; i++ {
		s.probeWorkers()
	}
	near, far := s.latency.Get("near"), s.latency.Get("far")
	if !(near < 20 && far >= 25) {
		t.Fatalf("near=%.2fms far=%.2fms", near, far)
	}

	// The scheduler reads the same tracker: LinUCB's candidates see it.
	if got := s.snapshotCandidates(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, ""); len(got) != 2 || got[0].RTTMs == got[1].RTTMs {
		t.Fatalf("candidates %+v carry no distinct RTT", got)
	}

	// A worker that left is forgotten.
	_ = s.registry.Remove("far")
	s.probeWorkers()
	if s.latency.Measured("far") {
		t.Fatal("a removed worker kept its latency")
	}
}

func TestProbeLoop_StopsWithTheServer(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: time.Minute, RTTProbeInterval: time.Millisecond})
	done := make(chan struct{})
	go func() { s.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop hung with the probe loop running")
	}
}
