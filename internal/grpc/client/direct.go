package client

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// directState is the client's side of direct compiles: connections to the
// workers it sends sources to, and what it learned about reaching them.
type directState struct {
	// unsupported is set once the coordinator turned out to predate
	// CompileDirect; later compiles go through it directly.
	unsupported atomic.Bool
	// buildUnsupported is the same for BuildDirect (project builds).
	buildUnsupported atomic.Bool

	mu      sync.Mutex
	workers map[string]*grpc.ClientConn
	// unreachable are worker addresses this client could not connect to
	// (NAT, firewall), with when: their attempts are relayed through the
	// coordinator without trying again for unreachableFor.
	unreachable map[string]time.Time
}

// unreachableFor is how long a worker this client could not reach is
// relayed to without trying it again.
const unreachableFor = time.Minute

// compileDirect runs one compile with the coordinator scheduling and this
// client sending the source to the scheduled worker itself. The
// coordinator's dispatch loop drives it: each assignment names a worker,
// the client runs the compile there and reports the outcome without the
// object file, until the final directive names the attempt to keep.
func (c *Client) compileDirect(ctx context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.client.CompileDirect(ctx)
	if err != nil {
		return nil, err
	}
	if err := stream.Send(&pb.DirectCompileMessage{Msg: &pb.DirectCompileMessage_Start{Start: directStart(req)}}); err != nil {
		return nil, recvError(stream, err)
	}

	// The full responses (with object files) of the attempts run so far.
	results := map[int32]*pb.CompileResponse{}
	for {
		d, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		if f := d.GetFinal(); f != nil {
			_ = stream.CloseSend()
			return finalResponse(f, results), nil
		}
		a := d.GetAssign()
		if a == nil {
			return nil, status.Error(codes.Internal, "unexpected direct compile directive")
		}
		msg, won := c.runAssignment(ctx, req, a, results)
		if won != nil {
			// The local hedge finished first: tell the coordinator and
			// keep it, without waiting for the final directive.
			_ = stream.Send(msg)
			return won, nil
		}
		if err := stream.Send(msg); err != nil {
			return nil, recvError(stream, err)
		}
	}
}

// runAssignment compiles on the assigned worker and returns the message
// reporting it: the result, or a relay request when the worker cannot be
// reached from here. When the assignment allows hedging and ctx carries a
// LocalHedge that finishes first, won is its response and the message
// reports the attempt as hedged.
func (c *Client) runAssignment(ctx context.Context, req *pb.CompileRequest, a *pb.DirectAssignment, results map[int32]*pb.CompileResponse) (msg *pb.DirectCompileMessage, won *pb.CompileResponse) {
	req.Lease = a.GetLease()
	relay := func() *pb.DirectCompileMessage {
		return &pb.DirectCompileMessage{Msg: &pb.DirectCompileMessage_Relay{Relay: &pb.DirectAttemptRelay{
			Attempt: a.GetAttempt(), Request: req,
		}}}
	}
	if c.direct.isUnreachable(a.GetWorkerAddress()) {
		return relay(), nil
	}
	conn, err := c.direct.conn(a.GetWorkerAddress(), c.dialOpts)
	if err != nil {
		c.direct.markUnreachable(a.GetWorkerAddress())
		return relay(), nil
	}

	call := func(ctx context.Context) (*pb.CompileResponse, error) {
		return pb.NewBuildServiceClient(conn).Compile(ctx, req)
	}
	after := time.Duration(a.GetHedgeAfterMs()) * time.Millisecond
	won, resp, err := raceHedge(ctx, after, call, localHedgeFrom(ctx))
	if won != nil {
		return &pb.DirectCompileMessage{Msg: &pb.DirectCompileMessage_Result{Result: &pb.DirectAttemptResult{
			Attempt:      a.GetAttempt(),
			ErrorCode:    int32(codes.Canceled),
			ErrorMessage: hedgedMessage,
		}}}, won
	}
	if status.Code(err) == codes.Unavailable && ctx.Err() == nil {
		// Not reachable from this client, or gone. Either way the
		// coordinator can tell: it forwards the request itself and fails
		// over if the worker is really down.
		c.direct.markUnreachable(a.GetWorkerAddress())
		return relay(), nil
	}
	result := &pb.DirectAttemptResult{Attempt: a.GetAttempt()}
	if err != nil {
		st := status.Convert(err)
		result.ErrorCode, result.ErrorMessage = int32(st.Code()), st.Message()
	} else {
		results[a.GetAttempt()] = resp
		result.Response = withoutObject(resp)
	}
	return &pb.DirectCompileMessage{Msg: &pb.DirectCompileMessage_Result{Result: result}}, nil
}

