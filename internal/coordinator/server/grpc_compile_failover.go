package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

// maxFailovers bounds how many times one Compile request is re-dispatched to
// a different worker after a worker-side failure, so a request makes at most
// 1+maxFailovers forwards. It is further limited by the number of eligible
// workers that have not already failed this request.
const maxFailovers = 2

// errWorkerDial marks a failure to open a connection to the selected worker
// (nothing listening, host gone, dial timeout). It is the worker's problem,
// unlike the dial being cut short by the client's own context.
var errWorkerDial = errors.New("failed to connect to worker")

// isWorkerFailure reports whether a forwarded compile failed because of the
// worker or the path to it, as opposed to the source code or the client:
//
//   - the compile ran and failed — a FAILED response — never reaches here
//     (err is nil), so genuine compiler errors are never retried elsewhere;
//   - the dial to the worker failed (errWorkerDial);
//   - the worker answered with Unavailable (transport down, connection
//     refused/reset, worker shutting down) or with Internal, Unknown or
//     FailedPrecondition. The worker reports executor/environment problems
//     (compiler missing, Docker unavailable, setup errors) with
//     FailedPrecondition — see worker/server Compile.
//
// Not worker failures: client cancellation (ctx done, Canceled), the
// per-request compile timeout (DeadlineExceeded), ResourceExhausted (a
// capacity rejection handled by the dispatch loop) and caller errors such as
// InvalidArgument.
func isWorkerFailure(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, errWorkerDial) {
		return true
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.Internal, codes.Unknown, codes.FailedPrecondition:
		return true
	}
	return false
}

// circuitReportable reports whether the outcome of a forward says something
// about the worker's health, and if so the error to record (nil is success).
// A compile error is a healthy worker doing its job; capacity rejections,
// cancellations and timeouts say nothing about health.
func circuitReportable(ctx context.Context, err error) (report bool, failure error) {
	switch {
	case err == nil:
		return true, nil
	case isWorkerFailure(ctx, err):
		return true, err
	}
	return false, nil
}

// reportCircuit feeds the forward outcome to the worker's circuit breaker
// so a worker with repeated infrastructure failures is skipped by the
// schedulers for the breaker's cooldown.
func (s *Server) reportCircuit(ctx context.Context, st *compileRun) {
	if s.circuitManager == nil {
		return
	}
	if report, failure := circuitReportable(ctx, st.err); report {
		s.circuitManager.ReportResult(st.worker.ID, failure)
	}
}

// hasFailoverCandidate reports whether some healthy worker that matches the
// request and has not failed it yet (failedID being the attempt that just
// failed) is registered. Capacity is deliberately
// not considered: a busy worker is worth waiting for through the normal
// backoff/queue, while "nobody else exists" must not wait at all.
func (s *Server) hasFailoverCandidate(st *compileRun, failedID string) bool {
	failed := map[string]struct{}{failedID: {}}
	for _, id := range st.failedWorkers {
		failed[id] = struct{}{}
	}
	for _, w := range s.registry.List() {
		if _, skip := failed[w.ID]; skip {
			continue
		}
		if !matchesDispatchCapability(w.Capabilities, pb.BuildType_BUILD_TYPE_CPP, st.req.TargetArch) {
			continue
		}
		if st.clientOSFilter != "" && w.Capabilities.Os != st.clientOSFilter && !w.Capabilities.DockerAvailable {
			continue
		}
		if w.IsHealthy(s.config.HeartbeatTTL) {
			return true
		}
	}
	return false
}

