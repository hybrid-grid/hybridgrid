package build

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/compiler"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
	"github.com/h3nr1-d14z/hybridgrid/internal/toolchain"
)

func fakeProbe(id toolchain.Identity, err error, calls *atomic.Int32) func(context.Context, string, string) (toolchain.Identity, error) {
	return func(_ context.Context, _ string, _ string) (toolchain.Identity, error) {
		calls.Add(1)
		return id, err
	}
}

func TestRemoteRequests_CarryCompilerIdentity(t *testing.T) {
	winlibs := toolchain.Identity{Family: toolchain.FamilyGCC, Version: "16.2.0", Target: "x86_64-w64-mingw32"}
	var calls atomic.Int32
	svc := &Service{probeIdentity: fakeProbe(winlibs, nil, &calls)}
	req := &Request{TaskID: "t", SourceFile: "src/a.c", Args: &compiler.ParsedArgs{Compiler: "gcc"},
		TargetArch: pb.Architecture_ARCH_X86_64, Timeout: time.Minute}

	pre := svc.newPreprocessedRequest(req, []byte("int x;"))
	got := pre.GetCompilerIdentity()
	if got.GetFamily() != "gcc" || got.GetVersion() != "16.2.0" || got.GetTarget() != "x86_64-w64-mingw32" {
		t.Errorf("preprocessed request identity = %v, want gcc 16.2.0 x86_64-w64-mingw32", got)
	}

	// Raw-source mode is compiled from scratch by the worker's own
	// toolchain, so it must not carry (and be filtered on) an identity.
	if raw := svc.newRawRequest(req, []byte("int x;"), nil); raw.GetCompilerIdentity() != nil {
		t.Errorf("raw request carries identity %v, want none", raw.GetCompilerIdentity())
	}
}

func TestRemoteRequest_NoIdentityWhenProbeFails(t *testing.T) {
	var calls atomic.Int32
	svc := &Service{probeIdentity: fakeProbe(toolchain.Identity{}, errors.New("no such compiler"), &calls)}
	req := &Request{TaskID: "t", SourceFile: "a.c", Args: &compiler.ParsedArgs{Compiler: "gcc"}}
	if got := svc.newPreprocessedRequest(req, nil).GetCompilerIdentity(); got != nil {
		t.Errorf("identity = %v, want nil so the coordinator does not filter", got)
	}
}

func TestRemotePreprocessed_IdentityReachesCoordinator(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	capture := &captureCompileServer{requests: make(chan *pb.CompileRequest, 1)}
	grpcServer := grpc.NewServer()
	pb.RegisterBuildServiceServer(grpcServer, capture)
	go func() { _ = grpcServer.Serve(listener) }()
	defer grpcServer.Stop()
	grpcClient, err := client.New(client.Config{Address: listener.Addr().String(), Insecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer grpcClient.Close()

	var calls atomic.Int32
	svc := &Service{client: grpcClient, maxRetries: 1,
		probeIdentity: fakeProbe(toolchain.Identity{Family: toolchain.FamilyClang, Version: "17.0.6", Target: "x86_64-pc-linux-gnu"}, nil, &calls)}
	req := &Request{TaskID: "task", SourceFile: "source.c", Args: &compiler.ParsedArgs{Compiler: "clang"},
		TargetArch: pb.Architecture_ARCH_X86_64, Timeout: time.Second}
	if _, err := svc.compileRemotePreprocessed(context.Background(), req, []byte("int x;")); err != nil {
		t.Fatal(err)
	}
	got := (<-capture.requests).GetCompilerIdentity()
	if got.GetFamily() != "clang" || got.GetVersion() != "17.0.6" {
		t.Errorf("identity on the wire = %v, want clang 17.0.6", got)
	}
}
