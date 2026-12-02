package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
)

// countingWorker starts a test worker that answers every Build with reply
// and counts the calls.
func countingWorker(t *testing.T, reply func() (*pb.BuildResponse, error)) (addr string, calls *int64) {
	t.Helper()
	calls = new(int64)
	addr, stop := setupTestWorker(t, func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error) {
		atomic.AddInt64(calls, 1)
		return reply()
	})
	t.Cleanup(stop)
	return addr, calls
}

func completed() (*pb.BuildResponse, error) {
	return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED}, nil
}

// bookOthers books a slot on each of others so the least-loaded
// selection deterministically picks the remaining worker first.
func bookOthers(t *testing.T, s *Server, others ...string) {
	t.Helper()
	for _, o := range others {
		if err := s.registry.IncrementTasks(o); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, o := range others {
			s.registry.DecrementTasks(o, true, 0)
		}
	})
}

func TestBuild_WorkerDiesMidBuild_RerunsElsewhere(t *testing.T) {
	tests := []struct {
		name string
		err  error
		// unhealthy is whether the failed worker is taken out of scheduling.
		unhealthy bool
	}{
		{"connection lost", status.Error(codes.Unavailable, "transport is closing"), true},
		{"broken environment", status.Error(codes.FailedPrecondition, "flutter SDK missing"), false},
		{"worker crashed", status.Error(codes.Internal, "panic"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
			defer cleanup()
			badAddr, badCalls := countingWorker(t, func() (*pb.BuildResponse, error) { return nil, tt.err })
			goodAddr, goodCalls := countingWorker(t, completed)
			addFlutterWorker(t, s, "bad", badAddr)
			addFlutterWorker(t, s, "good", goodAddr)
			bookOthers(t, s, "good")

			resp, err := client.Build(context.Background(), newFlutterBuildRequest("mid-1", "cafe01"))
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if resp.Status != pb.TaskStatus_STATUS_COMPLETED {
				t.Fatalf("status = %v (%s), want COMPLETED after failover", resp.Status, resp.Stderr)
			}
			if *badCalls != 1 || *goodCalls != 1 {
				t.Fatalf("calls bad=%d good=%d, want 1 each", *badCalls, *goodCalls)
			}
			bad, _ := s.registry.Get("bad")
			if got := bad.State == registry.WorkerStateUnhealthy; got != tt.unhealthy {
				t.Fatalf("failed worker unhealthy = %v, want %v", got, tt.unhealthy)
			}
			if bad.ActiveTasks != 0 {
				t.Fatalf("failed worker still holds %d slots", bad.ActiveTasks)
			}
			// One build, counted once and as a success.
			if total, ok, failed := atomic.LoadInt64(&s.totalTasks), atomic.LoadInt64(&s.successTasks), atomic.LoadInt64(&s.failedTasks); total != 1 || ok != 1 || failed != 0 {
				t.Fatalf("total=%d success=%d failed=%d, want 1/1/0", total, ok, failed)
			}
			if active := atomic.LoadInt64(&s.activeTasks); active != 0 {
				t.Fatalf("active tasks = %d after the build", active)
			}
		})
	}
}

