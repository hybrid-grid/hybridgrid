package server

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
)

// TestDispatch_AvoidsSlowWorker checks every kind of scheduler skips a slow
// worker while another can take the task, and still uses it when it is the
// only one left.
func TestDispatch_AvoidsSlowWorker(t *testing.T) {
	buildType, arch := pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64
	for _, sched := range []string{"leastloaded", "simple", "p2c", "sed", "hybrid-linucb", "heft"} {
		t.Run(sched, func(t *testing.T) {
			s := New(Config{HeartbeatTTL: time.Minute, SchedulerType: sched, SlowRatio: 3, WarmStartTasks: 5})
			defer s.Stop()
			// The slow worker is the stronger one and sorts first, so
			// every scheduler would otherwise pick it.
			addExperimentWorker(t, s, "a-slow", "slow:50051", "linux", 16000, 4)
			addExperimentWorker(t, s, "b-fast", "fast:50051", "linux", 2000, 4)
			s.slowness.MarkSlow("a-slow")

			for i := 0; i < 20; i++ {
				got := s.dispatchWithMetadata(buildType, arch, "linux", scheduler.TaskContext{TaskID: "t"})
				if got.err != nil {
					t.Fatalf("dispatch %d: %v", i, got.err)
				}
				if got.worker.ID == "a-slow" {
					t.Fatalf("dispatch %d picked the slow worker", i)
				}
				s.registry.DecrementTasks(got.worker.ID, true, time.Second)
			}

			// The fast worker is full: the slow one is better than nothing.
			for i := 0; i < 4; i++ {
				if err := s.registry.IncrementTasks("b-fast"); err != nil {
					t.Fatal(err)
				}
			}
			got := s.dispatchWithMetadata(buildType, arch, "linux", scheduler.TaskContext{TaskID: "t"})
			if got.err != nil || got.worker.ID != "a-slow" {
				t.Fatalf("with the fast worker full: worker=%v err=%v, want a-slow", got.worker, got.err)
			}
		})
	}
}

func TestSelectByFilter_AvoidsSlowWorker(t *testing.T) {
	s := New(Config{HeartbeatTTL: time.Minute, SlowRatio: 3})
	defer s.Stop()
	addExperimentWorker(t, s, "a-slow", "slow:50051", "linux", 8000, 2)
	addExperimentWorker(t, s, "b-fast", "fast:50051", "linux", 8000, 2)
	s.slowness.MarkSlow("a-slow")
	any := func(*registry.WorkerInfo) bool { return true }

	w, err := s.selectByFilter(any, "flutter")
	if err != nil || w.ID != "b-fast" {
		t.Fatalf("selectByFilter = %v, %v; want b-fast", w, err)
	}
	onlySlow := func(w *registry.WorkerInfo) bool { return w.ID == "a-slow" }
	w, err = s.selectByFilter(onlySlow, "flutter")
	if err != nil || w.ID != "a-slow" {
		t.Fatalf("only the slow worker matches: %v, %v; want a-slow", w, err)
	}
}

func TestObserveCompile_DetectsSlowdown(t *testing.T) {
	s := New(Config{HeartbeatTTL: time.Minute, SlowRatio: 3})
	defer s.Stop()
	run := func(id string, ms int64) *compileRun {
		return &compileRun{
			worker: &registry.WorkerInfo{ID: id},
			sizes:  sourceSizes{preprocessed: 200_000},
			resp:   &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, CompilationTimeMs: ms},
		}
	}
	for i := 0; i < 20; i++ {
		s.observeCompile(run("w1", 1000))
		s.observeCompile(run("w2", 1000))
	}
	// A compile error is not a speed sample.
	failed := run("w1", 60_000)
	failed.resp.Status = pb.TaskStatus_STATUS_FAILED
	s.observeCompile(failed)
	if s.slowness.IsSlow("w1") {
		t.Fatal("a slow compile error marked the worker slow")
	}
	for i := 0; i < 3; i++ {
		s.observeCompile(run("w1", 6000))
	}
	if !s.slowness.IsSlow("w1") {
		t.Fatalf("w1 not slow after 6x slower compiles, factor %v", s.slowness.Factor("w1"))
	}
	if got := s.slowWorkerIDs(); len(got) != 1 || got[0] != "w1" {
		t.Fatalf("slowWorkerIDs = %v, want [w1]", got)
	}
}

func TestObserveCompile_Abandoned(t *testing.T) {
	s := New(Config{HeartbeatTTL: time.Minute, SlowRatio: 3})
	defer s.Stop()
	for i := 0; i < 20; i++ {
		s.observeCompile(&compileRun{
			worker: &registry.WorkerInfo{ID: "w1"},
			sizes:  sourceSizes{preprocessed: 200_000},
			resp:   &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, CompilationTimeMs: 1000},
		})
	}
	timedOut := &compileRun{
		worker:     &registry.WorkerInfo{ID: "w1"},
		sizes:      sourceSizes{preprocessed: 200_000},
		err:        status.Error(codes.DeadlineExceeded, "deadline exceeded"),
		dispatchTS: time.Now().Add(-2 * time.Minute),
	}
	s.observeCompile(timedOut)
	if !s.slowness.IsSlow("w1") {
		t.Fatal("a compile abandoned after 2 minutes did not mark the worker slow")
	}
}

func TestObserveBuildTimeout(t *testing.T) {
	s := New(Config{HeartbeatTTL: time.Minute, SlowRatio: 3})
	defer s.Stop()
	s.observeBuildTimeout("cancelled", status.Error(codes.Canceled, "client gone"))
	s.observeBuildTimeout("failed", status.Error(codes.Internal, "gradle failed"))
	s.observeBuildTimeout("ok", nil)
	s.observeBuildTimeout("timed-out", context.DeadlineExceeded)
	s.observeBuildTimeout("timed-out-rpc", status.Error(codes.DeadlineExceeded, "deadline"))
	got := s.slowWorkerIDs()
	if len(got) != 2 || got[0] != "timed-out" || got[1] != "timed-out-rpc" {
		t.Fatalf("slow workers = %v, want only the timed-out ones", got)
	}
}

func TestSlowDetectionDisabled(t *testing.T) {
	s := New(Config{HeartbeatTTL: time.Minute, SlowRatio: 0})
	defer s.Stop()
	if s.slowness != nil {
		t.Fatal("SlowRatio 0 built a tracker")
	}
	s.observeBuildTimeout("w", context.DeadlineExceeded)
	s.observeCompile(&compileRun{worker: &registry.WorkerInfo{ID: "w"}, err: context.DeadlineExceeded, dispatchTS: time.Now().Add(-time.Hour)})
	if got := s.slowWorkerIDs(); got != nil {
		t.Fatalf("slowWorkerIDs = %v with detection off", got)
	}
	addExperimentWorker(t, s, "w", "w:50051", "linux", 1000, 2)
	if got := s.dispatchWithMetadata(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "linux", scheduler.TaskContext{}); got.err != nil {
		t.Fatalf("dispatch with detection off: %v", got.err)
	}
}
