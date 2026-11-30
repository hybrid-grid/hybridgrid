package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

func compileErrorResponse(stderr string) *pb.CompileResponse {
	return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_FAILED, ExitCode: 1, Stderr: stderr}
}

// failingWorker is a fake worker whose compiles always fail with stderr.
func failingWorker(t *testing.T, stderr string) *failoverWorker {
	return startFailoverWorker(t, func(context.Context, int32) (*pb.CompileResponse, error) {
		return compileErrorResponse(stderr), nil
	})
}

// preferIdle makes the least-loaded scheduler try id first by leaving it idle
// while every other worker holds one booked slot (they have spare capacity).
func preferIdle(t *testing.T, s *Server, others ...string) {
	t.Helper()
	for _, o := range others {
		if err := s.registry.IncrementTasks(o); err != nil {
			t.Fatalf("book %s: %v", o, err)
		}
	}
}

func verdictsFor(s *Server, id string) int {
	s.quarantine.mu.Lock()
	defer s.quarantine.mu.Unlock()
	return len(s.quarantine.verdicts[id])
}

// A fails the compile, B completes it: the request succeeds, A is charged a
// verdict (quarantine count and circuit breaker), B is not.
func TestCompile_CompileErrorRetriedOnOtherWorker(t *testing.T) {
	s, client, notifier := failoverServer(t)

	a := failingWorker(t, "stddef.h:466:22: error: 'nullptr' undeclared here")
	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-a", a.addr, 8)
	registerWorker(t, s, "worker-b", b.addr, 8)
	preferIdle(t, s, "worker-b")

	before := readTaskCounters(s)
	resp, err := client.Compile(context.Background(), compileRequest("task-retry-ok"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("status = %v (%q), want COMPLETED by the retry on worker B", resp.Status, resp.Stderr)
	}
	if a.calls.Load() != 1 || b.calls.Load() != 1 {
		t.Errorf("calls A/B = %d/%d, want 1/1", a.calls.Load(), b.calls.Load())
	}

	after := readTaskCounters(s)
	if after.total-before.total != 1 || after.success-before.success != 1 || after.failed-before.failed != 0 {
		t.Errorf("counters delta total/success/failed = %d/%d/%d, want 1/1/0",
			after.total-before.total, after.success-before.success, after.failed-before.failed)
	}
	if got := verdictsFor(s, "worker-a"); got != 1 {
		t.Errorf("verdicts against A = %d, want 1", got)
	}
	if got := verdictsFor(s, "worker-b"); got != 0 {
		t.Errorf("verdicts against B = %d, want 0", got)
	}
	wa, _ := s.registry.Get("worker-a")
	wb, _ := s.registry.Get("worker-b")
	if wa.FailedTasks != 1 || wb.FailedTasks != 0 || wb.SuccessfulTasks != 1 {
		t.Errorf("A failed=%d, B failed=%d successful=%d; want 1, 0, 1", wa.FailedTasks, wb.FailedTasks, wb.SuccessfulTasks)
	}

	started, completed := notifier.snapshot()
	if len(completed) != 1 || completed[0].Status != "completed" || completed[0].WorkerID != "worker-b" {
		t.Errorf("completed events = %+v, want exactly one, completed on worker-b", completed)
	}
	if len(started) != 2 {
		t.Errorf("started events = %d, want 2 (one per attempt)", len(started))
	}
	_ = s.registry.DecrementTasks("worker-b", true, 0) // the slot preferIdle booked
	assertSlotsZero(t, s, "worker-a", "worker-b")
}

// Both workers fail: the source is at fault. The FIRST worker's diagnostics
// are returned, nothing is charged, and there is no third attempt.
func TestCompile_CompileErrorOnBothWorkersReturnsFirstResponse(t *testing.T) {
	s, client, notifier := failoverServer(t)

	a := failingWorker(t, "a.c:1: error: expected ';' (from A)")
	b := failingWorker(t, "b.c:1: error: expected ';' (from B)")
	c := failingWorker(t, "c.c:1: error: expected ';' (from C)")
	registerWorker(t, s, "worker-a", a.addr, 8)
	registerWorker(t, s, "worker-b", b.addr, 8)
	registerWorker(t, s, "worker-c", c.addr, 8)
	preferIdle(t, s, "worker-b", "worker-c")

	before := readTaskCounters(s)
	resp, err := client.Compile(context.Background(), compileRequest("task-retry-both"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED || resp.Stderr != "a.c:1: error: expected ';' (from A)" {
		t.Fatalf("resp = %v / %q, want the first worker's own failure", resp.Status, resp.Stderr)
	}
	if a.calls.Load() != 1 || b.calls.Load()+c.calls.Load() != 1 {
		t.Errorf("calls A=%d B=%d C=%d, want A once and exactly one of B/C (no third attempt)", a.calls.Load(), b.calls.Load(), c.calls.Load())
	}
	assertFailureCounted(t, s, before)
	for _, id := range []string{"worker-a", "worker-b", "worker-c"} {
		if got := verdictsFor(s, id); got != 0 {
			t.Errorf("verdicts against %s = %d, want 0 (a genuine source error charges nobody)", id, got)
		}
		if s.circuitManager.IsOpen(id) {
			t.Errorf("circuit for %s open", id)
		}
	}
	if _, completed := notifier.snapshot(); len(completed) != 1 || completed[0].Status != "failed" || completed[0].WorkerID != "worker-a" {
		t.Errorf("completed events = %+v, want exactly one, failed, attributed to the first worker", completed)
	}
	_ = s.registry.DecrementTasks("worker-b", true, 0)
	_ = s.registry.DecrementTasks("worker-c", true, 0)
	assertSlotsZero(t, s, "worker-a", "worker-b", "worker-c")
}

func TestCompile_SingleWorkerCompileErrorIsNotRetried(t *testing.T) {
	s, client, _ := failoverServer(t)
	a := failingWorker(t, "main.c:1:1: error: expected ';'")
	registerWorker(t, s, "only", a.addr, 4)

	before := readTaskCounters(s)
	resp, err := client.Compile(context.Background(), compileRequest("task-single-error"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED || resp.Stderr != "main.c:1:1: error: expected ';'" {
		t.Fatalf("resp = %v / %q, want the compiler's own failure", resp.Status, resp.Stderr)
	}
	if got := a.calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1 (no other eligible worker)", got)
	}
	assertFailureCounted(t, s, before)
	assertSlotsZero(t, s, "only")
}

// A compile that the worker itself cut short (its own timeout) or that the
// client abandoned says nothing about the toolchain and must not be repeated.
func TestCompile_TimeoutLikeFailuresAreNotRetried(t *testing.T) {
	tests := []struct {
		name string
		resp *pb.CompileResponse
	}{
		{"negative exit code", &pb.CompileResponse{Status: pb.TaskStatus_STATUS_FAILED, ExitCode: -1}},
		{"timeout status", &pb.CompileResponse{Status: pb.TaskStatus_STATUS_TIMEOUT, ExitCode: 1}},
		{"worker execution error", compileErrorResponse("execution error: context deadline exceeded")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, client, _ := failoverServer(t)
			a := startFailoverWorker(t, func(context.Context, int32) (*pb.CompileResponse, error) { return tt.resp, nil })
			b := startFailoverWorker(t, nil)
			registerWorker(t, s, "worker-a", a.addr, 8)
			registerWorker(t, s, "worker-b", b.addr, 8)
			preferIdle(t, s, "worker-b")

			resp, err := client.Compile(context.Background(), compileRequest("task-no-retry"))
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if resp.Status == pb.TaskStatus_STATUS_COMPLETED {
				t.Fatal("request completed, want worker A's failure returned as is")
			}
			if got := b.calls.Load(); got != 0 {
				t.Errorf("worker B calls = %d, want 0", got)
			}
		})
	}
}

func TestCompile_ClientCancellationDoesNotRetryCompileError(t *testing.T) {
	s, client, _ := failoverServer(t)
	entered := make(chan struct{})
	a := startFailoverWorker(t, func(ctx context.Context, _ int32) (*pb.CompileResponse, error) {
		close(entered)
		<-ctx.Done()
		return compileErrorResponse("killed"), nil
	})
	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-a", a.addr, 8)
	registerWorker(t, s, "worker-b", b.addr, 8)
	preferIdle(t, s, "worker-b")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_, _ = client.Compile(ctx, compileRequest("task-cancel-retry"))
		close(done)
	}()
	<-entered
	cancel()
	<-done
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt64(&s.activeTasks) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := b.calls.Load(); got != 0 {
		t.Errorf("worker B calls = %d, want 0 after client cancellation", got)
	}
}

// The retry only goes to a worker with a free slot; with none it does not
// wait for one, it answers with the first worker's response.
func TestCompile_CompileErrorNotRetriedWhenOtherWorkerIsFull(t *testing.T) {
	s, client, _ := failoverServer(t)
	a := failingWorker(t, "boom")
	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-a", a.addr, 8)
	registerWorker(t, s, "worker-b", b.addr, 1)
	preferIdle(t, s, "worker-b") // B's only slot is taken

	start := time.Now()
	resp, err := client.Compile(context.Background(), compileRequest("task-full"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if resp.Stderr != "boom" || b.calls.Load() != 0 {
		t.Errorf("resp stderr %q, B calls %d; want A's failure and no call to the full worker B", resp.Stderr, b.calls.Load())
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("request waited %v for capacity", time.Since(start))
	}
}

// With the default (circuit-blind) scheduler a worker that keeps failing
// compiles others complete is taken out of rotation by the quarantine, and
// rejoins when its cooldown elapses.
func TestCompile_RepeatedVerdictsQuarantineWorker(t *testing.T) {
	for _, typ := range []string{"leastloaded", "simple", "p90"} {
		t.Run(typ, func(t *testing.T) {
			s, client, _ := failoverServerWith(t, typ)
			clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
			s.quarantine.now = clock.Now

			a := failingWorker(t, "toolchain mismatch")
			b := startFailoverWorker(t, nil)
			registerWorker(t, s, "worker-a", a.addr, 64)
			registerWorker(t, s, "worker-b", b.addr, 64)
			// A is always the idler (and first in the simple scheduler's rotation).
			preferIdle(t, s, "worker-b")

			compileOnce := func(n int) {
				t.Helper()
				resp, err := client.Compile(context.Background(), compileRequest("task-q-"+typ+"-"+string(rune('a'+n))))
				if err != nil || resp.Status != pb.TaskStatus_STATUS_COMPLETED {
					t.Fatalf("compile %d: resp=%v err=%v, want success", n, resp, err)
				}
			}

			if typ == "leastloaded" {
				for i := 0; i < quarantineThreshold; i++ {
					compileOnce(i)
				}
				if !s.quarantine.isQuarantined("worker-a") {
					t.Fatalf("worker A not quarantined after %d verdicts", quarantineThreshold)
				}
				callsA := a.calls.Load()
				for i := 0; i < 5; i++ {
					compileOnce(10 + i)
				}
				if got := a.calls.Load(); got != callsA {
					t.Errorf("quarantined worker A received %d more compiles", got-callsA)
				}

				// Cooldown elapses: A is tried again.
				clock.advance(quarantineCooldown + time.Second)
				compileOnce(20)
				if got := a.calls.Load(); got != callsA+1 {
					t.Errorf("worker A calls after cooldown = %d, want %d", got, callsA+1)
				}
				return
			}

			// Round-robin / p90: just require A is out of rotation once
			// quarantined, whatever the order it was reached in.
			for i := 0; i < 20 && !s.quarantine.isQuarantined("worker-a"); i++ {
				compileOnce(i)
			}
			if !s.quarantine.isQuarantined("worker-a") {
				t.Fatal("worker A never quarantined")
			}
			callsA := a.calls.Load()
			for i := 0; i < 6; i++ {
				compileOnce(30 + i)
			}
			if got := a.calls.Load(); got != callsA {
				t.Errorf("quarantined worker A received %d more compiles under %s", got-callsA, typ)
			}
		})
	}
}

// A quarantined worker that is the only one left is still used.
func TestDispatch_QuarantineNeverHidesLastWorker(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second, SchedulerType: "leastloaded"})
	defer s.Stop()
	registerWorker(t, s, "worker-a", "127.0.0.1:1", 8)
	registerWorker(t, s, "worker-b", "127.0.0.1:2", 8)
	s.quarantine.until["worker-a"] = time.Now().Add(time.Hour)

	pre := func(task string) selectionFilter {
		req := &pb.CompileRequest{TaskId: task, Compiler: "gcc", PreprocessedSource: []byte("x")}
		st := newCompileRun(context.Background(), req, sizesOf(req), "", time.Now())
		return st.selectionFilter()
	}
	res := s.dispatchCompile(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "", taskContextFor(1), pre("t1"))
	if res.err != nil || res.worker.ID != "worker-b" {
		t.Fatalf("dispatch = %v / %v, want worker-b while A is quarantined", res.worker, res.err)
	}
	if err := s.registry.DecrementTasks("worker-b", true, 0); err != nil {
		t.Fatal(err)
	}

	// B disappears: A, though quarantined, is all that is left.
	if err := s.registry.UpdateState("worker-b", registry.WorkerStateUnhealthy); err != nil {
		t.Fatal(err)
	}
	res = s.dispatchCompile(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "", taskContextFor(2), pre("t2"))
	if res.err != nil || res.worker.ID != "worker-a" {
		t.Fatalf("dispatch = %v / %v, want the quarantined worker-a as the last eligible worker", res.worker, res.err)
	}
}

// recordRetryVerdict never quarantines when no other worker could take over.
func TestRecordRetryVerdict_NeverQuarantinesLastEligibleWorker(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer s.Stop()
	registerWorker(t, s, "worker-a", "127.0.0.1:1", 8)
	registerWorker(t, s, "worker-b", "127.0.0.1:2", 8)
	wa, _ := s.registry.Get("worker-a")
	wb, _ := s.registry.Get("worker-b")

	req := &pb.CompileRequest{TaskId: "t", Compiler: "gcc", PreprocessedSource: []byte("x")}
	st := newCompileRun(context.Background(), req, sizesOf(req), "", time.Now())
	st.worker = wb
	st.retry = &compileRetry{first: compileAttempt{worker: wa, resp: compileErrorResponse("e")}}

	// B (the worker that completed the compile) goes away before the verdicts land.
	if err := s.registry.UpdateState("worker-b", registry.WorkerStateUnhealthy); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < quarantineThreshold*2; i++ {
		s.recordRetryVerdict(st)
	}
	if s.quarantine.isQuarantined("worker-a") {
		t.Error("the last eligible worker was quarantined")
	}
}
