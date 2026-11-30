package server

import (
	"testing"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

func TestRefreshCapabilities(t *testing.T) {
	s := &Server{capabilities: &pb.WorkerCapabilities{
		WorkerId: "w1", Version: "1.2.3", DockerAvailable: true, NativeArch: pb.Architecture_ARCH_ARM64,
		Cpp: &pb.CppCapability{Compilers: []string{"gcc"}},
	}}
	advertised := s.Capabilities() // main.go keeps this pointer

	// Fresh detection as capability.Detect returns it: no identity fields.
	detected := func(compilers ...string) *pb.WorkerCapabilities {
		return &pb.WorkerCapabilities{
			NativeArch: pb.Architecture_ARCH_ARM64,
			Cpp:        &pb.CppCapability{Compilers: compilers},
		}
	}

	if s.refreshCapabilities(detected("gcc")) {
		t.Fatal("unchanged toolchains reported as changed")
	}

	if !s.refreshCapabilities(detected("gcc", "clang")) {
		t.Fatal("a newly installed compiler was not reported")
	}
	snap := s.CapabilitiesSnapshot()
	if got := snap.GetCpp().GetCompilers(); len(got) != 2 {
		t.Fatalf("compilers = %v", got)
	}
	// Identity set by main and hardware the executors were built for stay.
	if snap.WorkerId != "w1" || snap.Version != "1.2.3" || !snap.DockerAvailable {
		t.Fatalf("refresh dropped startup fields: %+v", snap)
	}
	if advertised.GetCpp().GetCompilers()[1] != "clang" {
		t.Fatal("the pointer from Capabilities() was not updated")
	}

	// The snapshot is a copy: changing it does not touch the server.
	snap.Cpp.Compilers[0] = "mutated"
	if s.CapabilitiesSnapshot().GetCpp().GetCompilers()[0] != "gcc" {
		t.Fatal("snapshot aliases the server's capabilities")
	}
}
