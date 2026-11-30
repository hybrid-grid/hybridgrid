package server

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

func TestHeartbeat(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 15 * time.Second})
	defer cleanup()
	addFlutterWorker(t, s, "w1", "127.0.0.1:1")
	ctx := context.Background()

	resp, err := client.Heartbeat(ctx, &pb.HeartbeatRequest{WorkerId: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Reregister {
		t.Fatal("a registered worker was told to re-register")
	}
	if resp.HeartbeatIntervalSeconds != 5 {
		t.Fatalf("interval = %ds, want a third of the 15s TTL", resp.HeartbeatIntervalSeconds)
	}

	// A worker marked unreachable is revived by its heartbeat.
	if err := s.registry.UpdateState("w1", registry.WorkerStateUnhealthy); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Heartbeat(ctx, &pb.HeartbeatRequest{WorkerId: "w1"}); err != nil {
		t.Fatal(err)
	}
	if w, _ := s.registry.Get("w1"); w.State == registry.WorkerStateUnhealthy {
		t.Fatal("heartbeat did not revive the worker")
	}

	// The coordinator restarted and forgot the worker.
	resp, err = client.Heartbeat(ctx, &pb.HeartbeatRequest{WorkerId: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Reregister {
		t.Fatal("an unknown worker was not told to re-register")
	}

	if _, err := client.Heartbeat(ctx, &pb.HeartbeatRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty worker id: err = %v, want InvalidArgument", err)
	}
}

func TestHeartbeat_RequiresToken(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 15 * time.Second, AuthToken: "secret"})
	defer cleanup()
	addFlutterWorker(t, s, "w1", "127.0.0.1:1")

	_, err := client.Heartbeat(context.Background(), &pb.HeartbeatRequest{WorkerId: "w1", AuthToken: "wrong"})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("err = %v, want Unauthenticated", err)
	}
	if _, err := client.Heartbeat(context.Background(), &pb.HeartbeatRequest{WorkerId: "w1", AuthToken: "secret"}); err != nil {
		t.Fatal(err)
	}
}
