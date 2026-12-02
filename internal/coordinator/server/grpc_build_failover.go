package server

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
)

// maxBuildFailovers bounds how many times one archive build (Flutter, Unity,
// tsc, custom builders) is re-run on another worker after the worker it ran
// on failed for a worker-side reason, so a build makes at most
// 1+maxBuildFailovers runs. These builds take minutes, so each rerun costs a
// full build; two keeps a dying fleet from multiplying that cost.
const maxBuildFailovers = 2

// workerBuildFunc runs one build attempt on worker over conn.
type workerBuildFunc func(ctx context.Context, worker *registry.WorkerInfo, conn *grpc.ClientConn) (*pb.BuildResponse, error)

// buildRun is one archive build being placed on workers.
type buildRun struct {
	meta      buildTaskMeta
	queueWait time.Duration
	// filter matches the workers able to run the build at all.
	filter func(*registry.WorkerInfo) bool
	label  string
	run    workerBuildFunc
}

// runBuildWithFailover runs b on worker (already selected, booked and
// connected) and settles it. When the attempt fails because of the worker —
// it died or lost its connection mid-build (Unavailable), or reported a
// broken environment (FailedPrecondition, Internal, Unknown) — the build is
// re-run from the start on another matching worker that has not failed it
// yet. A build that failed on its own merits (a compile error, a timeout,
// the client giving up) is never re-run.
//
// It returns the worker the build was settled on, with the final response
// and error. The build counts once in the totals whatever the number of
// attempts; the dashboard sees the same task move to the new worker.
func (s *Server) runBuildWithFailover(ctx context.Context, b buildRun, worker *registry.WorkerInfo, conn *grpc.ClientConn) (*registry.WorkerInfo, *pb.BuildResponse, error) {
	var failed []string
	for failovers := 0; ; failovers++ {
		release := s.beginWorkerAttempt(worker.ID)
		startedAt := time.Now()
		s.notifyBuildStarted(b.meta, worker.ID, startedAt)
		resp, err := b.run(ctx, worker, conn)
		release()

		if !isBuildWorkerFailure(ctx, err) || failovers >= maxBuildFailovers {
			s.finishWorkerBuild(b.meta, worker.ID, startedAt, b.queueWait, resp, err)
			return worker, resp, err
		}

		s.abandonWorkerBuild(worker, err)
		s.observeBuildTimeout(worker.ID, err)
		failed = append(failed, worker.ID)
		next, nextConn, wait, nerr := s.nextBuildWorker(ctx, b, failed)
		if nerr != nil {
			log.Error().Err(err).Str("task_id", b.meta.taskID).Str("worker", worker.ID).
				AnErr("failover_error", nerr).Msg("Worker failed the build and no other worker can take it")
			s.settleWorkerBuild(b.meta, worker.ID, startedAt, b.queueWait, resp, err)
			return worker, resp, err
		}
		log.Warn().Err(err).Str("task_id", b.meta.taskID).Str("from", worker.ID).Str("to", next.ID).
			Int("failover", failovers+1).Msg("Worker failed the build; re-running it on another worker")
		b.queueWait += wait
		worker, conn = next, nextConn
	}
}

// isBuildWorkerFailure reports whether a build attempt failed because of the
// worker rather than the build itself. It is the compile path's rule
// (isWorkerFailure) minus a missing dependency layer, which the tsc path
// resends to the same worker rather than treating as a broken worker.
func isBuildWorkerFailure(ctx context.Context, err error) bool {
	return isWorkerFailure(ctx, err) && !isMissingDeps(err)
}

// abandonWorkerBuild releases the slot of an attempt that is about to be
// re-run elsewhere and records the failure against the worker. A worker
// that dropped the call (Unavailable) has most likely died, so it is taken
// out of scheduling until its next heartbeat, as for a refused connection;
// one that reported a broken environment stays schedulable for other build
// types and is only skipped by this build.
func (s *Server) abandonWorkerBuild(worker *registry.WorkerInfo, err error) {
	s.registry.DecrementTasks(worker.ID, false, 0)
	if giveback.ReasonOf(err) != "" {
		// The worker is alive and chose to hand the build back (it stalled,
		// or its owner needs the machine): not a failure of the worker's
		// health. Routing around it is the slow-worker tracker's job.
		s.signalDispatchCapacity()
		return
	}
	if status.Code(err) == codes.Unavailable || errors.Is(err, errWorkerDial) {
		_ = s.registry.UpdateState(worker.ID, registry.WorkerStateUnhealthy)
	}
	if s.circuitManager != nil {
		s.circuitManager.ReportResult(worker.ID, err)
	}
	s.signalDispatchCapacity()
}

// nextBuildWorker selects, books and connects another worker for b that is
// not in failed. Selection waits for capacity like the first one did (a
// rerun of a long build is worth a short queue); a worker that refuses the
// connection is marked unreachable and skipped too.
func (s *Server) nextBuildWorker(ctx context.Context, b buildRun, failed []string) (*registry.WorkerInfo, *grpc.ClientConn, time.Duration, error) {
	var waited time.Duration
	for attempt := 1; ; attempt++ {
		filter := func(w *registry.WorkerInfo) bool {
			return w != nil && !slices.Contains(failed, w.ID) && b.filter(w)
		}
		if !s.anyHealthyWorker(filter) {
			return nil, nil, waited, errNoFailoverWorker
		}
		worker, wait, err := s.selectBuildWorker(ctx, filter, b.label)
		waited += wait
		if err != nil {
			return nil, nil, waited, err
		}
		conn, err := s.workerConns.get(ctx, worker.Address)
		if err == nil {
			return worker, conn, waited, nil
		}
		s.markUnreachable(worker, err)
		failed = append(failed, worker.ID)
		if attempt >= maxConnectAttempts || ctx.Err() != nil {
			return nil, nil, waited, err
		}
	}
}

// errNoFailoverWorker means every matching worker has already failed the build.
var errNoFailoverWorker = errors.New("no other matching worker")

// forwardArchiveBuild runs a build attempt by forwarding req as-is (or,
// for a direct build, by assigning it to the client).
func (s *Server) forwardArchiveBuild(req *pb.BuildRequest) workerBuildFunc {
	return func(ctx context.Context, worker *registry.WorkerInfo, conn *grpc.ClientConn) (*pb.BuildResponse, error) {
		return s.runWorkerBuild(ctx, worker, conn, req)
	}
}
