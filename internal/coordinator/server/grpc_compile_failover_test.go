package server

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/workerfailure"
)

// failoverWorker is a fake worker whose Compile behaviour is scripted.
type failoverWorker struct {
	addr  string
	calls atomic.Int32
}

// startFailoverWorker serves a fake worker; fn (may be nil: always succeed)
// decides each Compile's outcome.
func startFailoverWorker(t *testing.T, fn func(ctx context.Context, call int32) (*pb.CompileResponse, error)) *failoverWorker {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	w := &failoverWorker{addr: lis.Addr().String()}
	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, &mockWorkerBuildService{
		compileFn: func(ctx context.Context, _ *pb.CompileRequest) (*pb.CompileResponse, error) {
			n := w.calls.Add(1)
			if fn != nil {
				return fn(ctx, n)
			}
			return okCompileResponse(), nil
		},
	})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return w
}

func okCompileResponse() *pb.CompileResponse {
	return &pb.CompileResponse{
		Status:            pb.TaskStatus_STATUS_COMPLETED,
		ObjectFile:        []byte("obj"),
		CompilationTimeMs: 5,
	}
}

func unavailableWorker(t *testing.T) *failoverWorker {
	return startFailoverWorker(t, func(context.Context, int32) (*pb.CompileResponse, error) {
		return nil, status.Error(codes.Unavailable, "worker going away")
	})
}

func failoverServer(t *testing.T) (*Server, pb.BuildServiceClient, *lockedEventNotifier) {
	t.Helper()
	return failoverServerWith(t, "")
}

func failoverServerWith(t *testing.T, schedulerType string) (*Server, pb.BuildServiceClient, *lockedEventNotifier) {
	t.Helper()
	s, client, cleanup := setupTestServer(t, Config{
		Port:                 0,
		HeartbeatTTL:         30 * time.Second,
		RequestTimeout:       30 * time.Second,
		DispatchQueueTimeout: 0,
		SchedulerType:        schedulerType,
	})
	t.Cleanup(cleanup)
	notifier := &lockedEventNotifier{}
	s.SetEventNotifier(notifier)
	return s, client, notifier
}

// preferWorker makes the least-loaded scheduler pick id first by booking a
// slot on every other worker; release is called from the first worker's
// handler so every slot ends at zero.
func preferWorker(t *testing.T, s *Server, id string, others ...string) (release func()) {
	t.Helper()
	for _, o := range others {
		if err := s.registry.IncrementTasks(o); err != nil {
			t.Fatalf("book %s: %v", o, err)
		}
	}
	var once atomic.Bool
	return func() {
		if once.CompareAndSwap(false, true) {
			for _, o := range others {
				_ = s.registry.DecrementTasks(o, true, 0)
			}
		}
	}
}

func assertSlotsZero(t *testing.T, s *Server, ids ...string) {
	t.Helper()
	for _, id := range ids {
		w, ok := s.registry.Get(id)
		if !ok {
			t.Fatalf("worker %s missing", id)
		}
		if w.ActiveTasks != 0 {
			t.Errorf("%s ActiveTasks = %d, want 0", id, w.ActiveTasks)
		}
		if v, ok := s.activeTasksByWorker.Load(id); ok {
			if got := atomic.LoadInt64(v.(*int64)); got != 0 {
				t.Errorf("%s per-worker active counter = %d, want 0", id, got)
			}
		}
	}
}

