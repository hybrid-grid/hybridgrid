package server

import (
	"context"
	"fmt"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
)

func taskContextFor(i int) scheduler.TaskContext {
	return scheduler.TaskContext{TaskID: fmt.Sprintf("task-%d", i), SourceSizeBytes: 100, SourceFilename: "a.c", Compiler: "gcc"}
}

// TestDispatch_ExcludedWorkerNeverSelected covers every built-in scheduler:
// a worker on the request's exclusion list is never picked, and when every
// match is excluded the dispatch reports no worker instead of returning one.
func TestDispatch_ExcludedWorkerNeverSelected(t *testing.T) {
	types := []string{
		"simple", "leastloaded", "p2c", "epsilon-greedy", "linucb",
		"hybrid-linucb", "hybrid-linucb-d", "heft", "sed", "ewma",
		"p90", "sed-p90", "icecc-fastest",
	}
	for _, typ := range types {
		t.Run(typ, func(t *testing.T) {
			s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second, SchedulerType: typ})
			defer s.Stop()
			registerWorker(t, s, "bad", "127.0.0.1:1", 8)
			registerWorker(t, s, "good", "127.0.0.1:2", 8)

			for i := 0; i < 40; i++ {
				res := s.dispatchExcluding(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "",
					taskContextFor(i), []string{"bad"})
				if res.err != nil {
					t.Fatalf("dispatch %d: %v", i, res.err)
				}
				if res.worker.ID != "good" {
					t.Fatalf("dispatch %d picked %q, want good", i, res.worker.ID)
				}
				if err := s.registry.DecrementTasks("good", true, time.Millisecond); err != nil {
					t.Fatal(err)
				}
			}

			res := s.dispatchExcluding(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "",
				taskContextFor(99), []string{"bad", "good"})
			if res.err == nil {
				t.Fatalf("dispatch with every worker excluded returned %q", res.worker.ID)
			}
			bad, _ := s.registry.Get("bad")
			good, _ := s.registry.Get("good")
			if bad.ActiveTasks != 0 || good.ActiveTasks != 0 {
				t.Errorf("failed dispatch booked a slot: bad=%d good=%d", bad.ActiveTasks, good.ActiveTasks)
			}
			// The exclusion is per request, not sticky.
			res = s.dispatchExcluding(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "", taskContextFor(100), nil)
			if res.err != nil {
				t.Fatalf("dispatch without exclusion: %v", res.err)
			}
		})
	}
}

func TestIsWorkerFailure(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"nil", live, nil, false},
		{"unavailable", live, status.Error(codes.Unavailable, "x"), true},
		{"internal", live, status.Error(codes.Internal, "x"), true},
		{"unknown", live, status.Error(codes.Unknown, "x"), true},
		{"failed precondition", live, status.Error(codes.FailedPrecondition, "compiler not found"), true},
		{"dial failure", live, fmt.Errorf("%w: refused", errWorkerDial), true},
		{"capacity rejection", live, status.Error(codes.ResourceExhausted, "full"), false},
		{"invalid argument", live, status.Error(codes.InvalidArgument, "x"), false},
		{"request timeout", live, status.Error(codes.DeadlineExceeded, "x"), false},
		{"canceled", live, status.Error(codes.Canceled, "x"), false},
		{"client gone", cancelled, status.Error(codes.Unavailable, "x"), false},
		{"dial cut short by client", cancelled, fmt.Errorf("%w: ctx", errWorkerDial), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isWorkerFailure(tt.ctx, tt.err); got != tt.want {
				t.Errorf("isWorkerFailure = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCompile_RepeatedWorkerFailuresOpenCircuit: infrastructure failures
// feed the worker's circuit breaker, so after a few requests the broken
// worker is skipped by the scheduler instead of eating each first attempt.
// P2C is used because it consults circuit state; the leastloaded, simple and
// p90 schedulers deliberately do not (see scheduler.LeastLoadedScheduler).
func TestCompile_RepeatedWorkerFailuresOpenCircuit(t *testing.T) {
	s, client, _ := failoverServerWith(t, "p2c")

	bad := unavailableWorker(t)
	good := startFailoverWorker(t, nil)
	registerWorker(t, s, "bad", bad.addr, 64)
	registerWorker(t, s, "good", good.addr, 64)
	// "bad" always looks idler than "good", so it is the first choice
	// until its circuit opens.
	if err := s.registry.IncrementTasks("good"); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 6; i++ {
		resp, err := client.Compile(context.Background(), compileRequest(fmt.Sprintf("task-circuit-%d", i)))
		if err != nil || resp.Status != pb.TaskStatus_STATUS_COMPLETED {
			t.Fatalf("compile %d: resp=%v err=%v, want success via failover", i, resp, err)
		}
	}
	if !s.circuitManager.IsOpen("bad") {
		t.Fatalf("circuit for bad worker is %v, want open", s.circuitManager.GetState("bad"))
	}
	if got := bad.calls.Load(); got != 3 {
		t.Errorf("bad worker calls = %d, want 3 (circuit opens after 3 failures, then it is skipped)", got)
	}
}
