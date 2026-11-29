package server

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/cache"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/workerfailure"
)

const bufSize = 1024 * 1024

// setupTestServer creates a bufconn-based test server and returns a client + cleanup func.
func setupTestServer(t *testing.T, cfg Config) (*Server, pb.BuildServiceClient, func()) {
	t.Helper()

	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	s := New(cfg)
	pb.RegisterBuildServiceServer(srv, s)

	go func() {
		if err := srv.Serve(lis); err != nil {
			t.Logf("Server exited: %v", err)
		}
	}()

	conn, err := grpc.NewClient("passthrough://bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return lis.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)

	client := pb.NewBuildServiceClient(conn)
	cleanup := func() {
		conn.Close()
		srv.Stop()
		s.Stop()
	}

	return s, client, cleanup
}

type mockWorkerBuildService struct {
	pb.UnimplementedBuildServiceServer
	buildFn   func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error)
	compileFn func(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error)
}

func (m *mockWorkerBuildService) Build(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
	if m.buildFn != nil {
		return m.buildFn(ctx, req)
	}
	return &pb.BuildResponse{
		Status:   pb.TaskStatus_STATUS_FAILED,
		ExitCode: 1,
		Stderr:   "mock build not configured",
	}, nil
}

func (m *mockWorkerBuildService) Compile(ctx context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
	if m.compileFn != nil {
		return m.compileFn(ctx, req)
	}
	return &pb.CompileResponse{
		Status:     pb.TaskStatus_STATUS_COMPLETED,
		ObjectFile: []byte("mock-object"),
	}, nil
}

func setupTestWorker(t *testing.T, buildFn func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error)) (string, func()) {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	srv := grpc.NewServer()
	pb.RegisterBuildServiceServer(srv, &mockWorkerBuildService{buildFn: buildFn})

	go func() {
		if err := srv.Serve(lis); err != nil {
			t.Logf("Worker server exited: %v", err)
		}
	}()

	cleanup := func() {
		srv.Stop()
		lis.Close()
	}

	return lis.Addr().String(), cleanup
}

func newFlutterBuildRequest(taskID, sourceHash string) *pb.BuildRequest {
	return &pb.BuildRequest{
		TaskId:         taskID,
		BuildType:      pb.BuildType_BUILD_TYPE_FLUTTER,
		TargetPlatform: pb.TargetPlatform_PLATFORM_ANDROID,
		SourceHash:     sourceHash,
		SourceArchive:  []byte("flutter-archive"),
		Config: &pb.BuildRequest_FlutterConfig{
			FlutterConfig: &pb.FlutterConfig{
				FlutterVersion: "3.10.0",
				BuildMode:      "release",
			},
		},
	}
}

// --- DefaultConfig ---

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	assert.Equal(t, 50051, cfg.Port)
	assert.Equal(t, 60*time.Second, cfg.HeartbeatTTL)
	assert.Equal(t, 120*time.Second, cfg.RequestTimeout)
	assert.Empty(t, cfg.AuthToken)
}

// --- Server creation ---

func TestNew(t *testing.T) {
	cfg := Config{Port: 9000, AuthToken: "token", HeartbeatTTL: 30 * time.Second}
	s := New(cfg)

	require.NotNil(t, s)
	assert.Equal(t, 9000, s.config.Port)
	assert.Equal(t, "token", s.config.AuthToken)
	assert.NotNil(t, s.registry)
	assert.NotNil(t, s.scheduler)
	assert.NotNil(t, s.circuitManager)

	s.Stop()
}

func TestStop_NotStarted(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	// Should not panic when server hasn't started
	s.Stop()
}

func TestRegistry(t *testing.T) {
	s := New(Config{HeartbeatTTL: 30 * time.Second})
	defer s.Stop()

	assert.NotNil(t, s.Registry())
}

// --- Handshake ---

func TestHandshake_NilCapabilities(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	_, err := client.Handshake(context.Background(), &pb.HandshakeRequest{})
	require.Error(t, err)

	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.InvalidArgument, st.Code())
}

func TestHandshake_Success(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			Hostname: "test-host",
			CpuCores: 8,
			Os:       "linux",
		},
	})
	require.NoError(t, err)

	assert.True(t, resp.Accepted)
	assert.NotEmpty(t, resp.AssignedWorkerId)
	assert.Contains(t, resp.AssignedWorkerId, "worker-test-host-")
	assert.NotEmpty(t, resp.Message)
	assert.Greater(t, resp.HeartbeatIntervalSeconds, int32(0))
}

func TestHandshake_WithCustomWorkerId(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: "my-worker",
			Hostname: "host",
		},
	})
	require.NoError(t, err)

	assert.True(t, resp.Accepted)
	assert.Equal(t, "my-worker", resp.AssignedWorkerId)
}

func TestHandshake_WithWorkerAddress(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		WorkerAddress: "10.0.0.5:8080",
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: "addr-worker",
			Hostname: "host",
		},
	})
	require.NoError(t, err)
	assert.True(t, resp.Accepted)

	// Verify the address was stored
	w, ok := s.registry.Get("addr-worker")
	require.True(t, ok)
	assert.Equal(t, "10.0.0.5:8080", w.Address)
}

func TestHandshake_DefaultWorkerAddress(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: "default-addr-worker",
			Hostname: "my-host",
		},
	})
	require.NoError(t, err)
	assert.True(t, resp.Accepted)

	w, ok := s.registry.Get("default-addr-worker")
	require.True(t, ok)
	assert.Equal(t, "my-host:50052", w.Address)
}

func TestHandshake_MaxParallelDefaults(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	// MaxParallelTasks = 0 should default to 4
	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId:         "mp-worker",
			Hostname:         "host",
			MaxParallelTasks: 0,
		},
	})
	require.NoError(t, err)
	assert.True(t, resp.Accepted)

	w, ok := s.registry.Get("mp-worker")
	require.True(t, ok)
	assert.Equal(t, int32(4), w.MaxParallel)
}

func TestHandshake_MaxParallelCustom(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId:         "mp-worker2",
			Hostname:         "host",
			MaxParallelTasks: 12,
		},
	})
	require.NoError(t, err)
	assert.True(t, resp.Accepted)

	w, ok := s.registry.Get("mp-worker2")
	require.True(t, ok)
	assert.Equal(t, int32(12), w.MaxParallel)
}

func TestHandshake_AuthToken_Rejected(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, AuthToken: "secret", HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		AuthToken: "wrong",
		Capabilities: &pb.WorkerCapabilities{
			Hostname: "host",
		},
	})
	require.NoError(t, err)
	assert.False(t, resp.Accepted)
	assert.Contains(t, resp.Message, "invalid auth token")
}

