package server

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

// rustcWorkerFilter matches workers whose rustc is exactly the client's
// (`rustc -vV`, which includes the commit hash and host triple), so the
// metadata they produce links with the client's crates.
func rustcWorkerFilter(version string) func(*registry.WorkerInfo) bool {
	version = strings.TrimSpace(version)
	return func(w *registry.WorkerInfo) bool {
		if w == nil || w.Capabilities == nil || w.Capabilities.Rust == nil {
			return false
		}
		return version != "" && w.Capabilities.Rust.VersionVerbose == version
	}
}

// handleRustBuild runs one rustc invocation for `hgbuild cargo`.
//
// Unlike the other build paths, anything that keeps the crate from
// being compiled remotely (no matching worker, unreachable worker,
// worker-side failure) is returned as a gRPC error, not a failed
// response: the wrapper then compiles locally. A failed response means
// rustc itself rejected the crate.
func (s *Server) handleRustBuild(ctx context.Context, req *pb.BuildRequest, buildID string) (*pb.BuildResponse, error) {
	start := time.Now()
	meta := buildTaskMeta{taskID: req.TaskId, buildID: buildID, buildType: "rust"}
	filter := rustcWorkerFilter(req.GetRustConfig().GetRustcVersion())

	key, err := s.rustResultKey(ctx, req)
	if err != nil {
		log.Warn().Err(err).Str("task_id", req.TaskId).Msg("Rust task not cacheable")
	}
	if cached := s.resultCacheGet(ctx, key); cached != nil {
		s.recordCacheServed(meta, start, cached.GetBuildTimeMs())
		return cached, nil
	}

	// Queue only when matching workers are busy; with none at all the
	// crate is better compiled locally right away.
	if !s.anyHealthyWorker(filter) {
		return nil, status.Error(codes.Unavailable, "no worker has the client's exact rustc")
	}

	atomic.AddInt64(&s.queuedTasks, 1)
	defer atomic.AddInt64(&s.queuedTasks, -1)

	worker, queueWait, err := s.selectBuildWorker(ctx, filter, "rust")
	if err != nil {
		s.countNoWorker()
		return nil, status.Errorf(codes.Unavailable, "no worker with a matching rustc: %v", err)
	}
	worker, conn, failed := s.connectBuildWorker(ctx, meta, start, worker, filter, "rust")
	if failed != nil {
		return nil, status.Error(codes.Unavailable, failed.GetStderr())
	}

	release := s.beginWorkerTask(worker.ID)
	defer release()
	taskStartTime := time.Now()
	s.notifyBuildStarted(meta, worker.ID, taskStartTime)

	fwd := archiveForwardRequest(req)
	buildResp, err := s.runWorkerBuild(ctx, worker, conn, fwd)
	s.finishWorkerBuild(meta, worker.ID, taskStartTime, queueWait, buildResp, err)
	if err != nil {
		log.Warn().Err(err).Str("task_id", req.TaskId).Str("worker", worker.ID).Msg("Remote rustc failed; client compiles locally")
		if _, ok := status.FromError(err); ok {
			return nil, err
		}
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	if buildResp.WorkerId == "" {
		buildResp.WorkerId = worker.ID
	}
	s.resultCachePut(key, buildResp)
	return buildResp, nil
}

func (s *Server) anyHealthyWorker(filter func(*registry.WorkerInfo) bool) bool {
	for _, w := range s.registry.List() {
		if w.IsHealthy(s.config.HeartbeatTTL) && filter(w) {
			return true
		}
	}
	return false
}
