package client

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// oldCoordinator implements Compile but predates CompileDirect.
type oldCoordinator struct {
	pb.UnimplementedBuildServiceServer
	compiles atomic.Int32
}

func (o *oldCoordinator) Compile(context.Context, *pb.CompileRequest) (*pb.CompileResponse, error) {
	o.compiles.Add(1)
	return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte("proxied")}, nil
}

func serveOld(t *testing.T) (*oldCoordinator, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	o := &oldCoordinator{}
	pb.RegisterBuildServiceServer(srv, o)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return o, lis.Addr().String()
}

func TestCompile_FallsBackToProxyOnOldCoordinator(t *testing.T) {
	o, addr := serveOld(t)
	c, err := New(Config{Address: addr, Insecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	for i := 0; i < 2; i++ {
		resp, err := c.Compile(context.Background(), &pb.CompileRequest{TaskId: "t", PreprocessedSource: []byte("int x;")})
		if err != nil {
			t.Fatal(err)
		}
		if string(resp.ObjectFile) != "proxied" {
			t.Fatalf("object = %q", resp.ObjectFile)
		}
	}
	if !c.direct.unsupported.Load() {
		t.Fatal("an old coordinator was not remembered")
	}
	if n := o.compiles.Load(); n != 2 {
		t.Fatalf("proxied compiles = %d, want 2", n)
	}
}

func TestDirectStart_LeavesSourceOut(t *testing.T) {
	req := &pb.CompileRequest{
		TaskId: "t", Compiler: "gcc", PreprocessedSource: make([]byte, 100), RawSource: make([]byte, 7),
		IncludeFiles: map[string][]byte{"a.h": []byte("x")}, SourceFilename: "a.c",
	}
	start := directStart(req)
	m := start.GetRequest()
	if len(m.PreprocessedSource) != 0 || len(m.RawSource) != 0 || len(m.IncludeFiles) != 0 {
		t.Fatal("start message carries source")
	}
	if start.PreprocessedBytes != 100 || start.RawSourceBytes != 7 || m.TaskId != "t" || m.SourceFilename != "a.c" {
		t.Fatalf("start = %+v", start)
	}
}

func TestFinalResponse_PicksTheSettledAttempt(t *testing.T) {
	results := map[int32]*pb.CompileResponse{
		1: {ObjectFile: []byte("first")},
		2: {ObjectFile: []byte("second")},
	}
	got := finalResponse(&pb.DirectCompileFinal{Attempt: 1, Response: &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED}}, results)
	if string(got.ObjectFile) != "first" {
		t.Fatalf("object = %q, want attempt 1's", got.ObjectFile)
	}
	// A relayed attempt's object comes in the final response itself.
	got = finalResponse(&pb.DirectCompileFinal{Attempt: 3, Response: &pb.CompileResponse{ObjectFile: []byte("relayed")}}, results)
	if string(got.ObjectFile) != "relayed" {
		t.Fatalf("object = %q", got.ObjectFile)
	}
}