func TestHandshake_AuthToken_Accepted(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, AuthToken: "secret", HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		AuthToken: "secret",
		Capabilities: &pb.WorkerCapabilities{
			Hostname: "host",
		},
	})
	require.NoError(t, err)
	assert.True(t, resp.Accepted)
}

func TestHandshake_NoAuthToken_NoRestriction(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			Hostname: "host",
		},
	})
	require.NoError(t, err)
	assert.True(t, resp.Accepted)
}

func TestHandshake_DuplicateWorker(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	req := &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: "dup-worker",
			Hostname: "host",
		},
	}

	// First handshake
	resp, err := client.Handshake(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, resp.Accepted)

	// Second handshake (same worker ID) should also succeed (heartbeat update)
	resp, err = client.Handshake(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, resp.Accepted)
}

// --- Compile ---

func TestCompile_EmptyTaskId(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	_, err := client.Compile(context.Background(), &pb.CompileRequest{})
	require.Error(t, err)

	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.InvalidArgument, st.Code())
}

func TestCompile_NoWorkersAvailable(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Compile(context.Background(), &pb.CompileRequest{
		TaskId:             "task-1",
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "gcc",
	})
	// The coordinator returns a failed response, not a gRPC error
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)
	assert.Contains(t, resp.Stderr, "no worker available")
}

// TestCompile_RetriesWhenNoWorkerHasCapacity is a regression test for the
// gap fixed in PR hybrid-grid/hybridgrid#9: previously, when dispatch()
// itself found no eligible worker (every worker genuinely at
// MaxParallel — distinct from a
// selected worker's own admission control rejecting a forwarded compile
// with ResourceExhausted), Compile() returned STATUS_FAILED immediately,
// with zero retries. This left properly capacity-aware schedulers (P2C,
// LinUCB, epsilon-greedy, HEFT, and LeastLoaded after its own capacity-
// check fix) unable to recover from a transient burst that a brief wait
// would resolve.
//
// This registers a worker that is permanently at capacity (MaxParallel=1,
// ActiveTasks=1, never freed) so dispatch() fails on every attempt, and
// asserts Compile() (a) still eventually returns STATUS_FAILED — the
// retry budget is bounded, not infinite — and (b) took long enough to do
// so that retries with backoff must have happened, not an instant
// give-up. With maxDispatchAttempts=8 and the existing `attempt*25ms`
// backoff, a permanently-stuck dispatch sleeps ~700ms total (25+50+...+
// 175ms across 7 retries) before giving up on the 8th attempt.
func TestCompile_RetriesWhenNoWorkerHasCapacity(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "worker-full",
		Address: "127.0.0.1:0",
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp:        &pb.CppCapability{Compilers: []string{"gcc"}},
		},
		MaxParallel: 1,
		ActiveTasks: 1, // full; never freed during this test
	}))

	start := time.Now()
	resp, err := client.Compile(context.Background(), &pb.CompileRequest{
		TaskId:             "task-retry-1",
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "gcc",
	})
	elapsed := time.Since(start)

	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)
	assert.Contains(t, resp.Stderr, "no worker available")
	assert.GreaterOrEqual(t, elapsed, 500*time.Millisecond,
		"expected multiple backoff-and-retry cycles (~700ms) before giving up, got %s — did the retry loop skip straight to failure?", elapsed)
}

func TestCompile_TracksMetrics(t *testing.T) {
	s, _, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	// Start with 0 cache misses
	assert.Equal(t, int64(0), atomic.LoadInt64(&s.cacheMisses))

	// Compile triggers cache miss tracking even if no worker found
	ctx := context.Background()
	s.Compile(ctx, &pb.CompileRequest{
		TaskId:             "task-metrics",
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "gcc",
	})

	assert.Equal(t, int64(1), atomic.LoadInt64(&s.cacheMisses))
}

// --- Compile dispatch queue (backpressure) ---

// TestCompile_QueuesUntilSlotFrees exercises the backpressure path end
// to end: the only worker is at capacity, so after the fast dispatch
// budget (~700 ms) the Compile call parks in the dispatch queue instead
// of failing. When the slot frees (completion signal), the queued call
// dispatches to a real (mock) worker and completes.
func TestCompile_QueuesUntilSlotFrees(t *testing.T) {
	addr, workerCleanup := setupTestWorker(t, nil)
	defer workerCleanup()

	// RequestTimeout must be non-zero: forwardCompile derives the
	// forwarded RPC's deadline from it, and zero expires instantly.
	cfg := Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 30 * time.Second, DispatchQueueTimeout: 5 * time.Second}
	s, client, cleanup := setupTestServer(t, cfg)
	defer cleanup()

	// One slot, already occupied: dispatch fails every fast attempt.
	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "worker-busy",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp:        &pb.CppCapability{Compilers: []string{"gcc"}},
		},
		MaxParallel: 1,
		ActiveTasks: 1, // full until the test frees it
	}))

	type compileResult struct {
		resp *pb.CompileResponse
		err  error
	}
	res := make(chan compileResult, 1)
	go func() {
		resp, err := client.Compile(context.Background(), &pb.CompileRequest{
			TaskId:             "task-queued-1",
			PreprocessedSource: []byte("int main() {}"),
			Compiler:           "gcc",
		})
		res <- compileResult{resp, err}
	}()

	// Well past the fast budget (~700 ms) plus the entry re-check
	// budget (~700 ms): the call must be parked in the queue, not
	// failed and not dispatched.
	time.Sleep(1800 * time.Millisecond)
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.queuedCompiles),
		"after the fast dispatch budget the compile should be parked in the dispatch queue")

	// The occupying compile finishes: slot frees, signal fires.
	s.registry.DecrementTasks("worker-busy", true, 10*time.Millisecond)
	s.signalDispatchCapacity()

	select {
	case r := <-res:
		require.NoError(t, r.err)
		assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, r.resp.Status,
			"the queued compile should dispatch and complete once capacity frees")
		assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles),
			"queue admission must be released when the compile finishes")
	case <-time.After(5 * time.Second):
		t.Fatal("queued compile did not finish within 5s of the slot freeing")
	}
}

