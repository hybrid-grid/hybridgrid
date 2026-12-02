package server

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
)

// Shared building blocks for the archive-based build handlers
// (handleFlutterBuild, handleUnityBuild, handleCustomBuild). Each
// handler keeps its own cache, worker filter, and counters; only the
// steps that are identical across them live here.

// buildTaskMeta identifies a build task in emitted TaskEvents.
type buildTaskMeta struct {
	taskID    string
	buildID   string
	buildType string
}

// archiveCacheEntry is the coordinator-side in-memory result of a
// flutter or unity build.
type archiveCacheEntry struct {
	artifacts []byte
	// outputsRef names outputs a worker keeps (a direct build), in place
	// of artifacts.
	outputsRef   *pb.OutputsRef
	artifactList []*pb.ArtifactInfo
	stdout       string
	stderr       string
	buildTimeMs  int64
}

func newArchiveCacheEntry(resp *pb.BuildResponse) *archiveCacheEntry {
	return &archiveCacheEntry{
		stdout:       resp.Stdout,
		stderr:       resp.Stderr,
		artifacts:    resp.Artifacts,
		outputsRef:   cloneOutputsRef(resp.GetOutputsRef()),
		artifactList: cloneArtifactList(resp.ArtifactList),
		buildTimeMs:  resp.BuildTimeMs,
	}
}

// response builds the cache-hit BuildResponse, copying the mutable
// parts so callers cannot alias the stored entry.
func (e *archiveCacheEntry) response() *pb.BuildResponse {
	return &pb.BuildResponse{
		Status:       pb.TaskStatus_STATUS_COMPLETED,
		ExitCode:     0,
		Stdout:       e.stdout,
		Stderr:       e.stderr,
		Artifacts:    append([]byte(nil), e.artifacts...),
		OutputsRef:   cloneOutputsRef(e.outputsRef),
		ArtifactList: cloneArtifactList(e.artifactList),
		BuildTimeMs:  e.buildTimeMs,
		FromCache:    true,
	}
}

func cloneOutputsRef(r *pb.OutputsRef) *pb.OutputsRef {
	if r == nil {
		return nil
	}
	return &pb.OutputsRef{WorkerId: r.GetWorkerId(), Sha256: r.GetSha256(), Size: r.GetSize()}
}

// recordCacheServed accounts for a build answered from a coordinator
// cache: the shared hit/total/success counters, any per-type counters
// in extra, and a started+completed event pair with no worker.
func (s *Server) recordCacheServed(meta buildTaskMeta, start time.Time, buildTimeMs int64, extra ...*int64) {
	atomic.AddInt64(&s.cacheHits, 1)
	for _, c := range extra {
		atomic.AddInt64(c, 1)
	}
	atomic.AddInt64(&s.totalTasks, 1)
	atomic.AddInt64(&s.successTasks, 1)

	if s.eventNotifier == nil {
		return
	}
	startedMs := start.UnixMilli()
	s.eventNotifier.NotifyTaskStarted(startedEvent(meta, "", startedMs))
	s.eventNotifier.NotifyTaskCompleted(&TaskEvent{
		ID:            meta.taskID,
		BuildType:     meta.buildType,
		BuildID:       meta.buildID,
		Status:        "completed",
		WorkerID:      "",
		StartedAtMs:   startedMs,
		CompletedAtMs: time.Now().UnixMilli(),
		DurationMs:    buildTimeMs,
		QueueTimeMs:   0,
		CompileTimeMs: buildTimeMs,
		ExitCode:      0,
		FromCache:     true,
		ErrorMessage:  "",
	})
}

func startedEvent(meta buildTaskMeta, workerID string, startedMs int64) *TaskEvent {
	return &TaskEvent{
		ID:          meta.taskID,
		BuildType:   meta.buildType,
		BuildID:     meta.buildID,
		Status:      "running",
		WorkerID:    workerID,
		StartedAtMs: startedMs,
	}
}

// countNoWorker bumps the counters for a build that could not be
// placed on any worker.
func (s *Server) countNoWorker() {
	atomic.AddInt64(&s.totalTasks, 1)
	atomic.AddInt64(&s.failedTasks, 1)
}

// noWorkerResponse emits the started+failed event pair for a build
// that found no worker and returns the failure response.
func (s *Server) noWorkerResponse(meta buildTaskMeta, start time.Time, err error) *pb.BuildResponse {
	msg := fmt.Sprintf("no worker available: %v", err)
	if s.eventNotifier != nil {
		startedMs := start.UnixMilli()
		s.eventNotifier.NotifyTaskStarted(startedEvent(meta, "", startedMs))
		s.eventNotifier.NotifyTaskCompleted(&TaskEvent{
			ID:            meta.taskID,
			BuildType:     meta.buildType,
			BuildID:       meta.buildID,
			Status:        "failed",
			WorkerID:      "",
			StartedAtMs:   startedMs,
			CompletedAtMs: time.Now().UnixMilli(),
			DurationMs:    0,
			ExitCode:      1,
			FromCache:     false,
			ErrorMessage:  msg,
		})
	}
	return &pb.BuildResponse{
		Status:   pb.TaskStatus_STATUS_FAILED,
		ExitCode: 1,
		Stderr:   msg,
	}
}

