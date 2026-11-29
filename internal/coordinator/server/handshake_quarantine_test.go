package server

import (
	"context"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

func TestHandshake_RepeatDoesNotLiftQuarantine(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 15 * time.Second})
	defer cleanup()
	ctx := context.Background()
	caps := func(gcc string) *pb.WorkerCapabilities {
		return &pb.WorkerCapabilities{
			WorkerId: "w1", Hostname: "h", Os: "linux", CpuCores: 4,
			Cpp: &pb.CppCapability{Compilers: []string{gcc}},
		}
	}
	handshake := func(c *pb.WorkerCapabilities) {
		t.Helper()
		if _, err := client.Handshake(ctx, &pb.HandshakeRequest{Capabilities: c, WorkerAddress: "127.0.0.1:1"}); err != nil {
			t.Fatal(err)
		}
	}
	quarantine := func() {
		t.Helper()
		for i := 0; i < quarantineThreshold; i++ {
			s.quarantine.recordVerdict("w1", func() bool { return true })
		}
		if !s.quarantine.isQuarantined("w1") {
			t.Fatal("setup: worker not quarantined")
		}
	}

	handshake(caps("gcc"))
	quarantine()

	// Workers predating the Heartbeat RPC re-send the same handshake as
	// their heartbeat; that must not cut the quarantine short.
	handshake(caps("gcc"))
	if !s.quarantine.isQuarantined("w1") {
		t.Fatal("an unchanged re-handshake lifted the quarantine")
	}

	// A worker that comes back with a different toolchain is judged afresh.
	handshake(caps("gcc-14"))
	if s.quarantine.isQuarantined("w1") {
		t.Fatal("a handshake with changed capabilities kept the quarantine")
	}
	if w, _ := s.registry.Get("w1"); w.Capabilities.GetCpp().GetCompilers()[0] != "gcc-14" {
		t.Fatal("changed capabilities were not stored")
	}
}
