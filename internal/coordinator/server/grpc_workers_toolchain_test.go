package server

import (
	"context"
	"reflect"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

func TestGetWorkerStatus_ReportsToolchains(t *testing.T) {
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer s.Stop()
	registerToolchainWorker(t, s, "worker-new", "127.0.0.1:1", "windows", 4, &gcc16)
	registerToolchainWorker(t, s, "worker-legacy", "127.0.0.1:2", "windows", 4, nil)

	resp, err := s.GetWorkerStatus(context.Background(), &pb.WorkerStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, w := range resp.Workers {
		got[w.WorkerId] = w.Toolchains
	}
	if want := []string{"gcc 16.2.0 x86_64-w64-mingw32"}; !reflect.DeepEqual(got["worker-new"], want) {
		t.Errorf("worker-new toolchains = %v, want %v", got["worker-new"], want)
	}
	if len(got["worker-legacy"]) != 0 {
		t.Errorf("worker-legacy toolchains = %v, want none", got["worker-legacy"])
	}
}

func TestCompilerLabels(t *testing.T) {
	cpp := &pb.CppCapability{
		Compilers: []string{"gcc", "g++", "clang", "cl.exe"},
		CompilerIdentities: []*pb.CompilerIdentity{
			{Name: "gcc", Family: "gcc", Version: "13.2.0", Target: "x86_64-linux-gnu"},
			{Name: "g++", Family: "gcc", Version: "13.2.0", Target: "x86_64-linux-gnu"},
		},
	}
	want := []string{"gcc 13.2.0", "g++ 13.2.0", "clang", "cl.exe"}
	if got := compilerLabels(cpp); !reflect.DeepEqual(got, want) {
		t.Errorf("compilerLabels = %v, want %v", got, want)
	}
	if got := toolchainSummaries(&pb.WorkerCapabilities{Cpp: cpp}); !reflect.DeepEqual(got, []string{"gcc 13.2.0 x86_64-linux-gnu"}) {
		t.Errorf("toolchainSummaries = %v, want one deduplicated entry", got)
	}
}
