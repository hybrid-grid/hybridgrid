package server

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
)

func TestHedgeAfter(t *testing.T) {
	const size = 7000
	run := func(id string) *compileRun {
		return &compileRun{worker: &registry.WorkerInfo{ID: id}, sizes: sourceSizes{preprocessed: size}}
	}
	warmed := func(cfg Config) *Server {
		s := New(cfg)
		t.Cleanup(s.Stop)
		if s.slowness != nil {
			for i := 1; i <= 20; i++ {
				s.slowness.ObserveCompleted("ref", slowClassCompile, size, time.Duration(i)*100*time.Millisecond)
			}
		}
		return s
	}

	s := warmed(Config{HeartbeatTTL: time.Minute, SlowRatio: 3, HedgeFactor: 3})
	// p90 of 100ms..2s is 1.8s: 3 × 1.8s + slack.
	if got, want := s.hedgeAfter(run("w1")), 5400*time.Millisecond+hedgeSlack; got != want {
		t.Errorf("hedgeAfter = %v, want %v", got, want)
	}
	s.slowness.MarkSlow("w-slow")
	if got := s.hedgeAfter(run("w-slow")); got != hedgeSlack {
		t.Errorf("hedgeAfter(slow worker) = %v, want %v", got, hedgeSlack)
	}
	unknown := &compileRun{worker: &registry.WorkerInfo{ID: "w1"}, sizes: sourceSizes{preprocessed: 50_000_000}}
	if got := s.hedgeAfter(unknown); got != 0 {
		t.Errorf("hedgeAfter without a reference = %v, want 0", got)
	}
	if got := warmed(Config{HeartbeatTTL: time.Minute, SlowRatio: 3, HedgeFactor: 0}).hedgeAfter(run("w1")); got != 0 {
		t.Errorf("hedgeAfter with hedging off = %v, want 0", got)
	}
	if got := warmed(Config{HeartbeatTTL: time.Minute, SlowRatio: 0, HedgeFactor: 3}).hedgeAfter(run("w1")); got != 0 {
		t.Errorf("hedgeAfter without slow-worker detection = %v, want 0", got)
	}
}

// TestCompileDirect_HedgeWinsOverStuckWorker runs a direct compile through
// a real coordinator to a worker that never answers: the client's local
// hedge result is kept, the worker's call is cancelled, and the attempt is
// recorded against the worker.
func TestCompileDirect_HedgeWinsOverStuckWorker(t *testing.T) {
	s, c := startDirectCoordinator(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 30 * time.Second, SlowRatio: 3, HedgeFactor: 3})
	req := directRequest("hedge-1")
	size := len(req.PreprocessedSource)
	for i := 0; i < 20; i++ {
		s.slowness.ObserveCompleted("ref", slowClassCompile, size, 10*time.Millisecond)
	}

	var workerCancelled atomic.Bool
	addr := startCtxWorker(t, func(ctx context.Context, _ *pb.CompileRequest) (*pb.CompileResponse, error) {
		<-ctx.Done()
		workerCancelled.Store(true)
		return nil, ctx.Err()
	})
	addExperimentWorker(t, s, "stuck", addr, "linux", 4000, 4)

	var hedges atomic.Int32
	ctx := client.WithLocalHedge(context.Background(), func(context.Context) (*pb.CompileResponse, error) {
		hedges.Add(1)
		return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte("local-object"), WorkerId: "local"}, nil
	})
	start := time.Now()
	resp, err := c.Compile(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.ObjectFile) != "local-object" || hedges.Load() != 1 {
		t.Fatalf("object=%q hedges=%d, want the local hedge's object", resp.ObjectFile, hedges.Load())
	}
	if elapsed := time.Since(start); elapsed > hedgeSlack+3*time.Second {
		t.Fatalf("hedged compile took %v", elapsed)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		w, _ := s.registry.Get("stuck")
		if workerCancelled.Load() && w.ActiveTasks == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	w, _ := s.registry.Get("stuck")
	t.Fatalf("worker cancelled=%v active=%d, want the losing call cancelled and its slot freed", workerCancelled.Load(), w.ActiveTasks)
}

// startCtxWorker serves a worker whose Compile sees the call's context.
func startCtxWorker(t *testing.T, compile func(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error)) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, &mockWorkerBuildService{compileFn: compile})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}
