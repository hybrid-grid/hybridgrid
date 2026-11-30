package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/workerfailure"
	"github.com/h3nr1-d14z/hybridgrid/internal/toolchain"
)

var (
	gcc16 = toolchain.Identity{Family: toolchain.FamilyGCC, Version: "16.2.0", Target: "x86_64-w64-mingw32"}
	gcc13 = toolchain.Identity{Family: toolchain.FamilyGCC, Version: "13.2.0", Target: "x86_64-w64-mingw32"}
)

// registerToolchainWorker registers a worker that advertises the given gcc
// identity (none: an old worker that reports no versions).
func registerToolchainWorker(t *testing.T, s *Server, id, addr, goos string, maxParallel int32, gcc *toolchain.Identity) {
	t.Helper()
	cpp := &pb.CppCapability{Compilers: []string{"gcc"}}
	if gcc != nil {
		ident := *gcc
		ident.Name = "gcc"
		cpp.CompilerIdentities = []*pb.CompilerIdentity{ident.ToProto()}
	}
	if err := s.registry.Add(&registry.WorkerInfo{
		ID:      id,
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Os:         goos,
			Cpp:        cpp,
		},
		MaxParallel: maxParallel,
	}); err != nil {
		t.Fatalf("add worker %s: %v", id, err)
	}
}

func toolchainRequest(task string, client *toolchain.Identity) *pb.CompileRequest {
	req := &pb.CompileRequest{
		TaskId:             task,
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "gcc",
		ClientOs:           "windows",
	}
	if client != nil {
		req.CompilerIdentity = client.ToProto()
	}
	return req
}

func selectFor(s *Server, req *pb.CompileRequest) dispatchResult {
	st := newCompileRun(context.Background(), req, sizesOf(req), "", time.Now())
	return s.dispatchCompile(pb.BuildType_BUILD_TYPE_CPP, req.TargetArch, st.clientOSFilter, st.taskCtx, st.selectionFilter())
}

var allSchedulers = []string{
	"simple", "leastloaded", "p2c", "epsilon-greedy", "linucb",
	"hybrid-linucb", "hybrid-linucb-d", "heft", "sed", "ewma",
	"p90", "sed-p90", "icecc-fastest",
}

// A worker whose compiler does not match the client's is never selected while
// a matching one exists, whichever scheduler is configured.
func TestDispatch_ToolchainMismatchedWorkerNeverSelected(t *testing.T) {
	for _, typ := range allSchedulers {
		t.Run(typ, func(t *testing.T) {
			s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second, SchedulerType: typ})
			defer s.Stop()
			registerToolchainWorker(t, s, "old", "127.0.0.1:1", "windows", 8, &gcc13)
			registerToolchainWorker(t, s, "new", "127.0.0.1:2", "windows", 8, &gcc16)

			for i := 0; i < 40; i++ {
				res := selectFor(s, toolchainRequest("task", &gcc16))
				if res.err != nil {
					t.Fatalf("dispatch %d: %v", i, res.err)
				}
				if res.worker.ID != "new" {
					t.Fatalf("dispatch %d picked %q, want new (gcc 16)", i, res.worker.ID)
				}
				if err := s.registry.DecrementTasks("new", true, time.Millisecond); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// Without an identity (old client) every worker stays eligible, exactly as
// before the toolchain filter existed.
func TestDispatch_OldClientWithoutIdentityUsesEveryWorker(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second, SchedulerType: "leastloaded"})
	defer s.Stop()
	registerToolchainWorker(t, s, "old", "127.0.0.1:1", "windows", 64, &gcc13)
	registerToolchainWorker(t, s, "new", "127.0.0.1:2", "windows", 64, &gcc16)
	registerToolchainWorker(t, s, "legacy", "127.0.0.1:3", "windows", 64, nil)

	picked := map[string]int{}
	for i := 0; i < 30; i++ { // slots are never released: least-loaded rotates
		res := selectFor(s, toolchainRequest("task", nil))
		if res.err != nil {
			t.Fatalf("dispatch %d: %v", i, res.err)
		}
		picked[res.worker.ID]++
	}
	if picked["old"] == 0 || picked["new"] == 0 || picked["legacy"] == 0 {
		t.Errorf("picked %v, want every worker used when the client sends no identity", picked)
	}
}

// A worker that advertises no compiler versions (an older hg-worker) is
// eligible for any client, while a version-reporting mismatch is not.
func TestDispatch_OldWorkerWithoutVersionsStaysEligible(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second, SchedulerType: "leastloaded"})
	defer s.Stop()
	registerToolchainWorker(t, s, "old", "127.0.0.1:1", "windows", 64, &gcc13)
	registerToolchainWorker(t, s, "legacy", "127.0.0.1:3", "windows", 64, nil)

	picked := map[string]int{}
	for i := 0; i < 20; i++ {
		res := selectFor(s, toolchainRequest("task", &gcc16))
		if res.err != nil {
			t.Fatalf("dispatch %d: %v", i, res.err)
		}
		picked[res.worker.ID]++
	}
	if picked["old"] != 0 || picked["legacy"] != 20 {
		t.Errorf("picked %v, want only the version-less legacy worker for a gcc 16 client", picked)
	}
}