// TestCompile_QueueTimeout verifies the queued phase is bounded: with
// capacity never freeing, Compile fails with the queue-timeout message
// after DispatchQueueTimeout (plus at most one fresh budget's backoff,
// ~700 ms — the entry re-check budget may run past the deadline).
func TestCompile_QueueTimeout(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{
		Port:                 0,
		HeartbeatTTL:         30 * time.Second,
		DispatchQueueTimeout: 300 * time.Millisecond,
	})
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "worker-full",
		Address: "127.0.0.1:0",
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp:        &pb.CppCapability{Compilers: []string{"gcc"}},
		},
		MaxParallel: 1,
		ActiveTasks: 1, // never freed
	}))

	start := time.Now()
	resp, err := client.Compile(context.Background(), &pb.CompileRequest{
		TaskId:             "task-queued-2",
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "gcc",
	})
	elapsed := time.Since(start)

	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)
	assert.Contains(t, resp.Stderr, "dispatch queue timeout")
	assert.Less(t, elapsed, 3*time.Second,
		"queue timeout must bound the total wait (budget ~700ms + timeout 300ms + one re-check budget), got %s", elapsed)
	assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles))
}

// TestCompile_QueueClientCancel verifies a client that gives up while
// queued is released promptly instead of holding queue admission until
// the timeout.
func TestCompile_QueueClientCancel(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{
		Port:                 0,
		HeartbeatTTL:         30 * time.Second,
		DispatchQueueTimeout: 10 * time.Second,
	})
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "worker-full",
		Address: "127.0.0.1:0",
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp:        &pb.CppCapability{Compilers: []string{"gcc"}},
		},
		MaxParallel: 1,
		ActiveTasks: 1,
	}))

	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() {
		_, err := client.Compile(ctx, &pb.CompileRequest{
			TaskId:             "task-queued-3",
			PreprocessedSource: []byte("int main() {}"),
			Compiler:           "gcc",
		})
		res <- err
	}()

	time.Sleep(1500 * time.Millisecond) // inside the queued phase
	cancel()

	select {
	case <-res:
		// Client saw cancellation (context error) — the point is that
		// it returned at all rather than sleeping to the 10s timeout.
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled compile was not released within 3s")
	}
	// Admission released once the handler unwinds.
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles),
		"queue admission must be released when the client cancels")
}

// TestDispatchQueueCap verifies the waiter cap: a full queue refuses
// admission so overload surfaces to the client immediately instead of
// accumulating unbounded waiters.
func TestDispatchQueueCap(t *testing.T) {
	s, _, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	atomic.StoreInt64(&s.queuedCompiles, maxQueuedCompiles)
	assert.False(t, s.enterDispatchQueue(), "full queue must refuse admission")
	assert.Equal(t, int64(maxQueuedCompiles), atomic.LoadInt64(&s.queuedCompiles), "refused admission must not change the count")

	atomic.StoreInt64(&s.queuedCompiles, 0)
	assert.True(t, s.enterDispatchQueue())
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.queuedCompiles))
	s.leaveDispatchQueue()
	assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles))
}

// --- Build ---

func TestBuild_EmptyTaskId(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	_, err := client.Build(context.Background(), &pb.BuildRequest{})
	require.Error(t, err)

	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.InvalidArgument, st.Code())
}

func TestBuild_NotImplemented(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Build(context.Background(), &pb.BuildRequest{
		TaskId:    "build-1",
		BuildType: pb.BuildType_BUILD_TYPE_CPP,
	})
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)
	assert.Contains(t, resp.Stderr, "not implemented")
}

func TestBuild_Custom_NoWorker(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Build(context.Background(), &pb.BuildRequest{
		TaskId:        "custom-no-worker",
		CustomBuilder: "demo",
	})
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)
	assert.Contains(t, resp.Stderr, "no worker available")
}

func TestBuild_Custom_ForwardsToWorker(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 30 * time.Second})
	defer cleanup()

	var gotBuilder string
	var gotArgs []string
	addr, workerCleanup := setupTestWorker(t, func(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
		gotBuilder = req.CustomBuilder
		gotArgs = req.GetCustomConfig().GetArgs()
		return &pb.BuildResponse{
			Status:      pb.TaskStatus_STATUS_COMPLETED,
			ExitCode:    0,
			Stdout:      "demo console output",
			Artifacts:   []byte("demo-artifact-bytes"),
			BuildTimeMs: 42,
		}, nil
	})
	defer workerCleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "custom-worker-1",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch:     pb.Architecture_ARCH_X86_64,
			CustomBuilders: []string{"demo", "other"},
		},
		MaxParallel: 2,
	}))

	resp, err := client.Build(context.Background(), &pb.BuildRequest{
		TaskId:        "custom-forward",
		SourceHash:    "aabb",
		SourceArchive: []byte("fake-tar"),
		CustomBuilder: "demo",
		Config: &pb.BuildRequest_CustomConfig{
			CustomConfig: &pb.CustomConfig{Args: []string{"--release", "--verbose"}},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp.Status)
	assert.Equal(t, "demo console output", resp.Stdout)
	assert.Equal(t, []byte("demo-artifact-bytes"), resp.Artifacts)
	assert.Equal(t, "demo", gotBuilder, "worker must receive the custom_builder routing")
	assert.Equal(t, []string{"--release", "--verbose"}, gotArgs, "builder args must pass through")
}

func TestBuild_Custom_QueuesUntilSlotFrees(t *testing.T) {
	addr, workerCleanup := setupTestWorker(t, func(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
		return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ExitCode: 0, Stdout: "ok"}, nil
	})
	defer workerCleanup()

	cfg := Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 30 * time.Second, DispatchQueueTimeout: 5 * time.Second}
	s, client, cleanup := setupTestServer(t, cfg)
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "custom-worker-busy",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch:     pb.Architecture_ARCH_X86_64,
			CustomBuilders: []string{"demo"},
		},
		MaxParallel: 1,
		ActiveTasks: 1,
	}))

	type buildResult struct {
		resp *pb.BuildResponse
		err  error
	}
	res := make(chan buildResult, 1)
	go func() {
		resp, err := client.Build(context.Background(), &pb.BuildRequest{
			TaskId:        "custom-queued-1",
			CustomBuilder: "demo",
		})
		res <- buildResult{resp, err}
	}()

	time.Sleep(1800 * time.Millisecond)
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.queuedCompiles),
		"after the fast dispatch budget the custom build should be parked in the dispatch queue")

	s.registry.DecrementTasks("custom-worker-busy", true, 10*time.Millisecond)
	s.signalDispatchCapacity()

	select {
	case r := <-res:
		require.NoError(t, r.err)
		assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, r.resp.Status)
		assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles))
	case <-time.After(5 * time.Second):
		t.Fatal("queued custom build did not finish within 5s of the slot freeing")
	}
}

