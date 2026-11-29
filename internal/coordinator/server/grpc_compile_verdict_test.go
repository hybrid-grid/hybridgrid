package server

import (
	"context"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// The verdict also feeds the circuit breaker, so schedulers that do consult
// circuit state (p2c here) skip the worker too.
func TestCompile_RetryVerdictsOpenCircuit(t *testing.T) {
	s, client, _ := failoverServerWith(t, "p2c")
	a := failingWorker(t, "toolchain mismatch")
	b := startFailoverWorker(t, nil)
	registerWorker(t, s, "worker-a", a.addr, 64)
	registerWorker(t, s, "worker-b", b.addr, 64)
	preferIdle(t, s, "worker-b")

	for i := 0; i < 3; i++ {
		resp, err := client.Compile(context.Background(), compileRequest("task-circuit-verdict-"+string(rune('a'+i))))
		if err != nil || resp.Status != pb.TaskStatus_STATUS_COMPLETED {
			t.Fatalf("compile %d: resp=%v err=%v", i, resp, err)
		}
	}
	if !s.circuitManager.IsOpen("worker-a") {
		t.Errorf("circuit for worker A = %v, want open after 3 failed-here-succeeded-elsewhere verdicts", s.circuitManager.GetState("worker-a"))
	}
	if s.circuitManager.IsOpen("worker-b") {
		t.Error("circuit for worker B is open")
	}
}

func TestHandshake_ReleasesQuarantine(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer s.Stop()
	registerWorker(t, s, "worker-a", "127.0.0.1:1", 8)
	s.quarantine.until["worker-a"] = time.Now().Add(time.Hour)

	_, err := s.Handshake(context.Background(), &pb.HandshakeRequest{
		WorkerAddress: "127.0.0.1:1",
		Capabilities:  &pb.WorkerCapabilities{WorkerId: "worker-a", Cpp: &pb.CppCapability{Compilers: []string{"gcc"}}},
	})
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	if s.quarantine.isQuarantined("worker-a") {
		t.Error("worker is still quarantined after re-registering")
	}
}
