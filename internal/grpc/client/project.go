package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/validation"
)

// projectChunk is the payload of one streamed message to or from a worker.
const projectChunk = 1 << 20

// depsKeyPrefix marks the dependency layer in a worker's need list.
const depsKeyPrefix = "deps:"

// BuildProject runs a project build (Flutter, Unity, tsc, rustc, plugin
// builders) for proj and returns the response with the outputs spooled to
// a file, which the caller removes (Result.Remove).
//
// By default the coordinator only schedules (BuildDirect) and the project
// goes straight to the worker, which receives only the files its content
// store lacks; neither the project nor the outputs are bounded by a gRPC
// message. Against a coordinator without BuildDirect, or with
// Config.DisableDirect, the project goes through the coordinator as one
// archive, as before.
func (c *Client) BuildProject(ctx context.Context, req *pb.BuildRequest, proj *projectsync.Project) (*projectsync.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()

	req = proto.Clone(req).(*pb.BuildRequest)
	req.SourceArchive, req.DepsArchive = nil, nil
	req.SourceHash = proj.Digest()
	if proj.Deps != nil {
		req.DepsHash = proj.Deps.Hash
	}
	if !c.config.DisableDirect && !c.direct.buildUnsupported.Load() {
		res, err := c.buildDirect(ctx, req, proj, false)
		if status.Code(err) != codes.Unimplemented {
			return res, err
		}
		c.direct.buildUnsupported.Store(true)
	}
	return projectsync.BuildViaArchive(ctx, req, proj, func(ctx context.Context, r *pb.BuildRequest) (*pb.BuildResponse, error) {
		return c.client.Build(ctx, r)
	})
}

// archiveRequest is req with the project packed in, and the dependency
// layer too when withDeps is set.
func archiveRequest(req *pb.BuildRequest, proj *projectsync.Project, withDeps bool) (*pb.BuildRequest, error) {
	full := proto.Clone(req).(*pb.BuildRequest)
	data, err := proj.Archive(validation.MaxSourceArchiveBytes)
	if err != nil {
		return nil, err
	}
	full.SourceArchive = data
	if withDeps && proj.Deps != nil {
		if full.DepsArchive, err = proj.Deps.Archive(); err != nil {
			return nil, fmt.Errorf("failed to archive dependency layer: %w", err)
		}
	}
	return full, nil
}

// buildDirect runs the build with the coordinator scheduling over a
// BuildDirect stream and this client running each assigned attempt on
// the worker. refresh asks the coordinator to skip cached results.
func (c *Client) buildDirect(ctx context.Context, req *pb.BuildRequest, proj *projectsync.Project, refresh bool) (*projectsync.Result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.client.BuildDirect(ctx)
	if err != nil {
		return nil, err
	}
	start := &pb.DirectBuildStart{
		Request:      req,
		ProjectBytes: proj.Bytes(),
		ProjectFiles: int32(len(proj.Files)),
		Refresh:      refresh,
	}
	if err := stream.Send(&pb.DirectBuildMessage{Msg: &pb.DirectBuildMessage_Start{Start: start}}); err != nil {
		return nil, recvBuildError(stream, err)
	}

	// Outputs of the attempts run so far; all but the kept one are removed.
	outputs := map[int32]string{}
	keep := ""
	defer func() {
		for _, p := range outputs {
			if p != keep {
				_ = os.Remove(p)
			}
		}
	}()
	for {
		d, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		if f := d.GetFinal(); f != nil {
			_ = stream.CloseSend()
			resp := f.GetResponse()
			if resp == nil {
				return nil, status.Error(codes.Internal, "coordinator sent no response")
			}
			if p, ok := outputs[f.GetAttempt()]; ok {
				keep = p
				return &projectsync.Result{Response: resp, OutputsPath: p}, nil
			}
			if f.GetFetchAddress() != "" {
				path, ferr := c.fetchOutputs(ctx, f)
				if ferr != nil {
					if refresh {
						return nil, fmt.Errorf("failed to fetch cached outputs: %w", ferr)
					}
					// The cached outputs are gone; build again.
					return c.buildDirect(ctx, req, proj, true)
				}
				resp.Artifacts = nil
				return &projectsync.Result{Response: resp, OutputsPath: path}, nil
			}
			return spoolInline(resp)
		}
		a := d.GetAssign()
		if a == nil {
			return nil, status.Error(codes.Internal, "unexpected direct build directive")
		}
		msg := c.runProjectAssignment(ctx, req, proj, a, outputs)
		if err := stream.Send(msg); err != nil {
			return nil, recvBuildError(stream, err)
		}
	}
}