func TestBuild_Flutter_NoWorker(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.Build(context.Background(), newFlutterBuildRequest("flutter-no-worker", "aabbccdd"))
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)
	assert.Contains(t, resp.Stderr, "no worker available")
}

func TestBuild_Flutter_CacheHit(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	req := newFlutterBuildRequest("flutter-cache-hit", "11223344")
	flutterConfig := req.GetFlutterConfig()
	cacheKey := cache.FlutterCacheKey(flutterConfig, req.SourceHash, flutterConfig.GetFlutterVersion())

	s.setFlutterCache(cacheKey, &pb.BuildResponse{
		Status:      pb.TaskStatus_STATUS_COMPLETED,
		ExitCode:    0,
		Stdout:      "cached build",
		Stderr:      "",
		Artifacts:   []byte("apk-bytes"),
		BuildTimeMs: 123,
		ArtifactList: []*pb.ArtifactInfo{
			{Name: "app-release.apk", SizeBytes: int64(len("apk-bytes"))},
		},
	})

	resp, err := client.Build(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp.Status)
	assert.True(t, resp.FromCache)
	assert.Equal(t, "cached build", resp.Stdout)
	assert.Equal(t, []byte("apk-bytes"), resp.Artifacts)
	assert.Len(t, resp.ArtifactList, 1)
	assert.Equal(t, "app-release.apk", resp.ArtifactList[0].Name)
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.cacheHits))
}

func TestBuild_Flutter_CacheMissForwardsAndCaches(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 2 * time.Second})
	defer cleanup()

	var buildCalls int64
	workerResp := &pb.BuildResponse{
		Status:      pb.TaskStatus_STATUS_COMPLETED,
		ExitCode:    0,
		Stdout:      "worker build",
		Stderr:      "",
		Artifacts:   []byte("worker-apk"),
		BuildTimeMs: 250,
		ArtifactList: []*pb.ArtifactInfo{
			{Name: "app-release.apk", SizeBytes: int64(len("worker-apk"))},
		},
	}

	addr, workerCleanup := setupTestWorker(t, func(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
		atomic.AddInt64(&buildCalls, 1)
		return workerResp, nil
	})
	defer workerCleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "flutter-worker-1",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			WorkerId:    "flutter-worker-1",
			Hostname:    "flutter-host",
			CpuCores:    4,
			MemoryBytes: 8 * 1024 * 1024 * 1024,
			NativeArch:  pb.Architecture_ARCH_X86_64,
			Flutter: &pb.FlutterCapability{
				SdkVersion: "3.10.0",
				Platforms:  []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID},
				AndroidSdk: true,
			},
		},
		MaxParallel: 4,
	}))

	req := newFlutterBuildRequest("flutter-cache-miss", "99aabbcc")
	resp, err := client.Build(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp.Status)
	assert.False(t, resp.FromCache)
	assert.Equal(t, "worker build", resp.Stdout)
	assert.Equal(t, int64(1), atomic.LoadInt64(&buildCalls))

	cacheKey := cache.FlutterCacheKey(req.GetFlutterConfig(), req.SourceHash, req.GetFlutterConfig().GetFlutterVersion())
	cached := s.getFlutterCache(cacheKey)
	require.NotNil(t, cached)
	assert.Equal(t, "worker build", cached.stdout)
	assert.Equal(t, []byte("worker-apk"), cached.artifacts)

	req.TaskId = "flutter-cache-miss-2"
	resp, err = client.Build(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, resp.FromCache)
	assert.Equal(t, int64(1), atomic.LoadInt64(&buildCalls))
}

func newUnityBuildRequest(taskID, sourceHash string) *pb.BuildRequest {
	return &pb.BuildRequest{
		TaskId:         taskID,
		SourceHash:     sourceHash,
		BuildType:      pb.BuildType_BUILD_TYPE_UNITY,
		TargetPlatform: pb.TargetPlatform_PLATFORM_ANDROID,
		Config: &pb.BuildRequest_UnityConfig{
			UnityConfig: &pb.UnityConfig{
				UnityVersion: "2022.3",
				BuildMethod:  "BuildScript.Build",
			},
		},
	}
}

// TestBuild_Flutter_QueuesUntilSlotFrees mirrors
// TestCompile_QueuesUntilSlotFrees for the archive-build path: the only
// flutter worker is at capacity, so after the fast dispatch budget the
// Build call parks in the dispatch queue instead of failing, and
// dispatches to the (mock) worker once the slot frees.
func TestBuild_Flutter_QueuesUntilSlotFrees(t *testing.T) {
	addr, workerCleanup := setupTestWorker(t, func(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
		return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ExitCode: 0, Stdout: "ok"}, nil
	})
	defer workerCleanup()

	cfg := Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 30 * time.Second, DispatchQueueTimeout: 5 * time.Second}
	s, client, cleanup := setupTestServer(t, cfg)
	defer cleanup()

	// One slot, already occupied: every fast attempt fails the
	// capacity check.
	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "flutter-worker-busy",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Flutter: &pb.FlutterCapability{
				SdkVersion: "3.10.0",
				Platforms:  []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID},
			},
		},
		MaxParallel: 1,
		ActiveTasks: 1, // full until the test frees it
	}))

	type buildResult struct {
		resp *pb.BuildResponse
		err  error
	}
	res := make(chan buildResult, 1)
	go func() {
		resp, err := client.Build(context.Background(), newFlutterBuildRequest("flutter-queued-1", "deadbeef"))
		res <- buildResult{resp, err}
	}()

	// Well past the fast budget (~700 ms) plus the entry re-check
	// budget (~700 ms): the call must be parked, not failed and not
	// dispatched.
	time.Sleep(1800 * time.Millisecond)
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.queuedCompiles),
		"after the fast dispatch budget the flutter build should be parked in the dispatch queue")

	// The occupying task finishes: slot frees, signal fires.
	s.registry.DecrementTasks("flutter-worker-busy", true, 10*time.Millisecond)
	s.signalDispatchCapacity()

	select {
	case r := <-res:
		require.NoError(t, r.err)
		assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, r.resp.Status,
			"the queued flutter build should dispatch and complete once capacity frees")
		assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles),
			"queue admission must be released when the build finishes")
	case <-time.After(5 * time.Second):
		t.Fatal("queued flutter build did not finish within 5s of the slot freeing")
	}
}

