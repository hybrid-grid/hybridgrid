package server

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// Direct compile separates the control plane from the data plane: the
// coordinator still makes every decision (selection, failover, the compile
// error retry, quarantine, scheduler rewards, task log, events), but the
// source and the object file travel between the client and the worker, not
// through the coordinator. Only the few hundred bytes of each decision and
// result cross the CompileDirect stream:
//
//	client -> start{request without source, sizes}
//	       <- assign{attempt 1, worker, address, lease}
//	client -> worker: Compile(full request + lease)
//	client -> result{attempt 1, response without object}
//	       <- assign{attempt 2, ...}          (failover or compile error retry)
//	       <- final{attempt n, response}      (the object of attempt n is kept)
//
// It plugs into the proxied dispatch loop at a single point, compileRun's
// forward step, so both modes share all scheduling behaviour. A client that
// cannot reach the assigned worker relays that attempt's request over the
// stream and the coordinator forwards it as in proxied mode.

// CompileDirect runs a compile whose source the client sends to the worker
// itself; see the comment above.
func (s *Server) CompileDirect(stream pb.BuildService_CompileDirectServer) error {
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	start := first.GetStart()
	if start == nil || start.GetRequest() == nil {
		return status.Error(codes.InvalidArgument, "first message must be start with a request")
	}
	req := start.GetRequest()
	// The source never travels this way; drop any the client sent anyway.
	req.PreprocessedSource, req.RawSource, req.IncludeFiles = nil, nil, nil
	sizes := sourceSizes{preprocessed: int(start.GetPreprocessedBytes()), raw: int(start.GetRawSourceBytes())}

	sess := &directSession{server: s, stream: stream, attemptOf: map[*pb.CompileResponse]int32{}}
	msgs := make(chan *pb.DirectCompileMessage)
	recvErr := make(chan error, 1)
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				recvErr <- err
				close(msgs)
				return
			}
			select {
			case msgs <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	sess.msgs, sess.recvErr = msgs, recvErr

	resp, err := s.compile(ctx, req, sizes, sess.forward)
	if err != nil {
		return err
	}
	return stream.Send(&pb.DirectCompileDirective{Msg: &pb.DirectCompileDirective_Final{Final: &pb.DirectCompileFinal{
		Attempt:  sess.attemptOf[resp],
		Response: resp,
	}}})
}

// directSession is one CompileDirect stream.
type directSession struct {
	server  *Server
	stream  pb.BuildService_CompileDirectServer
	msgs    <-chan *pb.DirectCompileMessage
	recvErr <-chan error
	attempt int32
	// attemptOf maps each attempt's response to its number, so the final
	// directive can name the attempt whose object the client keeps (the
	// compile error retry may settle on the first of two).
	attemptOf map[*pb.CompileResponse]int32
}

// forward is compileRun.forward for a direct compile: it assigns the attempt
// to the client and waits for the client to report it.
func (d *directSession) forward(ctx context.Context, st *compileRun) (*pb.CompileResponse, error) {
	d.attempt++
	n := d.attempt
	signed := d.server.signLease(st.req, st.worker)
	if err := d.stream.Send(&pb.DirectCompileDirective{Msg: &pb.DirectCompileDirective_Assign{Assign: &pb.DirectAssignment{
		Attempt:       n,
		WorkerId:      st.worker.ID,
		WorkerAddress: st.worker.Address,
		Lease:         signed,
		HedgeAfterMs:  d.server.hedgeAfter(st).Milliseconds(),
	}}}); err != nil {
		return nil, status.Errorf(codes.Canceled, "client gone: %v", err)
	}

	timer := time.NewTimer(d.server.compileTimeout(st.req) + directResultGrace)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, status.Error(codes.DeadlineExceeded, "client did not report the direct compile in time")
		case m, ok := <-d.msgs:
			if !ok {
				err := <-d.recvErr
				if errors.Is(err, io.EOF) {
					err = errors.New("client closed the stream")
				}
				return nil, status.Errorf(codes.Canceled, "client gone: %v", err)
			}
			switch {
			case m.GetResult() != nil && m.GetResult().GetAttempt() == n:
				st.transport = "direct"
				atomic.AddInt64(&d.server.directAttempts, 1)
				return d.recordResult(m.GetResult())
			case m.GetRelay() != nil && m.GetRelay().GetAttempt() == n:
				st.transport = "relay"
				atomic.AddInt64(&d.server.relayedAttempts, 1)
				return d.relay(ctx, st, m.GetRelay(), signed)
			default:
				log.Warn().Str("task_id", st.req.TaskId).Int32("attempt", n).
					Msg("Ignoring a direct compile message for another attempt")
			}
		}
	}
}

// recordResult turns the client's report into the attempt's outcome.
func (d *directSession) recordResult(r *pb.DirectAttemptResult) (*pb.CompileResponse, error) {
	if code := codes.Code(r.GetErrorCode()); code != codes.OK {
		return nil, status.Error(code, r.GetErrorMessage())
	}
	resp := r.GetResponse()
	if resp == nil {
		return nil, status.Error(codes.Internal, "direct compile result carries no response")
	}
	resp.ObjectFile = nil // stays with the client
	d.attemptOf[resp] = r.GetAttempt()
	return resp, nil
}

// relay forwards an attempt the client could not deliver itself.
func (d *directSession) relay(ctx context.Context, st *compileRun, r *pb.DirectAttemptRelay, signed string) (*pb.CompileResponse, error) {
	full := r.GetRequest()
	if full == nil || full.GetTaskId() != st.req.GetTaskId() {
		return nil, status.Error(codes.InvalidArgument, "relayed request does not match the compile")
	}
	full.Lease = signed
	st.m.RecordTransfer("upload", float64(uploadBytes(full)))
	resp, err := d.server.forwardCompile(ctx, st.worker, full)
	if resp != nil {
		d.attemptOf[resp] = r.GetAttempt()
	}
	return resp, err
}

// DirectStats reports how many attempts ran with the source sent straight
// to the worker and how many the client had to relay.
func (s *Server) DirectStats() (direct, relayed int64) {
	return atomic.LoadInt64(&s.directAttempts), atomic.LoadInt64(&s.relayedAttempts)
}