func TestWorkerToolchainOK(t *testing.T) {
	worker := func(goos string, gcc *toolchain.Identity) *registry.WorkerInfo {
		caps := &pb.WorkerCapabilities{Os: goos, Cpp: &pb.CppCapability{Compilers: []string{"gcc"}}}
		if gcc != nil {
			id := *gcc
			id.Name = "gcc"
			caps.Cpp.CompilerIdentities = []*pb.CompilerIdentity{id.ToProto()}
		}
		return &registry.WorkerInfo{ID: "w", Capabilities: caps}
	}
	clang17 := toolchain.Identity{Family: toolchain.FamilyClang, Version: "17.0.6", Target: "x86_64-w64-mingw32"}

	tests := []struct {
		name     string
		w        *registry.WorkerInfo
		clientOS string
		client   toolchain.Identity
		compiler string
		want     bool
	}{
		{"match", worker("windows", &gcc16), "windows", gcc16, "gcc", true},
		{"major mismatch", worker("windows", &gcc13), "windows", gcc16, "gcc", false},
		{"family mismatch", worker("windows", &gcc16), "windows", clang17, "gcc", false},
		{"no client identity", worker("windows", &gcc13), "windows", toolchain.Identity{}, "gcc", true},
		{"worker without versions", worker("windows", nil), "windows", gcc16, "gcc", true},
		{"other compiler not advertised", worker("windows", &gcc13), "windows", gcc16, "clang", true},
		{"client on another OS (docker path)", worker("linux", &gcc13), "windows", gcc16, "gcc", true},
		{"worker without capabilities", &registry.WorkerInfo{ID: "w"}, "windows", gcc16, "gcc", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, why := workerToolchainOK(tt.w, tt.clientOS, tt.client, tt.compiler); got != tt.want {
				t.Errorf("workerToolchainOK = %v (%s), want %v", got, why, tt.want)
			}
		})
	}
}

// No worker matches: the request fails fast (no dispatch-queue wait) with the
// worker-failure marker and a message naming both sides, so the client
// compiles locally.
func TestCompile_NoToolchainMatchFailsFastForLocalFallback(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{
		Port:                 0,
		HeartbeatTTL:         30 * time.Second,
		RequestTimeout:       30 * time.Second,
		DispatchQueueTimeout: 30 * time.Second, // must not be waited out
	})
	defer cleanup()
	a := startFailoverWorker(t, nil)
	b := startFailoverWorker(t, nil)
	registerToolchainWorker(t, s, "worker-A", a.addr, "windows", 4, &gcc13)
	registerToolchainWorker(t, s, "worker-B", b.addr, "windows", 4, &toolchain.Identity{Family: toolchain.FamilyClang, Version: "17.0.6", Target: "x86_64-w64-mingw32"})

	before := readTaskCounters(s)
	start := time.Now()
	_, err := client.Compile(context.Background(), toolchainRequest("task-mismatch", &gcc16))
	if err == nil {
		t.Fatal("Compile succeeded, want an Unavailable error")
	}
	if status.Code(err) != codes.Unavailable || !workerfailure.Is(err) {
		t.Fatalf("err = %v, want Unavailable carrying the worker-failure marker", err)
	}
	for _, want := range []string{"gcc 16", "x86_64-w64-mingw32", "16.2.0", "worker-A", "gcc 13.2.0", "worker-B", "clang 17.0.6"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not mention %q", err.Error(), want)
		}
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %v, want fail-fast", took)
	}
	if a.calls.Load()+b.calls.Load() != 0 {
		t.Error("a worker was called")
	}
	assertFailureCounted(t, s, before)
	assertSlotsZero(t, s, "worker-A", "worker-B")
}