// TestBuild_Flutter_QueueTimeout verifies the queued phase is bounded
// for archive builds too: with capacity never freeing, Build fails
// with the queue-timeout message after DispatchQueueTimeout.
func TestBuild_Flutter_QueueTimeout(t *testing.T) {
	addr, workerCleanup := setupTestWorker(t, nil)
	defer workerCleanup()

	s, client, cleanup := setupTestServer(t, Config{
		Port:                 0,
		HeartbeatTTL:         30 * time.Second,
		RequestTimeout:       30 * time.Second,
		DispatchQueueTimeout: 300 * time.Millisecond,
	})
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "flutter-worker-full",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Flutter: &pb.FlutterCapability{
				SdkVersion: "3.10.0",
				Platforms:  []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID},
			},
		},
		MaxParallel: 1,
		ActiveTasks: 1,
	}))

	resp, err := client.Build(context.Background(), newFlutterBuildRequest("flutter-queue-timeout", "cafe1234"))
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)
	assert.Contains(t, resp.Stderr, "dispatch queue timeout")
	assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles))
}

// TestBuild_Unity_QueuesUntilSlotFrees covers the unity handler on the
// same shared backpressure path.
func TestBuild_Unity_QueuesUntilSlotFrees(t *testing.T) {
	addr, workerCleanup := setupTestWorker(t, func(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
		return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ExitCode: 0, Stdout: "ok"}, nil
	})
	defer workerCleanup()

	cfg := Config{Port: 0, HeartbeatTTL: 30 * time.Second, RequestTimeout: 30 * time.Second, DispatchQueueTimeout: 5 * time.Second}
	s, client, cleanup := setupTestServer(t, cfg)
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "unity-worker-busy",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Unity: &pb.UnityCapability{
				Versions:     []string{"2022.3"},
				BuildTargets: []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID},
			},
		},
		MaxParallel: 1,
		ActiveTasks: 1,
	}))

	type buildResult struct {
		resp *pb.BuildResponse
		err  error
	}
	res := make(chan buildResult, 1)
	go func() {
		resp, err := client.Build(context.Background(), newUnityBuildRequest("unity-queued-1", "beef5678"))
		res <- buildResult{resp, err}
	}()

	time.Sleep(1800 * time.Millisecond)
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.queuedCompiles),
		"after the fast dispatch budget the unity build should be parked in the dispatch queue")

	s.registry.DecrementTasks("unity-worker-busy", true, 10*time.Millisecond)
	s.signalDispatchCapacity()

	select {
	case r := <-res:
		require.NoError(t, r.err)
		assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, r.resp.Status)
		assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles))
	case <-time.After(5 * time.Second):
		t.Fatal("queued unity build did not finish within 5s of the slot freeing")
	}
}

// --- StreamBuild ---

func TestStreamBuild_Unimplemented(t *testing.T) {
	tests := []struct {
		name   string
		chunks []*pb.BuildChunk
	}{
		{
			name: "no chunks",
		},
		{
			name: "source without metadata",
			chunks: []*pb.BuildChunk{
				{Payload: &pb.BuildChunk_SourceChunk{SourceChunk: []byte("int main() {}")}},
			},
		},
		{
			name: "metadata and source",
			chunks: []*pb.BuildChunk{
				{Payload: &pb.BuildChunk_Metadata{Metadata: &pb.BuildMetadata{
					TaskId:    "stream-1",
					BuildType: pb.BuildType_BUILD_TYPE_CPP,
				}}},
				{Payload: &pb.BuildChunk_SourceChunk{SourceChunk: []byte("int main() { return 0; }")}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
			defer cleanup()

			stream, err := client.StreamBuild(context.Background())
			if err != nil {
				t.Fatalf("StreamBuild() error = %v", err)
			}

			// The server rejects the call without reading the stream, so Send may
			// fail with io.EOF once the RPC has terminated; the status comes from
			// CloseAndRecv.
			for _, chunk := range tt.chunks {
				if err := stream.Send(chunk); err != nil {
					break
				}
			}

			resp, err := stream.CloseAndRecv()
			if got := status.Code(err); got != codes.Unimplemented {
				t.Fatalf("status code = %v (err = %v), want %v", got, err, codes.Unimplemented)
			}
			if resp != nil {
				t.Errorf("response = %v, want nil", resp)
			}
		})
	}
}

// --- HealthCheck ---

func TestHealthCheck_NoWorkers(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.HealthCheck(context.Background(), &pb.HealthRequest{})
	require.NoError(t, err)

	// Healthy with 0 workers is true (idle coordinator)
	assert.True(t, resp.Healthy)
	assert.Equal(t, int32(0), resp.ActiveTasks)
	assert.Equal(t, int32(0), resp.QueuedTasks)
}

func TestHealthCheck_WithHealthyWorker(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 60 * time.Second})
	defer cleanup()

	// Register a worker
	_, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: "h-worker",
			Hostname: "host",
		},
	})
	require.NoError(t, err)

	resp, err := client.HealthCheck(context.Background(), &pb.HealthRequest{})
	require.NoError(t, err)
	assert.True(t, resp.Healthy)
}

// --- GetWorkerStatus ---

func TestGetWorkerStatus_Empty(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.GetWorkerStatus(context.Background(), &pb.WorkerStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, int32(0), resp.TotalWorkers)
	assert.Equal(t, int32(0), resp.HealthyWorkers)
	assert.Empty(t, resp.Workers)
}

func TestGetWorkerStatus_WithWorkers(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 60 * time.Second})
	defer cleanup()

	// Register workers
	for _, id := range []string{"w1", "w2"} {
		_, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
			Capabilities: &pb.WorkerCapabilities{
				WorkerId:    id,
				Hostname:    id + "-host",
				CpuCores:    4,
				MemoryBytes: 8 * 1024 * 1024 * 1024,
				NativeArch:  pb.Architecture_ARCH_X86_64,
			},
		})
		require.NoError(t, err)
	}

	resp, err := client.GetWorkerStatus(context.Background(), &pb.WorkerStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, int32(2), resp.TotalWorkers)
	assert.Equal(t, int32(2), resp.HealthyWorkers)
	assert.Len(t, resp.Workers, 2)

	// Verify worker details
	found := map[string]bool{}
	for _, w := range resp.Workers {
		found[w.WorkerId] = true
		assert.Equal(t, int32(4), w.CpuCores)
		assert.Equal(t, int64(8*1024*1024*1024), w.MemoryBytes)
		assert.Equal(t, pb.Architecture_ARCH_X86_64, w.NativeArch)
	}
	assert.True(t, found["w1"])
	assert.True(t, found["w2"])
}

