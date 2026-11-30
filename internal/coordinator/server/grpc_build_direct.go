package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/artifacts"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/lease"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/validation"
)

// Direct project builds separate the control plane from the data plane for
// the archive builds (Flutter, Unity, tsc, rustc, plugin builders), as
// CompileDirect does for compiles. The coordinator still makes every
// decision: worker selection, queueing, failover, caching, the task log
// and events. The project travels from the client to the worker over the
// worker's RunBuild (only the files the worker lacks), and the outputs
// back the same way; neither passes through the coordinator.
//
//	client -> start{request without sources, manifest digest}
//	       <- assign{attempt 1, worker, address, lease}
//	client -> worker: RunBuild (sync, build, outputs)
//	client -> result{attempt 1, response without outputs}
//	       <- assign{attempt 2, ...}          (failover)
//	       <- final{attempt n, response}
//
// It plugs into the existing handlers at one point, runWorkerBuild, where
// they would forward the request to the worker; so every build type keeps
// its own selection, cache and failover rules. A cached result whose
// outputs a worker keeps is answered with where to fetch them.

type directBuildKey struct{}

// directBuild is one BuildDirect stream.
type directBuild struct {
	server  *Server
	stream  pb.BuildService_BuildDirectServer
	msgs    <-chan *pb.DirectBuildMessage
	recvErr <-chan error
	// digest is the project's content digest, from the client's manifest.
	digest string
	// refresh skips cached results: the client could not fetch one.
	refresh bool
	attempt int32
	// attemptOf maps each attempt's response to its number, so the final
	// directive names the attempt whose outputs the client keeps.
	attemptOf map[*pb.BuildResponse]int32
}

// directBuildFrom returns the direct build ctx belongs to, or nil.
func directBuildFrom(ctx context.Context) *directBuild {
	d, _ := ctx.Value(directBuildKey{}).(*directBuild)
	return d
}

// BuildDirect runs a project build whose sources the client sends to the
// worker itself; see the comment above.
func (s *Server) BuildDirect(stream pb.BuildService_BuildDirectServer) error {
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
	if req.GetTaskId() == "" {
		return status.Error(codes.InvalidArgument, "task_id required")
	}
	// The sources never travel this way; drop any the client sent anyway.
	req.SourceArchive, req.DepsArchive = nil, nil

	d := &directBuild{
		server:    s,
		stream:    stream,
		digest:    req.GetSourceHash(),
		refresh:   start.GetRefresh(),
		attemptOf: map[*pb.BuildResponse]int32{},
	}
	msgs := make(chan *pb.DirectBuildMessage)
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
	d.msgs, d.recvErr = msgs, recvErr

	buildID := validation.NormalizeBuildID(req.GetBuildId())
	resp, err := s.dispatchBuild(context.WithValue(ctx, directBuildKey{}, d), req, buildID)
	if err != nil {
		return err
	}
	final := &pb.DirectBuildFinal{Attempt: d.attemptOf[resp], Response: resp}
	if final.Attempt == 0 && len(resp.GetArtifacts()) == 0 && resp.GetOutputsRef() != nil {
		// A cached result kept by a worker: tell the client where it is.
		w, ok := s.registry.Get(resp.GetOutputsRef().GetWorkerId())
		if !ok {
			return status.Error(codes.Unavailable, "the worker keeping the cached outputs left")
		}
		final.FetchAddress = w.Address
		final.FetchTaskId = req.GetTaskId()
		final.FetchLease = s.signTaskLease(req.GetTaskId(), w.ID, directFetchLeaseTTL)
	}
	s.retainDirectArtifacts(buildID, buildKind(req), resp)
	return stream.Send(&pb.DirectBuildDirective{Msg: &pb.DirectBuildDirective_Final{Final: final}})
}

// directFetchLeaseTTL is how long the client has to start fetching cached
// outputs, and the coordinator to start keeping a build's outputs.
const directFetchLeaseTTL = 10 * time.Minute

