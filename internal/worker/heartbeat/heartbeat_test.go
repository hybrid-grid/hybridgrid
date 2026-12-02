package heartbeat

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

type fakeCoordinator struct {
	mu         sync.Mutex
	handshakes []*pb.HandshakeRequest
	heartbeats int
	// heartbeat answers each Heartbeat call.
	heartbeat func() (*pb.HeartbeatResponse, error)
}

func (f *fakeCoordinator) Handshake(_ context.Context, req *pb.HandshakeRequest) (*pb.HandshakeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handshakes = append(f.handshakes, req)
	return &pb.HandshakeResponse{Accepted: true}, nil
}

func (f *fakeCoordinator) Heartbeat(context.Context, string) (*pb.HeartbeatResponse, error) {
	f.mu.Lock()
	f.heartbeats++
	f.mu.Unlock()
	return f.heartbeat()
}

func (f *fakeCoordinator) counts() (handshakes, heartbeats int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.handshakes), f.heartbeats
}

func (f *fakeCoordinator) lastHandshake() *pb.HandshakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handshakes[len(f.handshakes)-1]
}

type fakeWorker struct {
	compiler atomic.Value // string
	changed  atomic.Bool
}

func (w *fakeWorker) CapabilitiesSnapshot() *pb.WorkerCapabilities {
	c, _ := w.compiler.Load().(string)
	return &pb.WorkerCapabilities{WorkerId: "w1", Cpp: &pb.CppCapability{Compilers: []string{c}}}
}

func (w *fakeWorker) RefreshCapabilities() bool { return w.changed.Swap(false) }

// runFor runs the loop with a 10ms heartbeat until cond holds or a second passes.
func runFor(t *testing.T, c *fakeCoordinator, w Worker, refresh time.Duration, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Run(ctx, Config{Coordinator: c, Worker: w, WorkerID: "w1", Address: "a:1", Interval: 10 * time.Millisecond, RefreshEvery: refresh})
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if !cond() {
		t.Fatal("condition not reached within a second")
	}
}

func TestRun_SendsSmallHeartbeats(t *testing.T) {
	c := &fakeCoordinator{heartbeat: func() (*pb.HeartbeatResponse, error) { return &pb.HeartbeatResponse{}, nil }}
	runFor(t, c, &fakeWorker{}, 0, func() bool { _, hb := c.counts(); return hb >= 3 })
	if hs, _ := c.counts(); hs != 0 {
		t.Fatalf("%d handshakes sent while heartbeats succeed", hs)
	}
}

func TestRun_ReregistersWhenCoordinatorLostWorker(t *testing.T) {
	c := &fakeCoordinator{heartbeat: func() (*pb.HeartbeatResponse, error) { return &pb.HeartbeatResponse{Reregister: true}, nil }}
	runFor(t, c, &fakeWorker{}, 0, func() bool { hs, _ := c.counts(); return hs >= 1 })
	if req := c.lastHandshake(); req.GetWorkerAddress() != "a:1" || req.GetCapabilities().GetWorkerId() != "w1" {
		t.Fatalf("re-registration = %+v", req)
	}
}

func TestRun_FallsBackToHandshakeOnOldCoordinator(t *testing.T) {
	c := &fakeCoordinator{heartbeat: func() (*pb.HeartbeatResponse, error) {
		return nil, status.Error(codes.Unimplemented, "unknown method Heartbeat")
	}}
	runFor(t, c, &fakeWorker{}, 0, func() bool { hs, _ := c.counts(); return hs >= 3 })
	if _, hb := c.counts(); hb != 1 {
		t.Fatalf("Heartbeat tried %d times; an old coordinator must be detected once", hb)
	}
}

func TestRun_ReregistersWhenToolchainsChange(t *testing.T) {
	c := &fakeCoordinator{heartbeat: func() (*pb.HeartbeatResponse, error) { return &pb.HeartbeatResponse{}, nil }}
	w := &fakeWorker{}
	w.compiler.Store("gcc-14")
	w.changed.Store(true)
	runFor(t, c, w, 10*time.Millisecond, func() bool { hs, _ := c.counts(); return hs >= 1 })
	if got := c.lastHandshake().GetCapabilities().GetCpp().GetCompilers(); len(got) != 1 || got[0] != "gcc-14" {
		t.Fatalf("handshake advertised %v, want the refreshed toolchain", got)
	}
}

func TestRun_FailedHeartbeatKeepsGoing(t *testing.T) {
	var n atomic.Int32
	c := &fakeCoordinator{heartbeat: func() (*pb.HeartbeatResponse, error) {
		if n.Add(1) <= 2 {
			return nil, status.Error(codes.Unavailable, "coordinator restarting")
		}
		return &pb.HeartbeatResponse{}, nil
	}}
	runFor(t, c, &fakeWorker{}, 0, func() bool { _, hb := c.counts(); return hb >= 4 })
}

func TestRun_AppliesAndClearsUsagePolicy(t *testing.T) {
	var calls int
	coordinator := &fakeCoordinator{heartbeat: func() (*pb.HeartbeatResponse, error) {
		calls++
		resp := &pb.HeartbeatResponse{}
		if calls == 1 {
			resp.UsagePolicy = &pb.WorkerUsagePolicy{LimitPercent: 80}
		}
		return resp, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var applied []*pb.WorkerUsagePolicy
	Run(ctx, Config{
		Coordinator: coordinator,
		Worker:      &fakeWorker{},
		WorkerID:    "w1",
		Interval:    time.Millisecond,
		ApplyUsagePolicy: func(policy *pb.WorkerUsagePolicy) {
			applied = append(applied, policy)
			if len(applied) == 2 {
				cancel()
			}
		},
	})
	if len(applied) < 2 || applied[0].GetLimitPercent() != 80 || applied[1] != nil {
		t.Fatalf("applied settings = %v, want the override followed by local settings", applied)
	}
}
