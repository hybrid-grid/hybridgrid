package server

import (
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
)

func TestRuntimeSettings_LivePolicyAndScheduler(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := DefaultConfig()
	s := New(cfg)
	stop := sync.OnceFunc(s.Stop)
	defer stop()
	if err := s.EnableLearnerPersistence(db, cfg.SchedulerType); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableRuntimeSettings(db); err != nil {
		t.Fatal(err)
	}

	addExperimentWorker(t, s, "worker", "worker:50051", "linux", 4000, 4)
	if _, err := s.SetRuntimeSettings("linucb", &pb.WorkerUsagePolicy{LimitPercent: 80, ResumePercent: 65, YieldAfterSeconds: 120}); err != nil {
		t.Fatal(err)
	}
	task := scheduler.TaskContext{TaskID: "before-switch"}
	dispatch := s.dispatchWithMetadata(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "linux", task)
	if dispatch.err != nil || dispatch.selection.name != "linucb" {
		t.Fatalf("dispatch = %+v, want linucb", dispatch)
	}
	if _, err := s.SetRuntimeSettings("p2c", &pb.WorkerUsagePolicy{LimitPercent: 80, ResumePercent: 65, YieldAfterSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	s.recordSchedulerReward(&compileRun{worker: dispatch.worker, taskCtx: task, selection: dispatch.selection}, true)
	if *dispatch.selection.updates != 1 || *s.activeScheduler().updates != 0 {
		t.Fatal("outcome did not go to the scheduler that made the dispatch")
	}
	if err := s.registry.DecrementTasks(dispatch.worker.ID, true, time.Second); err != nil {
		t.Fatal(err)
	}
	next := s.dispatchWithMetadata(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "linux", scheduler.TaskContext{TaskID: "after-switch"})
	if next.err != nil || next.selection.name != "p2c" {
		t.Fatalf("dispatch = %+v, want p2c", next)
	}
	if _, err := s.SetRuntimeSettings("simple", &pb.WorkerUsagePolicy{LimitPercent: 50, ResumePercent: 65}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid settings error = %v", err)
	}
	req := &pb.HeartbeatRequest{WorkerId: "worker"}
	hb, err := s.Heartbeat(t.Context(), req)
	if err != nil || hb.GetUsagePolicy().GetYieldAfterSeconds() != 60 {
		t.Fatalf("heartbeat = %v, %v, want live 60s policy", hb, err)
	}

	stop()
	restored := New(cfg)
	defer restored.Stop()
	if err := restored.EnableLearnerPersistence(db, cfg.SchedulerType); err != nil {
		t.Fatal(err)
	}
	if err := restored.EnableRuntimeSettings(db); err != nil {
		t.Fatal(err)
	}
	settings := restored.RuntimeSettings()
	if settings.GetScheduler() != "p2c" || settings.GetUsagePolicy().GetLimitPercent() != 80 || !settings.GetPersistent() {
		t.Fatalf("restored = %v", settings)
	}
	if _, err := restored.SetRuntimeSettings("linucb", nil); err != nil {
		t.Fatal(err)
	}
	if restored.RuntimeSettings().GetUsagePolicy() != nil || *restored.activeScheduler().updates != 1 {
		t.Fatal("local policy or saved learner state was not restored")
	}
}