// signTaskLease signs a lease for taskID on workerID, valid for ttl. As
// for compiles, a cluster without a token has no key and no leases.
func (s *Server) signTaskLease(taskID, workerID string, ttl time.Duration) string {
	if s.config.AuthToken == "" {
		return ""
	}
	return lease.Sign([]byte(s.config.AuthToken), taskID, workerID, time.Now().Add(ttl))
}

// runWorkerBuild runs one build attempt on worker: forwarded over conn,
// or, for a direct build, assigned to the client.
func (s *Server) runWorkerBuild(ctx context.Context, worker *registry.WorkerInfo, conn *grpc.ClientConn, req *pb.BuildRequest) (*pb.BuildResponse, error) {
	if d := directBuildFrom(ctx); d != nil {
		return d.run(ctx, worker, conn, req)
	}
	return pb.NewBuildServiceClient(conn).Build(ctx, req)
}

// run assigns one attempt to the client and waits for its report.
func (d *directBuild) run(ctx context.Context, worker *registry.WorkerInfo, conn *grpc.ClientConn, req *pb.BuildRequest) (*pb.BuildResponse, error) {
	d.attempt++
	n := d.attempt
	timeout := d.server.buildTimeout(req)
	if err := d.stream.Send(&pb.DirectBuildDirective{Msg: &pb.DirectBuildDirective_Assign{Assign: &pb.DirectAssignment{
		Attempt:       n,
		WorkerId:      worker.ID,
		WorkerAddress: worker.Address,
		Lease:         d.server.signTaskLease(req.GetTaskId(), worker.ID, timeout+directResultGrace),
	}}}); err != nil {
		return nil, status.Errorf(codes.Canceled, "client gone: %v", err)
	}

	var deadline <-chan time.Time
	if req.GetTimeoutSeconds() > 0 {
		// The client also uploads the project and downloads the outputs
		// in this time; allow as long again for those.
		timer := time.NewTimer(2*timeout + directResultGrace)
		defer timer.Stop()
		deadline = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, status.Error(codes.DeadlineExceeded, "client did not report the direct build in time")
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
				return d.recordResult(m.GetResult())
			case m.GetRelay() != nil && m.GetRelay().GetAttempt() == n:
				return d.relay(ctx, conn, req, m.GetRelay())
			default:
				log.Warn().Str("task_id", req.GetTaskId()).Int32("attempt", n).
					Msg("Ignoring a direct build message for another attempt")
			}
		}
	}
}

// recordResult turns the client's report into the attempt's outcome.
func (d *directBuild) recordResult(r *pb.DirectBuildResult) (*pb.BuildResponse, error) {
	if code := codes.Code(r.GetErrorCode()); code != codes.OK {
		return nil, status.Error(code, r.GetErrorMessage())
	}
	resp := r.GetResponse()
	if resp == nil {
		return nil, status.Error(codes.Internal, "direct build result carries no response")
	}
	resp.Artifacts = nil // stay with the client and the worker
	d.attemptOf[resp] = r.GetAttempt()
	return resp, nil
}

// relay forwards an attempt the client could not deliver itself: the
// client sent the whole project as an archive, as without direct mode.
func (d *directBuild) relay(ctx context.Context, conn *grpc.ClientConn, req *pb.BuildRequest, r *pb.DirectBuildRelay) (*pb.BuildResponse, error) {
	full := r.GetRequest()
	if full == nil || full.GetTaskId() != req.GetTaskId() {
		return nil, status.Error(codes.InvalidArgument, "relayed request does not match the build")
	}
	resp, err := pb.NewBuildServiceClient(conn).Build(ctx, full)
	if resp != nil {
		d.attemptOf[resp] = r.GetAttempt()
	}
	return resp, err
}

// buildTimeout is how long one build may run on a worker.
func (s *Server) buildTimeout(req *pb.BuildRequest) time.Duration {
	timeout := s.config.RequestTimeout
	if t := time.Duration(req.GetTimeoutSeconds()) * time.Second; t > timeout {
		timeout = t
	}
	return timeout
}