// runProjectAssignment runs the attempt on the assigned worker and returns
// the message reporting it: the result, or a relay of the whole project
// when the worker cannot take it directly.
func (c *Client) runProjectAssignment(ctx context.Context, req *pb.BuildRequest, proj *projectsync.Project, a *pb.DirectAssignment, outputs map[int32]string) *pb.DirectBuildMessage {
	relay := func() *pb.DirectBuildMessage {
		full, err := archiveRequest(req, proj, true)
		if err != nil {
			return buildResultMessage(a.GetAttempt(), nil, status.Errorf(codes.FailedPrecondition,
				"worker %s cannot be reached directly and the project cannot go through the coordinator: %v", a.GetWorkerId(), err))
		}
		return &pb.DirectBuildMessage{Msg: &pb.DirectBuildMessage_Relay{Relay: &pb.DirectBuildRelay{Attempt: a.GetAttempt(), Request: full}}}
	}
	addr := a.GetWorkerAddress()
	if c.direct.isUnreachable(addr) {
		return relay()
	}
	conn, err := c.direct.conn(addr, c.dialOpts)
	if err != nil {
		c.direct.markUnreachable(addr)
		return relay()
	}
	resp, path, err := runOnWorker(ctx, conn, req, proj, a.GetLease())
	switch {
	case status.Code(err) == codes.Unimplemented:
		// A worker without direct project builds.
		return relay()
	case status.Code(err) == codes.Unavailable && ctx.Err() == nil:
		// Not reachable from here, or gone; the coordinator can tell and
		// fails over if it is really down.
		c.direct.markUnreachable(addr)
		return relay()
	}
	if err == nil && path != "" {
		outputs[a.GetAttempt()] = path
	}
	return buildResultMessage(a.GetAttempt(), resp, err)
}

func buildResultMessage(attempt int32, resp *pb.BuildResponse, err error) *pb.DirectBuildMessage {
	result := &pb.DirectBuildResult{Attempt: attempt}
	if err != nil {
		st := status.Convert(err)
		result.ErrorCode, result.ErrorMessage = int32(st.Code()), st.Message()
	} else {
		r := proto.Clone(resp).(*pb.BuildResponse)
		r.Artifacts = nil
		result.Response = r
	}
	return &pb.DirectBuildMessage{Msg: &pb.DirectBuildMessage_Result{Result: result}}
}

// runOnWorker syncs the project to the worker, which builds it, and
// receives the outputs into a file.
func runOnWorker(ctx context.Context, conn *grpc.ClientConn, req *pb.BuildRequest, proj *projectsync.Project, lease string) (*pb.BuildResponse, string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := pb.NewBuildServiceClient(conn).RunBuild(ctx)
	if err != nil {
		return nil, "", err
	}
	open := &pb.ProjectBuildOpen{Request: req, Manifest: proj.Manifest(), Lease: lease}
	if err := stream.Send(&pb.ProjectBuildUpload{Msg: &pb.ProjectBuildUpload_Open{Open: open}}); err != nil {
		return nil, "", recvWorkerError(stream, err)
	}
	first, err := stream.Recv()
	if err != nil {
		return nil, "", err
	}
	for _, key := range first.GetNeed().GetKeys() {
		if err := sendBlob(stream, proj, key); err != nil {
			return nil, "", err
		}
	}
	_ = stream.CloseSend()

	msg, err := stream.Recv()
	if err != nil {
		return nil, "", err
	}
	resp := msg.GetResult()
	if resp == nil {
		return nil, "", status.Error(codes.Internal, "worker sent no result")
	}
	ref := resp.GetOutputsRef()
	if ref == nil {
		return resp, "", nil
	}
	path, err := spoolChunks(func() ([]byte, error) {
		m, err := stream.Recv()
		return m.GetOutputs(), err
	}, ref)
	if err != nil {
		return nil, "", status.Errorf(codes.Unavailable, "failed to receive outputs: %v", err)
	}
	return resp, path, nil
}