// --- GetWorkersForBuild ---

func TestGetWorkersForBuild_NoWorkers(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.GetWorkersForBuild(context.Background(), &pb.WorkersForBuildRequest{
		BuildType: pb.BuildType_BUILD_TYPE_CPP,
	})
	require.NoError(t, err)
	assert.Equal(t, int32(0), resp.AvailableCount)
	assert.Empty(t, resp.WorkerIds)
}

func TestGetWorkersForBuild_WithCapableWorkers(t *testing.T) {
	_, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 60 * time.Second})
	defer cleanup()

	// Register a C++ worker
	_, err := client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId:   "cpp-w",
			Hostname:   "host",
			NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp: &pb.CppCapability{
				Compilers: []string{"gcc", "clang"},
			},
		},
	})
	require.NoError(t, err)

	// Register a Go-only worker
	_, err = client.Handshake(context.Background(), &pb.HandshakeRequest{
		Capabilities: &pb.WorkerCapabilities{
			WorkerId: "go-w",
			Hostname: "host2",
			Go:       &pb.GoCapability{Version: "1.22"},
		},
	})
	require.NoError(t, err)

	resp, err := client.GetWorkersForBuild(context.Background(), &pb.WorkersForBuildRequest{
		BuildType: pb.BuildType_BUILD_TYPE_CPP,
	})
	require.NoError(t, err)
	assert.Equal(t, int32(1), resp.AvailableCount)
	assert.Contains(t, resp.WorkerIds, "cpp-w")
}

// --- ReportCacheHit ---

func TestReportCacheHit(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{Hits: 5})
	require.NoError(t, err)
	assert.True(t, resp.Acknowledged)
	assert.Equal(t, int64(5), atomic.LoadInt64(&s.cacheHits))

	// Report more hits
	resp, err = client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{Hits: 3})
	require.NoError(t, err)
	assert.True(t, resp.Acknowledged)
	assert.Equal(t, int64(8), atomic.LoadInt64(&s.cacheHits))
}

func TestReportCacheHit_ZeroHits(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	resp, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{Hits: 0})
	require.NoError(t, err)
	assert.True(t, resp.Acknowledged)
	assert.Equal(t, int64(0), atomic.LoadInt64(&s.cacheHits))
}

func TestReportCacheHit_RecordsBuildTasks(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	notifier := &mockEventNotifier{}
	s.SetEventNotifier(notifier)

	resp, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{
		Hits: 2,
		Tasks: []*pb.CachedTask{
			{TaskId: "t1", BuildId: "b1", SourceFilename: "a.c", StartedAtMs: 1000, DurationMs: 3},
			// Outside a build: counted as a hit only, never a build of its own.
			{TaskId: "t2", SourceFilename: "lone.c"},
		},
	})
	require.NoError(t, err)
	assert.True(t, resp.Acknowledged)
	assert.Equal(t, int64(2), atomic.LoadInt64(&s.cacheHits))
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.totalTasks))
	assert.Equal(t, int64(1), atomic.LoadInt64(&s.successTasks))

	require.Len(t, notifier.started, 1)
	require.Len(t, notifier.completed, 1)
	done := notifier.completed[0]
	assert.Equal(t, "t1", done.ID)
	assert.Equal(t, "b1", done.BuildID)
	assert.Equal(t, "completed", done.Status)
	assert.True(t, done.FromCache)
	assert.Equal(t, "a.c", done.SourceFile)
	assert.Equal(t, int64(1000), done.StartedAtMs)
	assert.Equal(t, int64(1003), done.CompletedAtMs)
}

// --- EventNotifier ---

type mockEventNotifier struct {
	started   []*TaskEvent
	completed []*TaskEvent
}

func (m *mockEventNotifier) NotifyTaskStarted(event *TaskEvent) {
	m.started = append(m.started, event)
}
func (m *mockEventNotifier) NotifyTaskCompleted(event *TaskEvent) {
	m.completed = append(m.completed, event)
}

func TestSetEventNotifier(t *testing.T) {
	s := New(Config{HeartbeatTTL: 30 * time.Second})
	defer s.Stop()

	assert.Nil(t, s.eventNotifier)

	notifier := &mockEventNotifier{}
	s.SetEventNotifier(notifier)
	assert.NotNil(t, s.eventNotifier)
}

// --- Compile with event notifier (no worker, events on failure path) ---

func TestCompile_EventNotifier_NoWorker(t *testing.T) {
	s, _, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	notifier := &mockEventNotifier{}
	s.SetEventNotifier(notifier)

	// No workers registered; compile will fail at scheduler.Select
	resp, err := s.Compile(context.Background(), &pb.CompileRequest{
		TaskId:             "notified-task",
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "gcc",
	})
	require.NoError(t, err)
	assert.Equal(t, pb.TaskStatus_STATUS_FAILED, resp.Status)

	// No worker selected => no task started/completed events
	assert.Empty(t, notifier.started)
	assert.Empty(t, notifier.completed)
}

// --- Compile with a worker registered (worker unreachable) ---

