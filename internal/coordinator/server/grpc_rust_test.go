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

const testRustc = "rustc 1.99.0 (abc 2026-01-01)\nhost: aarch64-apple-darwin"

func rustcRequest(taskID string) *pb.BuildRequest {
	return &pb.BuildRequest{
		TaskId:    taskID,
		BuildType: pb.BuildType_BUILD_TYPE_RUST,
		Config: &pb.BuildRequest_RustConfig{RustConfig: &pb.RustConfig{
			RustcArgs: []string{"src/lib.rs"}, Cwd: "/p", OutDir: "/p/o", RustcVersion: testRustc,
		}},
	}
}

func addRustWorker(t *testing.T, s *Server, id, addr, version string) {
	t.Helper()
	if err := s.registry.Add(&registry.WorkerInfo{
		ID: id, Address: addr, MaxParallel: 4,
		Capabilities: &pb.WorkerCapabilities{WorkerId: id, Rust: &pb.RustCapability{VersionVerbose: version}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRustBuild_OnlyOnTheSameRustc(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second, DispatchQueueTimeout: 30 * time.Second})
	defer cleanup()
	other, stopOther := setupTestWorker(t, func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error) {
		t.Error("task sent to a worker with another rustc")
		return nil, nil
	})
	defer stopOther()
	addRustWorker(t, s, "old-rustc", other, "rustc 1.80.0 (old)")

	// No matching worker: fail at once (the wrapper compiles locally)
	// instead of waiting out the dispatch queue.
	start := time.Now()
	_, err := client.Build(context.Background(), rustcRequest("r1"))
	if status.Code(err) != codes.Unavailable || time.Since(start) > 5*time.Second {
		t.Fatalf("no match: %v after %v", err, time.Since(start))
	}

	same, stopSame := setupTestWorker(t, func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error) {
		return &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED}, nil
	})
	defer stopSame()
	addRustWorker(t, s, "same-rustc", same, testRustc)
	resp, err := client.Build(context.Background(), rustcRequest("r2"))
	if err != nil || resp.WorkerId != "same-rustc" {
		t.Fatalf("match: %v %+v", err, resp)
	}
}

func TestRustBuild_WorkerErrorsReachTheWrapper(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	addr, stop := setupTestWorker(t, func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error) {
		return nil, status.Error(codes.FailedPrecondition, "rustc version mismatch")
	})
	defer stop()
	addRustWorker(t, s, "w", addr, testRustc)
	if _, err := client.Build(context.Background(), rustcRequest("r1")); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("err = %v, want the worker's FailedPrecondition", err)
	}
}
