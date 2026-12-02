package server

import (
	"context"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
)

func TestReportUsage_OwnerBusyWorkerIsAvoided(t *testing.T) {
	buildType, arch := pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64
	for _, sched := range []string{"leastloaded", "p2c", "hybrid-linucb"} {
		t.Run(sched, func(t *testing.T) {
			s := New(Config{HeartbeatTTL: time.Minute, SchedulerType: sched, WarmStartTasks: 5})
			defer s.Stop()
			addExperimentWorker(t, s, "a-busy", "busy:50051", "linux", 16000, 4)
			addExperimentWorker(t, s, "b-free", "free:50051", "linux", 2000, 4)
			if _, err := s.ReportUsage(context.Background(), &pb.WorkerUsageReport{
				WorkerId: "a-busy", CpuPercent: 97, ForeignCpuPercent: 91, OwnerBusy: true,
			}); err != nil {
				t.Fatal(err)
			}
			if w, _ := s.registry.Get("a-busy"); w.ForeignCPUPercent != 91 || !w.OwnerBusy {
				t.Fatalf("registry: foreign=%v busy=%v", w.ForeignCPUPercent, w.OwnerBusy)
			}
			for i := 0; i < 20; i++ {
				got := s.dispatchWithMetadata(buildType, arch, "linux", scheduler.TaskContext{TaskID: "t"})
				if got.err != nil || got.worker.ID == "a-busy" {
					t.Fatalf("dispatch %d: worker=%v err=%v, want b-free", i, got.worker, got.err)
				}
				s.registry.DecrementTasks(got.worker.ID, true, time.Second)
			}
			// The owner is done: the worker takes work again.
			if _, err := s.ReportUsage(context.Background(), &pb.WorkerUsageReport{WorkerId: "a-busy", ForeignCpuPercent: 10}); err != nil {
				t.Fatal(err)
			}
			if got := s.slowWorkerIDs(); len(got) != 0 {
				t.Fatalf("avoided after the owner left: %v", got)
			}
		})
	}
}

func TestOwnerBusy_StaleReportExpires(t *testing.T) {
	s := New(Config{HeartbeatTTL: time.Minute})
	defer s.Stop()
	addExperimentWorker(t, s, "w", "w:50051", "linux", 4000, 4)
	s.recordOwnerUsage("w", 95, true, time.Now().Add(-registry.WorkerUsageFreshness-time.Second))
	if got := s.ownerBusyIDs(); len(got) != 0 {
		t.Fatalf("a stale owner-busy report still avoids the worker: %v", got)
	}
	s.recordOwnerUsage("w", 95, true, time.Now())
	if got := s.ownerBusyIDs(); len(got) != 1 {
		t.Fatalf("ownerBusyIDs = %v, want [w]", got)
	}
}

func TestReportUsage_SanitizesForeignCPU(t *testing.T) {
	s := New(Config{HeartbeatTTL: time.Minute})
	defer s.Stop()
	addExperimentWorker(t, s, "w", "w:50051", "linux", 4000, 4)
	for _, tt := range []struct{ in, want float64 }{{-5, 0}, {250, 100}, {42, 42}} {
		if _, err := s.ReportUsage(context.Background(), &pb.WorkerUsageReport{WorkerId: "w", ForeignCpuPercent: tt.in}); err != nil {
			t.Fatal(err)
		}
		if w, _ := s.registry.Get("w"); w.ForeignCPUPercent != tt.want {
			t.Errorf("foreign %v stored as %v, want %v", tt.in, w.ForeignCPUPercent, tt.want)
		}
	}
}

// TestBuild_OwnerBusyGiveBack: a build handed back because the owner needs
// the machine is re-run elsewhere, and the worker is avoided without being
// marked slow or unhealthy.
func TestBuild_OwnerBusyGiveBack(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, SlowRatio: 3})
	defer cleanup()
	busyAddr, busyCalls := countingWorker(t, func() (*pb.BuildResponse, error) {
		return nil, giveback.New(giveback.ReasonOwnerBusy, "the machine's owner needs it")
	})
	goodAddr, goodCalls := countingWorker(t, completed)
	addFlutterWorker(t, s, "busy", busyAddr)
	addFlutterWorker(t, s, "good", goodAddr)
	bookOthers(t, s, "good")

	resp, err := client.Build(context.Background(), newFlutterBuildRequest("owner-1", "cafe0b"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_COMPLETED || *busyCalls != 1 || *goodCalls != 1 {
		t.Fatalf("status=%v busy=%d good=%d, want the build re-run on the good worker", resp.Status, *busyCalls, *goodCalls)
	}
	if got := s.ownerBusyIDs(); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("ownerBusyIDs = %v, want [busy]", got)
	}
	if s.slowness.IsSlow("busy") {
		t.Fatal("an owner-busy give-back marked the worker slow")
	}
}