// maxConnectAttempts bounds how many workers one build tries when the
// selected worker cannot be reached.
const maxConnectAttempts = 3

// connectBuildWorker returns a connection to worker, or to another
// matching worker when worker is unreachable, together with the worker
// it connected to. When no reachable worker is found it settles the task
// as failed and returns the failure response to hand back to the client.
//
// A worker that refuses the connection has usually died since its last
// heartbeat, so it is marked unhealthy right away: the next selection
// skips it instead of waiting for the heartbeat TTL, and its next
// heartbeat makes it healthy again.
//
// selectBuildWorker already booked a registry slot on worker, so a
// failed connect must release it: otherwise every build that selects an
// unreachable worker leaks one slot until the worker looks permanently
// full. The failure is also counted and reported like any other failed
// build, so it does not vanish from the stats and the dashboard.
func (s *Server) connectBuildWorker(ctx context.Context, meta buildTaskMeta, start time.Time, worker *registry.WorkerInfo, filter func(*registry.WorkerInfo) bool, label string) (*registry.WorkerInfo, *grpc.ClientConn, *pb.BuildResponse) {
	for attempt := 1; ; attempt++ {
		conn, err := s.workerConns.get(ctx, worker.Address)
		if err == nil {
			return worker, conn, nil
		}
		s.markUnreachable(worker, err)
		if attempt < maxConnectAttempts && ctx.Err() == nil {
			// Fail over without queueing: another worker is only worth
			// trying if one is free right now.
			if next, derr := s.dispatchFiltered(filter, label); derr == nil {
				log.Warn().Str("task_id", meta.taskID).Str("from", worker.ID).Str("to", next.ID).
					Msg("Worker unreachable; retrying build on another worker")
				worker = next
				continue
			}
		}
		return worker, nil, s.connectFailedResponse(meta, start, worker, err)
	}
}

// markUnreachable releases the slot booked on worker and takes it out
// of scheduling until its next heartbeat.
func (s *Server) markUnreachable(worker *registry.WorkerInfo, err error) {
	log.Error().Err(err).Str("worker", worker.ID).Msg("Failed to connect to worker; marking it unhealthy")
	s.registry.DecrementTasks(worker.ID, false, 0)
	_ = s.registry.UpdateState(worker.ID, registry.WorkerStateUnhealthy)
	s.signalDispatchCapacity()
}

func (s *Server) connectFailedResponse(meta buildTaskMeta, start time.Time, worker *registry.WorkerInfo, err error) *pb.BuildResponse {
	msg := fmt.Sprintf("failed to connect to worker: %v", err)
	atomic.AddInt64(&s.totalTasks, 1)
	atomic.AddInt64(&s.failedTasks, 1)
	if s.eventNotifier != nil {
		startedMs := start.UnixMilli()
		s.eventNotifier.NotifyTaskStarted(startedEvent(meta, worker.ID, startedMs))
		s.eventNotifier.NotifyTaskCompleted(&TaskEvent{
			ID:            meta.taskID,
			BuildType:     meta.buildType,
			BuildID:       meta.buildID,
			Status:        "failed",
			WorkerID:      worker.ID,
			StartedAtMs:   startedMs,
			CompletedAtMs: time.Now().UnixMilli(),
			ExitCode:      1,
			ErrorMessage:  msg,
		})
	}
	return &pb.BuildResponse{
		Status:   pb.TaskStatus_STATUS_FAILED,
		ExitCode: 1,
		Stderr:   msg,
	}
}

// beginWorkerTask marks a build as running on workerID: global and
// per-worker active counters, the active-task gauge, and the
// per-type counters in extra. The returned release func undoes the
// active accounting and must be deferred by the caller.
func (s *Server) beginWorkerTask(workerID string, extra ...*int64) (release func()) {
	s.countBuild(extra...)
	return s.beginWorkerAttempt(workerID)
}

// countBuild counts one build in the totals and the per-type counters in
// extra, once however many workers it runs on.
func (s *Server) countBuild(extra ...*int64) {
	atomic.AddInt64(&s.totalTasks, 1)
	for _, c := range extra {
		atomic.AddInt64(c, 1)
	}
}