func TestCompile_WorkerUnreachable(t *testing.T) {
	s, _, cleanup := setupTestServer(t, Config{
		Port:           0,
		HeartbeatTTL:   60 * time.Second,
		RequestTimeout: 2 * time.Second,
	})
	defer cleanup()

	notifier := &mockEventNotifier{}
	s.SetEventNotifier(notifier)

	// Register a worker pointing to a non-existent address
	s.registry.Add(&registry.WorkerInfo{
		ID:      "unreachable-worker",
		Address: "127.0.0.1:19999",
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp: &pb.CppCapability{
				Compilers: []string{"gcc"},
			},
		},
		MaxParallel: 4,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := s.Compile(ctx, &pb.CompileRequest{
		TaskId:             "unreachable-task",
		PreprocessedSource: []byte("int main() {}"),
		Compiler:           "gcc",
		CompilerArgs:       []string{"-O2", "-c"},
		SourceFilename:     "main.c",
		TargetArch:         pb.Architecture_ARCH_X86_64,
	})
	// An unreachable worker is an infrastructure failure, surfaced as an
	// Unavailable error (the client falls back to local compilation), not
	// as a compile error in a FAILED response.
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.True(t, workerfailure.Is(err), "err = %v", err)
	assert.Contains(t, err.Error(), "failed to connect to worker")

	// Task events should fire
	assert.Len(t, notifier.started, 1)
	assert.Equal(t, "unreachable-task", notifier.started[0].ID)
	assert.Equal(t, "unreachable-worker", notifier.started[0].WorkerID)

	assert.Len(t, notifier.completed, 1)
	assert.Equal(t, "failed", notifier.completed[0].Status)

	// Both events identify the compile for the dashboard; the store
	// replaces the row on each event, so the completion must repeat them.
	for _, ev := range []*TaskEvent{notifier.started[0], notifier.completed[0]} {
		assert.Equal(t, "main.c", ev.SourceFile)
		assert.Equal(t, "gcc -O2 -c", ev.Command)
	}
}

func TestCompileCommand(t *testing.T) {
	// "cc " + 2044 a's puts the 2-byte "é" across the byte-2048 cut.
	long := strings.Repeat("a", maxEventCommandLen-4) + "é"
	tests := []struct {
		name string
		req  *pb.CompileRequest
		want string
	}{
		{"compiler and args", &pb.CompileRequest{Compiler: "clang", CompilerArgs: []string{"-O2", "-c"}}, "clang -O2 -c"},
		{"no args", &pb.CompileRequest{Compiler: "gcc"}, "gcc"},
		{"empty", &pb.CompileRequest{}, ""},
		{"truncated on rune boundary", &pb.CompileRequest{Compiler: "cc", CompilerArgs: []string{long}}, "cc " + strings.Repeat("a", maxEventCommandLen-4) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := compileCommand(tt.req)
			assert.Equal(t, tt.want, got)
			assert.True(t, utf8.ValidString(got))
		})
	}
}

// TestBuild_Custom_BuilderCache verifies the per-builder result cache:
// the first build reaches the worker, an identical repeat is served
// from the cache without touching the worker again.
func TestBuild_Custom_BuilderCache(t *testing.T) {
	var workerCalls int32
	addr, workerCleanup := setupTestWorker(t, func(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
		atomic.AddInt32(&workerCalls, 1)
		return &pb.BuildResponse{
			Status:      pb.TaskStatus_STATUS_COMPLETED,
			ExitCode:    0,
			Stdout:      "fresh build",
			Artifacts:   []byte("artifact"),
			BuildTimeMs: 7,
		}, nil
	})
	defer workerCleanup()

	dir := t.TempDir()
	s, client, cleanup := setupTestServer(t, Config{
		Port:            0,
		HeartbeatTTL:    30 * time.Second,
		RequestTimeout:  30 * time.Second,
		BuilderCacheDir: dir,
	})
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "cached-worker",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch:            pb.Architecture_ARCH_X86_64,
			CustomBuilders:        []string{"demo"},
			CustomBuilderVersions: map[string]string{"demo": "hash-v1"},
		},
		MaxParallel: 2,
	}))

	buildReq := func(id string) *pb.BuildRequest {
		return &pb.BuildRequest{
			TaskId:        id,
			SourceHash:    "deadbeef",
			SourceArchive: []byte("fake-tar"),
			CustomBuilder: "demo",
		}
	}

	resp1, err := client.Build(context.Background(), buildReq("custom-cache-1"))
	require.NoError(t, err)
	require.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp1.Status)
	assert.False(t, resp1.FromCache)
	assert.Equal(t, int32(1), atomic.LoadInt32(&workerCalls))

	resp2, err := client.Build(context.Background(), buildReq("custom-cache-2"))
	require.NoError(t, err)
	require.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp2.Status)
	assert.True(t, resp2.FromCache, "identical repeat must be served from cache")
	assert.Equal(t, "fresh build", resp2.Stdout)
	assert.Equal(t, []byte("artifact"), resp2.Artifacts)
	assert.Equal(t, int32(1), atomic.LoadInt32(&workerCalls), "cached repeat must not reach the worker")
}

// TestBuild_Custom_BuilderCacheInvalidatedByVersion verifies that
// bumping the advertised builder version invalidates cached entries:
// the same source rebuilds through the worker after the builder
// changes.
func TestBuild_Custom_BuilderCacheInvalidatedByVersion(t *testing.T) {
	var workerCalls int32
	addr, workerCleanup := setupTestWorker(t, func(ctx context.Context, req *pb.BuildRequest) (*pb.BuildResponse, error) {
		atomic.AddInt32(&workerCalls, 1)
		return &pb.BuildResponse{
			Status:      pb.TaskStatus_STATUS_COMPLETED,
			ExitCode:    0,
			Stdout:      fmt.Sprintf("build #%d", atomic.LoadInt32(&workerCalls)),
			BuildTimeMs: 7,
		}, nil
	})
	defer workerCleanup()

	s, client, cleanup := setupTestServer(t, Config{
		Port:            0,
		HeartbeatTTL:    30 * time.Second,
		RequestTimeout:  30 * time.Second,
		BuilderCacheDir: t.TempDir(),
	})
	defer cleanup()

	info := &registry.WorkerInfo{
		ID:      "versioned-worker",
		Address: addr,
		Capabilities: &pb.WorkerCapabilities{
			NativeArch:            pb.Architecture_ARCH_X86_64,
			CustomBuilders:        []string{"demo"},
			CustomBuilderVersions: map[string]string{"demo": "hash-v1"},
		},
		MaxParallel: 2,
	}
	require.NoError(t, s.registry.Add(info))

	req := &pb.BuildRequest{
		TaskId:        "custom-versioned",
		SourceHash:    "cafe",
		SourceArchive: []byte("fake-tar"),
		CustomBuilder: "demo",
	}
	resp1, err := client.Build(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp1.Status)
	assert.False(t, resp1.FromCache)

	// Builder update on the worker: same id, new content hash.
	info.Capabilities.CustomBuilderVersions = map[string]string{"demo": "hash-v2"}
	require.NoError(t, s.registry.Add(info))

	resp2, err := client.Build(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp2.Status)
	assert.False(t, resp2.FromCache, "builder version bump must invalidate the cache")
	assert.Equal(t, "build #2", resp2.Stdout)
	assert.Equal(t, int32(2), atomic.LoadInt32(&workerCalls))
}