// sourceDigest is the content digest of a request's sources: from the
// client's manifest for a direct build, else from the archive.
func (s *Server) sourceDigest(ctx context.Context, req *pb.BuildRequest) (string, error) {
	if d := directBuildFrom(ctx); d != nil {
		if d.digest == "" {
			return "", errors.New("direct build without a manifest digest")
		}
		return d.digest, nil
	}
	return archiveDigest(req.GetSourceArchive())
}

// hasOutputs reports whether a response carries outputs, inline or kept by
// a worker.
func hasOutputs(resp *pb.BuildResponse) bool {
	return len(resp.GetArtifacts()) > 0 || resp.GetOutputsRef() != nil
}

// cachedUsable reports whether a cached result can answer this request.
// One whose outputs a worker keeps serves only direct builds (the client
// fetches them) and only while that worker is registered; a direct build
// asking to refresh takes no cached result at all.
func (s *Server) cachedUsable(ctx context.Context, resp *pb.BuildResponse) bool {
	d := directBuildFrom(ctx)
	if d != nil && d.refresh {
		return false
	}
	if len(resp.GetArtifacts()) > 0 || resp.GetOutputsRef() == nil {
		return true
	}
	if d == nil {
		return false
	}
	w, ok := s.registry.Get(resp.GetOutputsRef().GetWorkerId())
	return ok && w.IsHealthy(s.config.HeartbeatTTL)
}

// retainDirectArtifacts keeps a direct build's outputs for the dashboard,
// as retainBuildArtifacts does for builds that went through the
// coordinator. Outputs kept by a worker are fetched in the background,
// streamed to disk, after the client already has them.
func (s *Server) retainDirectArtifacts(buildID, kind string, resp *pb.BuildResponse) {
	if len(resp.GetArtifacts()) > 0 {
		s.retainBuildArtifacts(buildID, kind, resp)
		return
	}
	ref := resp.GetOutputsRef()
	if s.artifacts == nil || buildID == "" || ref == nil || resp.GetStatus() != pb.TaskStatus_STATUS_COMPLETED {
		return
	}
	resp = proto.Clone(resp).(*pb.BuildResponse)
	go func() {
		if err := s.fetchAndRetain(buildID, kind, resp); err != nil {
			log.Warn().Err(err).Str("build_id", buildID).Str("worker", ref.GetWorkerId()).
				Msg("Failed to keep build outputs for the dashboard")
		}
	}()
}

func (s *Server) fetchAndRetain(buildID, kind string, resp *pb.BuildResponse) error {
	ref := resp.GetOutputsRef()
	w, ok := s.registry.Get(ref.GetWorkerId())
	if !ok {
		return errors.New("worker left")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	conn, err := s.workerConns.get(ctx, w.Address)
	if err != nil {
		return err
	}
	taskID := "retain-" + ref.GetSha256()[:16]
	stream, err := pb.NewBuildServiceClient(conn).FetchOutputs(ctx, &pb.FetchOutputsRequest{
		Sha256: ref.GetSha256(),
		TaskId: taskID,
		Lease:  s.signTaskLease(taskID, w.ID, directFetchLeaseTTL),
	})
	if err != nil {
		return err
	}
	r := bufio.NewReaderSize(&chunkReader{recv: func() ([]byte, error) {
		c, err := stream.Recv()
		return c.GetData(), err
	}}, chunkReaderBuffer)
	magic, _ := r.Peek(4)
	files := make([]artifacts.File, 0, len(resp.GetArtifactList()))
	for _, a := range resp.GetArtifactList() {
		path := a.GetPath()
		if path == "" {
			path = a.GetName()
		}
		files = append(files, artifacts.File{Path: path, SizeBytes: a.GetSizeBytes()})
	}
	name := kind + "-artifacts" + archiveExt(magic)
	if _, err := s.artifacts.Put(buildID, name, artifacts.SourceWorker, r, files); err != nil {
		return fmt.Errorf("failed to store outputs: %w", err)
	}
	return nil
}

const chunkReaderBuffer = 64 << 10

// chunkReader reads a stream of chunks as one byte stream.
type chunkReader struct {
	recv func() ([]byte, error)
	buf  []byte
}

func (c *chunkReader) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		data, err := c.recv()
		if err != nil {
			return 0, err
		}
		c.buf = data
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}