// failoverIfWorkerFailed handles a forward that failed for worker-side
// reasons. When another eligible worker exists and the failover budget is not
// spent it settles the failed attempt exactly once (registry slot, per-worker
// counter, scheduler outcome), remembers the worker so re-dispatch excludes
// it, and returns true: the dispatch loop then selects again. Otherwise it
// returns false and the failure flows through the normal completion path.
func (s *Server) failoverIfWorkerFailed(ctx context.Context, st *compileRun) bool {
	if !isWorkerFailure(ctx, st.err) {
		return false
	}
	worker, err := st.worker, st.err
	failedID := worker.ID

	// A worker we cannot even connect to stays out of scheduling until its
	// next heartbeat, like the archive build path does.
	if errors.Is(err, errWorkerDial) {
		_ = s.registry.UpdateState(failedID, registry.WorkerStateUnhealthy)
	}

	attempt := len(st.failedWorkers) + 1
	if len(st.failedWorkers) >= maxFailovers || !s.hasFailoverCandidate(st, failedID) {
		log.Warn().Err(err).
			Str("task_id", st.req.TaskId).
			Str("worker_id", failedID).
			Int("attempt", attempt).
			Msg("Worker failed the compile; no further worker to fail over to")
		return false
	}

	log.Warn().Err(err).
		Str("task_id", st.req.TaskId).
		Str("worker_id", failedID).
		Int("attempt", attempt).
		Int("max_failovers", maxFailovers).
		Msg("Worker failed the compile; failing over to another worker")

	// Settle the failed attempt: success=false in the registry, release the
	// coordinator-side slot, and tell learning schedulers before the
	// re-dispatch overwrites their pending decision for this task.
	s.registry.DecrementTasks(failedID, false, 0)
	s.releaseWorkerSlot(st.m, failedID)
	st.unbooked = true
	s.recordSchedulerReward(st, false)
	st.failedWorkers = append(st.failedWorkers, failedID)
	s.signalDispatchCapacity()
	return true
}

// workerFailureMessage describes a request whose every attempt failed for
// worker-side reasons; Compile returns it as a workerfailure error, which the
// client treats as "do not retry the coordinator, compile locally".
func workerFailureMessage(st *compileRun) string {
	tried := append(append([]string(nil), st.failedWorkers...), st.worker.ID)
	return fmt.Sprintf("compile failed on %d worker(s) (%s) for infrastructure reasons: %v",
		len(tried), strings.Join(tried, ", "), st.err)
}

// excludingRegistry is the registry view handed to schedulers. While the
// dispatch loop is selecting for a request that already failed on some
// workers, those workers are hidden from List and ListByCapability — the two
// calls every scheduler (and the plugin scheduler's snapshot) uses to find
// candidates — so exclusion works for every scheduler type without touching
// their selection logic. Everything else delegates to the real registry.
//
// Only dispatchLoop selects, one request at a time, so it sets and clears
// the exclusion around each SelectWith call; the lock only guards the
// scheduler's own goroutines against torn reads.
type excludingRegistry struct {
	registry.Registry
	mu       sync.RWMutex
	excluded map[string]struct{}
}

func newExcludingRegistry(reg registry.Registry) *excludingRegistry {
	return &excludingRegistry{Registry: reg}
}

// setExcluded replaces the hidden worker set; nil or empty clears it.
func (r *excludingRegistry) setExcluded(ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(ids) == 0 {
		r.excluded = nil
		return
	}
	r.excluded = make(map[string]struct{}, len(ids))
	for _, id := range ids {
		r.excluded[id] = struct{}{}
	}
}

func (r *excludingRegistry) isExcluded(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.excluded[id]
	return ok
}

func (r *excludingRegistry) filter(workers []*registry.WorkerInfo) []*registry.WorkerInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.excluded) == 0 {
		return workers
	}
	kept := make([]*registry.WorkerInfo, 0, len(workers))
	for _, w := range workers {
		if _, skip := r.excluded[w.ID]; !skip {
			kept = append(kept, w)
		}
	}
	return kept
}

// List implements registry.Registry.
func (r *excludingRegistry) List() []*registry.WorkerInfo {
	return r.filter(r.Registry.List())
}

// ListByCapability implements registry.Registry.
func (r *excludingRegistry) ListByCapability(buildType pb.BuildType, arch pb.Architecture) []*registry.WorkerInfo {
	return r.filter(r.Registry.ListByCapability(buildType, arch))
}