func TestCompile_FailsOverFromUnavailableWorker(t *testing.T) {
	s, client, notifier := failoverServer(t)

	var release func()
	a := startFailoverWorker(t, func(context.Context, int32) (*pb.CompileResponse, error) {
		release()
		return nil, status.Error(codes.Unavailable, "worker going away")
	})
	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-a", a.addr, 4)
	registerWorker(t, s, "worker-b", b.addr, 4)
	release = preferWorker(t, s, "worker-a", "worker-b")

	before := readTaskCounters(s)
	resp, err := client.Compile(context.Background(), compileRequest("task-failover"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("status = %v (%q), want COMPLETED via failover", resp.Status, resp.Stderr)
	}
	if got := a.calls.Load(); got != 1 {
		t.Errorf("worker A calls = %d, want 1", got)
	}
	if got := b.calls.Load(); got != 1 {
		t.Errorf("worker B calls = %d, want 1", got)
	}
	assertSlotsZero(t, s, "worker-a", "worker-b")

	after := readTaskCounters(s)
	if after.total-before.total != 1 || after.success-before.success != 1 || after.failed-before.failed != 0 {
		t.Errorf("counters delta total/success/failed = %d/%d/%d, want 1/1/0",
			after.total-before.total, after.success-before.success, after.failed-before.failed)
	}
	wa, _ := s.registry.Get("worker-a")
	if wa.FailedTasks != 1 {
		t.Errorf("worker A FailedTasks = %d, want 1 (failed attempt settled once)", wa.FailedTasks)
	}

	started, completed := notifier.snapshot()
	if len(completed) != 1 {
		t.Fatalf("completed events = %d, want exactly 1", len(completed))
	}
	if completed[0].Status != "completed" || completed[0].WorkerID != "worker-b" {
		t.Errorf("completion = %+v, want completed on worker-b", completed[0])
	}
	if len(started) != 2 || started[0].WorkerID != "worker-a" || started[1].WorkerID != "worker-b" {
		t.Errorf("started events = %+v, want worker-a then worker-b", started)
	}
}

func TestCompile_GenuineCompileErrorIsNotRetried(t *testing.T) {
	s, client, notifier := failoverServer(t)

	var release func()
	a := startFailoverWorker(t, func(context.Context, int32) (*pb.CompileResponse, error) {
		release()
		return &pb.CompileResponse{
			Status:   pb.TaskStatus_STATUS_FAILED,
			ExitCode: 1,
			Stderr:   "main.c:1:1: error: expected ';'",
		}, nil
	})
	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-a", a.addr, 4)
	registerWorker(t, s, "worker-b", b.addr, 4)
	release = preferWorker(t, s, "worker-a", "worker-b")

	before := readTaskCounters(s)
	resp, err := client.Compile(context.Background(), compileRequest("task-compile-error"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_FAILED || resp.ExitCode != 1 || resp.Stderr != "main.c:1:1: error: expected ';'" {
		t.Fatalf("resp = %v/%d/%q, want the compiler's own failure", resp.Status, resp.ExitCode, resp.Stderr)
	}
	if got := b.calls.Load(); got != 0 {
		t.Errorf("worker B calls = %d, want 0 (compile errors must not fail over)", got)
	}
	if got := a.calls.Load(); got != 1 {
		t.Errorf("worker A calls = %d, want 1", got)
	}
	assertFailureCounted(t, s, before)
	assertSlotsZero(t, s, "worker-a", "worker-b")
	if started, completed := notifier.snapshot(); len(started) != 1 || len(completed) != 1 {
		t.Errorf("events started/completed = %d/%d, want 1/1", len(started), len(completed))
	}
}

func TestCompile_FailsOverFromUnreachableWorker(t *testing.T) {
	s, client, notifier := failoverServer(t)

	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-dead", deadAddr(t), 4)
	registerWorker(t, s, "worker-b", b.addr, 4)
	// Dead worker looks idle, B looks busy: the dead one is tried first.
	if err := s.registry.IncrementTasks("worker-b"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.registry.DecrementTasks("worker-b", true, 0) }()

	start := time.Now()
	resp, err := client.Compile(context.Background(), compileRequest("task-dead-worker"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if resp.Status != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("status = %v (%q), want COMPLETED via failover", resp.Status, resp.Stderr)
	}
	if took := time.Since(start); took > 3*workerDialTimeout {
		t.Errorf("failover took %v", took)
	}
	if got := b.calls.Load(); got != 1 {
		t.Errorf("worker B calls = %d, want 1", got)
	}
	dead, _ := s.registry.Get("worker-dead")
	if dead.ActiveTasks != 0 || dead.FailedTasks != 1 {
		t.Errorf("dead worker ActiveTasks/FailedTasks = %d/%d, want 0/1", dead.ActiveTasks, dead.FailedTasks)
	}
	if dead.State != registry.WorkerStateUnhealthy {
		t.Errorf("dead worker state = %v, want unhealthy until its next heartbeat", dead.State)
	}
	if _, completed := notifier.snapshot(); len(completed) != 1 {
		t.Errorf("completed events = %d, want 1", len(completed))
	}
}

func TestCompile_AllWorkersFailingIsBounded(t *testing.T) {
	s, client, notifier := failoverServer(t)

	var workers []*failoverWorker
	ids := []string{"w1", "w2", "w3", "w4", "w5"}
	for _, id := range ids {
		w := unavailableWorker(t)
		workers = append(workers, w)
		registerWorker(t, s, id, w.addr, 4)
	}

	before := readTaskCounters(s)
	resp, err := client.Compile(context.Background(), compileRequest("task-all-fail"))
	if err == nil {
		t.Fatalf("Compile succeeded with %v (%q); want an Unavailable error so the client can fall back", resp.Status, resp.Stderr)
	}
	if status.Code(err) != codes.Unavailable || !workerfailure.Is(err) {
		t.Fatalf("err = %v, want Unavailable carrying the worker-failure marker", err)
	}

	total := int32(0)
	for i, w := range workers {
		c := w.calls.Load()
		total += c
		if c > 1 {
			t.Errorf("worker %s tried %d times, want at most once", ids[i], c)
		}
	}
	if want := int32(1 + maxFailovers); total != want {
		t.Errorf("total attempts = %d, want %d (1 + %d failovers)", total, want, maxFailovers)
	}
	assertFailureCounted(t, s, before)
	assertSlotsZero(t, s, ids...)
	var failed int64
	for _, id := range ids {
		w, _ := s.registry.Get(id)
		failed += w.FailedTasks
	}
	if failed != int64(total) {
		t.Errorf("sum of worker FailedTasks = %d, want %d (one per attempt)", failed, total)
	}
	started, completed := notifier.snapshot()
	if len(completed) != 1 || completed[0].Status != "failed" {
		t.Errorf("completed events = %+v, want exactly one failed", completed)
	}
	if int32(len(started)) != total {
		t.Errorf("started events = %d, want %d (one per attempt)", len(started), total)
	}
}

func TestCompile_SingleFailingWorkerDoesNotLoop(t *testing.T) {
	s, client, _ := failoverServer(t)
	a := unavailableWorker(t)
	registerWorker(t, s, "only", a.addr, 4)

	before := readTaskCounters(s)
	start := time.Now()
	_, err := client.Compile(context.Background(), compileRequest("task-single"))
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("err = %v, want Unavailable", err)
	}
	if got := a.calls.Load(); got != 1 {
		t.Errorf("worker calls = %d, want 1 (no other eligible worker)", got)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("single failing worker held the request for %v", took)
	}
	assertFailureCounted(t, s, before)
	assertSlotsZero(t, s, "only")
}

func TestCompile_ClientCancellationDoesNotFailOver(t *testing.T) {
	s, client, _ := failoverServer(t)

	var release func()
	entered := make(chan struct{})
	a := startFailoverWorker(t, func(ctx context.Context, _ int32) (*pb.CompileResponse, error) {
		release()
		close(entered)
		<-ctx.Done()
		return nil, status.Error(codes.Unavailable, "worker saw the connection drop")
	})
	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-a", a.addr, 4)
	registerWorker(t, s, "worker-b", b.addr, 4)
	release = preferWorker(t, s, "worker-a", "worker-b")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.Compile(ctx, compileRequest("task-cancel"))
		done <- err
	}()
	<-entered
	cancel()
	if err := <-done; status.Code(err) != codes.Canceled {
		t.Fatalf("err = %v, want Canceled", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		wa, _ := s.registry.Get("worker-a")
		if wa.ActiveTasks == 0 && atomic.LoadInt64(&s.activeTasks) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("handler did not settle after cancellation")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := b.calls.Load(); got != 0 {
		t.Errorf("worker B calls = %d, want 0 (cancellation is not a worker failure)", got)
	}
	assertSlotsZero(t, s, "worker-a", "worker-b")
}