// sendBlob streams one file (or the dependency layer) the worker asked for.
func sendBlob(stream pb.BuildService_RunBuildClient, proj *projectsync.Project, key string) error {
	var r io.Reader
	if strings.HasPrefix(key, depsKeyPrefix) {
		if proj.Deps == nil || strings.TrimPrefix(key, depsKeyPrefix) != proj.Deps.Hash {
			return status.Errorf(codes.Internal, "worker asked for an unknown dependency layer %q", key)
		}
		data, err := proj.Deps.Archive()
		if err != nil {
			return fmt.Errorf("failed to archive dependency layer: %w", err)
		}
		r = strings.NewReader(string(data))
	} else {
		f, _, err := proj.Open(key)
		if err != nil {
			return status.Errorf(codes.Internal, "worker asked for %s: %v", key, err)
		}
		defer f.Close()
		r = f
	}
	buf := make([]byte, projectChunk)
	for {
		n, err := io.ReadFull(r, buf)
		last := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		if err != nil && !last {
			return fmt.Errorf("failed to read %s: %w", key, err)
		}
		chunk := &pb.BlobChunk{Key: key, Data: append([]byte(nil), buf[:n]...), Last: last}
		if serr := stream.Send(&pb.ProjectBuildUpload{Msg: &pb.ProjectBuildUpload_Chunk{Chunk: chunk}}); serr != nil {
			return recvWorkerError(stream, serr)
		}
		if last {
			return nil
		}
	}
}

// fetchOutputs downloads cached outputs a worker keeps.
func (c *Client) fetchOutputs(ctx context.Context, f *pb.DirectBuildFinal) (string, error) {
	ref := f.GetResponse().GetOutputsRef()
	conn, err := c.direct.conn(f.GetFetchAddress(), c.dialOpts)
	if err != nil {
		return "", err
	}
	stream, err := pb.NewBuildServiceClient(conn).FetchOutputs(ctx, &pb.FetchOutputsRequest{
		Sha256: ref.GetSha256(), TaskId: f.GetFetchTaskId(), Lease: f.GetFetchLease(),
	})
	if err != nil {
		return "", err
	}
	return spoolChunks(func() ([]byte, error) {
		m, err := stream.Recv()
		return m.GetData(), err
	}, ref)
}

// spoolChunks writes a chunk stream to a temp file and checks it against
// ref's size and hash.
func spoolChunks(recv func() ([]byte, error), ref *pb.OutputsRef) (string, error) {
	f, err := os.CreateTemp("", "hg-outputs-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	fail := func(err error) (string, error) {
		f.Close()
		_ = os.Remove(path)
		return "", err
	}
	h := sha256.New()
	var n int64
	for {
		data, err := recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(err)
		}
		if n += int64(len(data)); n > ref.GetSize() {
			return fail(errors.New("more outputs than announced"))
		}
		h.Write(data)
		if _, err := f.Write(data); err != nil {
			return fail(err)
		}
	}
	if n != ref.GetSize() || hex.EncodeToString(h.Sum(nil)) != ref.GetSha256() {
		return fail(fmt.Errorf("outputs incomplete or corrupt (%d of %d bytes)", n, ref.GetSize()))
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// spoolInline moves outputs sent inline (the archive path, a relayed
// attempt, an inline cache entry) to a file, as for direct builds.
func spoolInline(resp *pb.BuildResponse) (*projectsync.Result, error) {
	return projectsync.ResultFromResponse(resp)
}

// recvBuildError returns the stream's real error after a failed Send.
func recvBuildError(stream pb.BuildService_BuildDirectClient, sendErr error) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	return sendErr
}

func recvWorkerError(stream pb.BuildService_RunBuildClient, sendErr error) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	return sendErr
}