// directStart is the opening message: the request without its source.
func directStart(req *pb.CompileRequest) *pb.DirectCompileStart {
	meta := &pb.CompileRequest{
		TaskId:           req.TaskId,
		SourceHash:       req.SourceHash,
		CompilerArgs:     req.CompilerArgs,
		Compiler:         req.Compiler,
		CompilerVersion:  req.CompilerVersion,
		TargetArch:       req.TargetArch,
		DockerImage:      req.DockerImage,
		TimeoutSeconds:   req.TimeoutSeconds,
		ClientOs:         req.ClientOs,
		ClientArch:       req.ClientArch,
		BuildId:          req.BuildId,
		CompilerIdentity: req.CompilerIdentity,
		SourceFilename:   req.SourceFilename,
		IncludePaths:     req.IncludePaths,
	}
	return &pb.DirectCompileStart{
		Request:           meta,
		PreprocessedBytes: int64(len(req.PreprocessedSource)),
		RawSourceBytes:    int64(len(req.RawSource)),
	}
}

// withoutObject copies a worker response for the coordinator, leaving out
// the object file, which stays with the client.
func withoutObject(r *pb.CompileResponse) *pb.CompileResponse {
	return &pb.CompileResponse{
		Status:            r.Status,
		ExitCode:          r.ExitCode,
		Stdout:            r.Stdout,
		Stderr:            r.Stderr,
		CompilationTimeMs: r.CompilationTimeMs,
		QueueTimeMs:       r.QueueTimeMs,
		WorkerId:          r.WorkerId,
		FromCache:         r.FromCache,
	}
}

// finalResponse is the compile's outcome: the coordinator's final metadata
// with the object file of the attempt it settled on.
func finalResponse(f *pb.DirectCompileFinal, results map[int32]*pb.CompileResponse) *pb.CompileResponse {
	resp := f.GetResponse()
	if resp == nil {
		resp = &pb.CompileResponse{Status: pb.TaskStatus_STATUS_FAILED, ExitCode: 1, Stderr: "coordinator sent no response"}
	}
	if len(resp.ObjectFile) == 0 {
		if r, ok := results[f.GetAttempt()]; ok {
			resp.ObjectFile = r.ObjectFile
		}
	}
	return resp
}

// recvError returns the stream's real error after a failed Send: gRPC
// reports a broken stream as io.EOF on Send and the cause on Recv.
func recvError(stream pb.BuildService_CompileDirectClient, sendErr error) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	return sendErr
}

func (d *directState) conn(addr string, opts []grpc.DialOption) (*grpc.ClientConn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if conn, ok := d.workers[addr]; ok {
		return conn, nil
	}
	if addr == "" {
		return nil, errors.New("assignment has no worker address")
	}
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to worker %s: %w", addr, err)
	}
	if d.workers == nil {
		d.workers = map[string]*grpc.ClientConn{}
	}
	d.workers[addr] = conn
	return conn, nil
}

func (d *directState) isUnreachable(addr string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.unreachable[addr]
	if ok && time.Since(at) > unreachableFor {
		delete(d.unreachable, addr)
		return false
	}
	return ok
}

func (d *directState) markUnreachable(addr string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unreachable == nil {
		d.unreachable = map[string]time.Time{}
	}
	d.unreachable[addr] = time.Now()
}

func (d *directState) closeWorkers() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for addr, conn := range d.workers {
		_ = conn.Close()
		delete(d.workers, addr)
	}
}
