package server

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/ownerguard"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

func busyGuard(t *testing.T) *ownerguard.Guard {
	t.Helper()
	g := ownerguard.New(ownerguard.Config{Limit: 80, YieldAfter: time.Minute})
	g.Observe(99)
	if !g.Busy() {
		t.Fatal("guard not busy at 99%")
	}
	return g
}

func TestCompile_RefusedWhileOwnerBusy(t *testing.T) {
	s := New(Config{Port: 0, MaxConcurrent: 4, DefaultTimeout: 5 * time.Second, OwnerGuard: busyGuard(t)})
	_, err := s.Compile(context.Background(), &pb.CompileRequest{TaskId: "t1", Compiler: "gcc", PreprocessedSource: []byte("int x;")})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("Compile error = %v, want ResourceExhausted so the coordinator tries another worker", err)
	}
}

func TestBuild_GivenBackWhileOwnerBusy(t *testing.T) {
	s := New(Config{Port: 0, MaxConcurrent: 4, DefaultTimeout: 5 * time.Second, OwnerGuard: busyGuard(t)})
	_, err := s.Build(context.Background(), &pb.BuildRequest{
		TaskId:    "b1",
		BuildType: pb.BuildType_BUILD_TYPE_FLUTTER,
		Config:    &pb.BuildRequest_FlutterConfig{FlutterConfig: &pb.FlutterConfig{BuildMode: "release"}},
	})
	if giveback.ReasonOf(err) != giveback.ReasonOwnerBusy {
		t.Fatalf("Build error = %v, want an owner-busy give-back", err)
	}
}

func TestRunBuild_RejectsBusyWorkerBeforeSync(t *testing.T) {
	w := newProjectWorker(t, Config{OwnerGuard: busyGuard(t)})
	req := &pb.BuildRequest{TaskId: "busy", CustomBuilder: "concat"}
	_, err := w.run(t, req, map[string]string{"src/a.txt": "abc"}, "", func(string) []byte {
		t.Fatal("busy worker requested project data")
		return nil
	})
	if giveback.ReasonOf(err) != giveback.ReasonOwnerBusy {
		t.Fatalf("RunBuild error = %v, want an owner-busy give-back", err)
	}
	_, err = w.client.Build(t.Context(), req)
	if giveback.ReasonOf(err) != giveback.ReasonOwnerBusy {
		t.Fatalf("custom Build error = %v, want an owner-busy give-back", err)
	}
}

func TestBuildWatch(t *testing.T) {
	plain := New(Config{Port: 0, MaxConcurrent: 1, BuildStallTimeout: time.Minute})
	if w := plain.buildWatch(); w.StallAfter != time.Minute || w.Yield != nil {
		t.Fatalf("watch without a guard = %+v", w)
	}
	guarded := New(Config{Port: 0, MaxConcurrent: 1, OwnerGuard: busyGuard(t)})
	if guarded.buildWatch().Yield == nil {
		t.Fatal("a guarded worker's builds cannot yield")
	}
}

func TestGivebackReason(t *testing.T) {
	if got := givebackReason(progress.ErrStalled); got != giveback.ReasonStalled {
		t.Errorf("stalled -> %q", got)
	}
	if got := givebackReason(ownerguard.ErrOwnerBusy); got != giveback.ReasonOwnerBusy {
		t.Errorf("owner busy -> %q", got)
	}
}