// Raw-source (cross-compile) requests carry no preprocessed headers and are
// not filtered by toolchain, even if a client attached an identity.
func TestCompile_RawSourceModeIsNotToolchainFiltered(t *testing.T) {
	s, client, _ := failoverServer(t)
	a := startFailoverWorker(t, nil)
	registerToolchainWorker(t, s, "worker-old", a.addr, "windows", 4, &gcc13)

	req := toolchainRequest("task-raw", &gcc16)
	req.PreprocessedSource = nil
	req.RawSource = []byte("int main() {}")
	req.SourceFilename = "main.c"
	resp, err := client.Compile(context.Background(), req)
	if err != nil || resp.Status != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("resp=%v err=%v, want raw-source compile on the gcc 13 worker", resp, err)
	}
}

// An old client (no identity) compiles on any worker, mismatched or not.
func TestCompile_OldClientWithoutIdentityIsNotFiltered(t *testing.T) {
	s, client, _ := failoverServer(t)
	a := startFailoverWorker(t, nil)
	registerToolchainWorker(t, s, "worker-old", a.addr, "windows", 4, &gcc13)

	resp, err := client.Compile(context.Background(), toolchainRequest("task-old-client", nil))
	if err != nil || resp.Status != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("resp=%v err=%v, want success", resp, err)
	}
}

// A matching worker is used even when a mismatched one is idler.
func TestCompile_MatchingWorkerChosenOverIdlerMismatch(t *testing.T) {
	s, client, _ := failoverServer(t)
	old := startFailoverWorker(t, nil)
	good := startFailoverWorker(t, nil)
	registerToolchainWorker(t, s, "worker-old", old.addr, "windows", 8, &gcc13)
	registerToolchainWorker(t, s, "worker-new", good.addr, "windows", 8, &gcc16)
	preferIdle(t, s, "worker-new")
	defer func() { _ = s.registry.DecrementTasks("worker-new", true, 0) }()

	resp, err := client.Compile(context.Background(), toolchainRequest("task-pick", &gcc16))
	if err != nil || resp.Status != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	if old.calls.Load() != 0 || good.calls.Load() != 1 {
		t.Errorf("calls old/new = %d/%d, want 0/1", old.calls.Load(), good.calls.Load())
	}
}

// The compile-error retry and the failover both honour the toolchain filter.
func TestCompile_RetryAndFailoverSkipMismatchedWorkers(t *testing.T) {
	t.Run("compile error retry", func(t *testing.T) {
		s, client, _ := failoverServer(t)
		bad := failingWorker(t, "boom")
		old := startFailoverWorker(t, nil)
		registerToolchainWorker(t, s, "worker-new", bad.addr, "windows", 8, &gcc16)
		registerToolchainWorker(t, s, "worker-old", old.addr, "windows", 8, &gcc13)
		preferIdle(t, s, "worker-old")

		resp, err := client.Compile(context.Background(), toolchainRequest("task-retry-skip", &gcc16))
		if err != nil || resp.Status != pb.TaskStatus_STATUS_FAILED || resp.Stderr != "boom" {
			t.Fatalf("resp=%v err=%v, want the gcc 16 worker's failure", resp, err)
		}
		if old.calls.Load() != 0 {
			t.Errorf("mismatched worker got %d calls, want 0", old.calls.Load())
		}
	})
	t.Run("infrastructure failover", func(t *testing.T) {
		s, client, _ := failoverServer(t)
		down := unavailableWorker(t)
		old := startFailoverWorker(t, nil)
		registerToolchainWorker(t, s, "worker-new", down.addr, "windows", 8, &gcc16)
		registerToolchainWorker(t, s, "worker-old", old.addr, "windows", 8, &gcc13)
		preferIdle(t, s, "worker-old")

		_, err := client.Compile(context.Background(), toolchainRequest("task-failover-skip", &gcc16))
		if status.Code(err) != codes.Unavailable {
			t.Fatalf("err = %v, want Unavailable (the only matching worker failed)", err)
		}
		if old.calls.Load() != 0 {
			t.Errorf("mismatched worker got %d calls, want 0", old.calls.Load())
		}
	})
}