// TestCompile_ResourceExhaustedQueuesThenCompletes: the fast reselect
// budget can run dry while every selected worker rejects at its own
// admission control (registry lag under a burst). The task must enter
// the dispatch queue and complete once a slot frees — not fail with
// ResourceExhausted like the pre-backpressure behavior.
func TestCompile_ResourceExhaustedQueuesThenCompletes(t *testing.T) {
	var rejections atomic.Int32
	// Gate the worker's own admission control open after two rejects;
	// the coordinator releases admission when the compile finishes.
	workerLis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	workerSrv := grpc.NewServer()
	pb.RegisterBuildServiceServer(workerSrv, &mockWorkerBuildService{
		compileFn: func(ctx context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
			if rejections.Add(1) <= 2 {
				return nil, status.Error(codes.ResourceExhausted, "too many concurrent tasks")
			}
			return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte("obj")}, nil
		},
	})
	go func() { _ = workerSrv.Serve(workerLis) }()
	defer workerSrv.Stop()

	s, client, cleanup := setupTestServer(t, Config{
		Port:                 0,
		HeartbeatTTL:         30 * time.Second,
		RequestTimeout:       30 * time.Second,
		DispatchQueueTimeout: 5 * time.Second,
	})
	defer cleanup()

	require.NoError(t, s.registry.Add(&registry.WorkerInfo{
		ID:      "worker-queued-rx",
		Address: workerLis.Addr().String(),
		Capabilities: &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_X86_64,
			Cpp:        &pb.CppCapability{Compilers: []string{"gcc"}},
		},
		MaxParallel: 8,
	}))

	done := make(chan *pb.CompileResponse, 1)
	go func() {
		resp, err := client.Compile(context.Background(), &pb.CompileRequest{
			TaskId:             "task-rx-queued",
			PreprocessedSource: []byte("int main() {}"),
			Compiler:           "gcc",
		})
		require.NoError(t, err)
		done <- resp
	}()

	resp := <-done
	assert.Equal(t, pb.TaskStatus_STATUS_COMPLETED, resp.Status,
		"task rejected at worker capacity must queue and complete, got stderr: %s", resp.Stderr)
	assert.GreaterOrEqual(t, rejections.Load(), int32(3), "worker must have been retried after queueing")
	assert.Equal(t, int64(0), atomic.LoadInt64(&s.queuedCompiles), "queue admission must be released")
}

// TestWorkerSupportsUnity: platform filter plus editor-version matching —
// a request that pins a version must only land on workers advertising it.
func TestWorkerSupportsUnity(t *testing.T) {
	workerWith := func(caps *pb.WorkerCapabilities) *registry.WorkerInfo {
		return &registry.WorkerInfo{ID: "w1", Capabilities: caps}
	}
	unityCaps := func(versions []string, targets []pb.TargetPlatform) *pb.WorkerCapabilities {
		return &pb.WorkerCapabilities{Unity: &pb.UnityCapability{Versions: versions, BuildTargets: targets}}
	}

	tests := []struct {
		name     string
		worker   *registry.WorkerInfo
		platform pb.TargetPlatform
		version  string
		want     bool
	}{
		{"nil worker", nil, pb.TargetPlatform_PLATFORM_ANDROID, "", false},
		{"no unity capability", workerWith(&pb.WorkerCapabilities{}), pb.TargetPlatform_PLATFORM_ANDROID, "", false},
		{"version match", workerWith(unityCaps([]string{"6000.0.32f1"}, []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID})), pb.TargetPlatform_PLATFORM_ANDROID, "6000.0.32f1", true},
		{"version mismatch", workerWith(unityCaps([]string{"2022.3.1f1"}, []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID})), pb.TargetPlatform_PLATFORM_ANDROID, "6000.0.32f1", false},
		{"version pinned but worker lists none", workerWith(unityCaps(nil, []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID})), pb.TargetPlatform_PLATFORM_ANDROID, "6000.0.32f1", true},
		{"platform match without version", workerWith(unityCaps([]string{"6000.0.32f1"}, []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_ANDROID})), pb.TargetPlatform_PLATFORM_ANDROID, "", true},
		{"platform mismatch", workerWith(unityCaps([]string{"6000.0.32f1"}, []pb.TargetPlatform{pb.TargetPlatform_PLATFORM_IOS})), pb.TargetPlatform_PLATFORM_ANDROID, "", false},
		{"empty targets accepts any platform", workerWith(unityCaps([]string{"6000.0.32f1"}, nil)), pb.TargetPlatform_PLATFORM_WINDOWS, "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, workerSupportsUnity(tt.worker, tt.platform, tt.version))
		})
	}
}

func TestBuild_DistributedUnityRequiresCapableEditor(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{HeartbeatTTL: time.Minute, RequestTimeout: time.Second})
	defer cleanup()
	req := &pb.BuildRequest{TaskId: "unity-routing", BuildId: "session", BuildType: pb.BuildType_BUILD_TYPE_UNITY,
		TargetPlatform: pb.TargetPlatform_PLATFORM_LINUX, SourceArchive: []byte("project"), SourceHash: "abc123",
		Config: &pb.BuildRequest_UnityConfig{UnityConfig: &pb.UnityConfig{BuildMethod: "BuildScript.Build", ScriptingBackend: "il2cpp", DistributedIl2Cpp: true}},
	}
	if err := s.registry.Add(&registry.WorkerInfo{ID: "ordinary-editor", Address: "127.0.0.1:1", MaxParallel: 2,
		Capabilities: &pb.WorkerCapabilities{Unity: &pb.UnityCapability{BuildTargets: []pb.TargetPlatform{req.TargetPlatform}}}}); err != nil {
		t.Fatal(err)
	}
	resp, err := client.Build(context.Background(), req)
	if err != nil || resp.GetStatus() != pb.TaskStatus_STATUS_FAILED || !strings.Contains(resp.GetStderr(), "no worker") {
		t.Fatalf("ordinary editor: %v, %v", resp, err)
	}
	addr, stop := setupTestWorker(t, func(ctx context.Context, forwarded *pb.BuildRequest) (*pb.BuildResponse, error) {
		if !forwarded.GetUnityConfig().GetDistributedIl2Cpp() || forwarded.BuildId != req.BuildId {
			return nil, status.Error(codes.InvalidArgument, "lost distributed build context")
		}
		return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED}, nil
	})
	defer stop()
	if err := s.registry.Add(&registry.WorkerInfo{ID: "pilot-editor", Address: addr, MaxParallel: 1, Capabilities: &pb.WorkerCapabilities{Unity: &pb.UnityCapability{DistributedIl2Cpp: true, BuildTargets: []pb.TargetPlatform{req.TargetPlatform}}}}); err != nil {
		t.Fatal(err)
	}
	resp, err = client.Build(context.Background(), req)
	if err != nil || resp.GetStatus() != pb.TaskStatus_STATUS_COMPLETED {
		t.Fatalf("pilot editor: %v, %v", resp, err)
	}
}