// beginWorkerAttempt marks one attempt of a build as running on workerID:
// the global and per-worker active counters and the active-task gauge. The
// returned release func undoes them.
func (s *Server) beginWorkerAttempt(workerID string) (release func()) {
	m := metrics.Default()

	atomic.AddInt64(&s.activeTasks, 1)
	val, _ := s.activeTasksByWorker.LoadOrStore(workerID, new(int64))
	count := atomic.AddInt64(val.(*int64), 1)
	m.SetActiveTaskCount(workerID, float64(count))

	return func() {
		atomic.AddInt64(&s.activeTasks, -1)
		if val, ok := s.activeTasksByWorker.Load(workerID); ok {
			c := atomic.AddInt64(val.(*int64), -1)
			m.SetActiveTaskCount(workerID, float64(c))
		}
	}
}

// notifyBuildStarted emits the running event for a dispatched build.
func (s *Server) notifyBuildStarted(meta buildTaskMeta, workerID string, startedAt time.Time) {
	if s.eventNotifier != nil {
		s.eventNotifier.NotifyTaskStarted(startedEvent(meta, workerID, startedAt.UnixMilli()))
	}
}

// archiveForwardRequest is the subset of an archive build request
// that flutter and unity forward to the worker.
func archiveForwardRequest(req *pb.BuildRequest) *pb.BuildRequest {
	return &pb.BuildRequest{
		TaskId:         req.TaskId,
		BuildId:        req.BuildId,
		SourceHash:     req.SourceHash,
		SourceArchive:  req.SourceArchive,
		BuildType:      req.BuildType,
		TargetPlatform: req.TargetPlatform,
		Config:         req.Config,
		TimeoutSeconds: req.TimeoutSeconds,
	}
}

// buildSucceeded reports whether a worker Build call completed.
func buildSucceeded(resp *pb.BuildResponse, err error) bool {
	return err == nil && resp != nil && resp.Status == pb.TaskStatus_STATUS_COMPLETED
}

// buildCompletionEvent builds the completion event for a build that
// ran on a worker.
func buildCompletionEvent(meta buildTaskMeta, workerID string, startedAt, completedAt time.Time, queueWait time.Duration, resp *pb.BuildResponse, err error) *TaskEvent {
	event := &TaskEvent{
		ID:            meta.taskID,
		BuildType:     meta.buildType,
		BuildID:       meta.buildID,
		WorkerID:      workerID,
		StartedAtMs:   startedAt.UnixMilli(),
		CompletedAtMs: completedAt.UnixMilli(),
		DurationMs:    completedAt.Sub(startedAt).Milliseconds(),
		QueueTimeMs:   queueWait.Milliseconds(),
		CompileTimeMs: resp.GetBuildTimeMs(),
		FromCache:     false,
	}
	if buildSucceeded(resp, err) {
		event.Status = "completed"
		event.ExitCode = resp.ExitCode
		return event
	}
	event.Status = "failed"
	event.ExitCode = 1
	if err != nil {
		event.ErrorMessage = err.Error()
	} else if resp != nil {
		event.ExitCode = resp.ExitCode
		event.ErrorMessage = resp.Stderr
	}
	return event
}

// finishWorkerBuild settles a worker Build call: releases the
// worker's registry slot, wakes queued dispatch waiters, updates the
// success/failure counters, stores console output, and emits the
// completion event (which carries meta.buildID as given).
func (s *Server) finishWorkerBuild(meta buildTaskMeta, workerID string, startedAt time.Time, queueWait time.Duration, resp *pb.BuildResponse, err error) {
	s.registry.DecrementTasks(workerID, buildSucceeded(resp, err), time.Duration(0))
	s.observeBuildTimeout(workerID, err)
	// A slot just freed — queued cpp Compile() waiters can use it
	// (ActiveTasks accounting is shared across build types).
	s.signalDispatchCapacity()
	s.settleWorkerBuild(meta, workerID, startedAt, queueWait, resp, err)
}

// settleWorkerBuild is finishWorkerBuild for a build whose registry slot
// was already released: the success/failure counters, console output and
// completion event.
func (s *Server) settleWorkerBuild(meta buildTaskMeta, workerID string, startedAt time.Time, queueWait time.Duration, resp *pb.BuildResponse, err error) {
	success := buildSucceeded(resp, err)
	completedAt := time.Now()

	if success {
		atomic.AddInt64(&s.successTasks, 1)
	} else {
		atomic.AddInt64(&s.failedTasks, 1)
	}

	if resp != nil {
		s.console.Put(meta.taskID, resp.Stdout, resp.Stderr)
	}
	if s.eventNotifier != nil {
		s.eventNotifier.NotifyTaskCompleted(
			buildCompletionEvent(meta, workerID, startedAt, completedAt, queueWait, resp, err))
	}
}

// workerErrorResponse is the failure response for a transport-level
// worker Build error.
func workerErrorResponse(err error) *pb.BuildResponse {
	return &pb.BuildResponse{
		Status:   pb.TaskStatus_STATUS_FAILED,
		ExitCode: 1,
		Stderr:   fmt.Sprintf("worker error: %v", err),
	}
}