func TestBuild_BuildErrorIsNotRerun(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	failAddr, failCalls := countingWorker(t, func() (*pb.BuildResponse, error) {
		return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_FAILED, ExitCode: 1, Stderr: "error: lib/main.dart"}, nil
	})
	otherAddr, otherCalls := countingWorker(t, completed)
	addFlutterWorker(t, s, "first", failAddr)
	addFlutterWorker(t, s, "other", otherAddr)
	bookOthers(t, s, "other")

	resp, err := client.Build(context.Background(), newFlutterBuildRequest("err-1", "cafe02"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED {
		t.Fatalf("status = %v, want the build's own failure", resp.Status)
	}
	if *failCalls != 1 || *otherCalls != 0 {
		t.Fatalf("calls first=%d other=%d: a build error must not be re-run", *failCalls, *otherCalls)
	}
	if w, _ := s.registry.Get("first"); w.State == registry.WorkerStateUnhealthy {
		t.Fatal("a worker reporting a build error was marked unhealthy")
	}
}

func TestBuild_EveryWorkerFails_GivesUpAfterBoundedReruns(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	var calls []*int64
	for _, id := range []string{"w1", "w2", "w3", "w4", "w5"} {
		addr, c := countingWorker(t, func() (*pb.BuildResponse, error) {
			return nil, status.Error(codes.Internal, "boom")
		})
		addFlutterWorker(t, s, id, addr)
		calls = append(calls, c)
	}

	resp, err := client.Build(context.Background(), newFlutterBuildRequest("all-1", "cafe03"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED {
		t.Fatalf("status = %v, want FAILED", resp.Status)
	}
	var total int64
	for _, c := range calls {
		if *c > 1 {
			t.Fatal("a worker that failed the build was given it again")
		}
		total += *c
	}
	if total != 1+maxBuildFailovers {
		t.Fatalf("build ran %d times, want %d", total, 1+maxBuildFailovers)
	}
	for _, id := range []string{"w1", "w2", "w3", "w4", "w5"} {
		if w, _ := s.registry.Get(id); w.ActiveTasks != 0 {
			t.Fatalf("%s still holds %d slots", id, w.ActiveTasks)
		}
	}
	if total, failed := atomic.LoadInt64(&s.totalTasks), atomic.LoadInt64(&s.failedTasks); total != 1 || failed != 1 {
		t.Fatalf("total=%d failed=%d, want the build counted once as failed", total, failed)
	}
}

func TestBuild_OnlyWorkerFails_NoFailoverTarget(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	addr, calls := countingWorker(t, func() (*pb.BuildResponse, error) {
		return nil, status.Error(codes.Unavailable, "gone")
	})
	addFlutterWorker(t, s, "only", addr)

	start := time.Now()
	resp, err := client.Build(context.Background(), newFlutterBuildRequest("only-1", "cafe04"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED || *calls != 1 {
		t.Fatalf("status=%v calls=%d, want one failed run", resp.Status, *calls)
	}
	// With nobody else to take it, the build must not sit in the dispatch queue.
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("gave up after %v", took)
	}
	if w, _ := s.registry.Get("only"); w.ActiveTasks != 0 {
		t.Fatalf("slot leaked: %d", w.ActiveTasks)
	}
}

// TestBuild_StalledBuildIsGivenBack: a worker that hands a stalled build
// back is alive, so it stays schedulable and its circuit untouched, but it
// is marked slow and the build is re-run on another worker.
func TestBuild_StalledBuildIsGivenBack(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, SlowRatio: 3})
	defer cleanup()
	stuckAddr, stuckCalls := countingWorker(t, func() (*pb.BuildResponse, error) {
		return nil, giveback.New(giveback.ReasonStalled, "flutter build: build given back: stalled: no output and no CPU use for 5m0s")
	})
	goodAddr, goodCalls := countingWorker(t, completed)
	addFlutterWorker(t, s, "stuck", stuckAddr)
	addFlutterWorker(t, s, "good", goodAddr)
	bookOthers(t, s, "good")

	resp, err := client.Build(context.Background(), newFlutterBuildRequest("stall-1", "cafe0a"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_COMPLETED || *stuckCalls != 1 || *goodCalls != 1 {
		t.Fatalf("status=%v stuck=%d good=%d, want the build re-run on the good worker", resp.Status, *stuckCalls, *goodCalls)
	}
	stuck, _ := s.registry.Get("stuck")
	if stuck.State == registry.WorkerStateUnhealthy {
		t.Fatal("a worker that gave a build back was marked unhealthy")
	}
	if s.circuitManager.IsOpen("stuck") {
		t.Fatal("a give-back opened the worker's circuit")
	}
	if !s.slowness.IsSlow("stuck") {
		t.Fatal("a worker whose build stalled was not marked slow")
	}
}
