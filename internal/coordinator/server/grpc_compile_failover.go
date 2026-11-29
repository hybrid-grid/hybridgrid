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
	// A compile error about to be retried elsewhere is judged by the retry:
	// reporting success now would offset the failure a toolchain-mismatch
	// verdict adds (see reportFirstWorkerHealthy).
	if s.canRetryCompile(ctx, st) {
		return
	}
	if report, failure := circuitReportable(ctx, st.err); report {
		s.circuitManager.ReportResult(st.worker.ID, failure)
	}
}

// eligibleElsewhere reports whether a healthy worker that matches the request
// — capability, OS, toolchain, not quarantined — and is not in skip is
// registered. With requireCapacity it must also have a free slot.
func (s *Server) eligibleElsewhere(st *compileRun, skip map[string]struct{}, requireCapacity bool) bool {
	for _, w := range s.registry.List() {
		if _, skipped := skip[w.ID]; skipped {
			continue
		}
		if !s.workerCapableOfCompile(w, st) || !w.IsHealthy(s.config.HeartbeatTTL) {
			continue
		}
		if ok, _ := workerToolchainOK(w, st.clientOSFilter, st.clientToolchain, st.compilerName); !ok {
			continue
		}
		if st.preprocessed && s.quarantine != nil && s.quarantine.isQuarantined(w.ID) {
			continue
		}
		if requireCapacity {
			maxParallel := w.MaxParallel
			if maxParallel <= 0 {
				maxParallel = 4
			}
			if w.ActiveTasks >= maxParallel {
				continue
			}
		}
		return true
	}
	return false
}

// hasFailoverCandidate reports whether some healthy worker that matches the
// request and has not failed it yet (failedID being the attempt that just
// failed) is registered. Capacity is deliberately
// not considered: a busy worker is worth waiting for through the normal
// backoff/queue, while "nobody else exists" must not wait at all.
func (s *Server) hasFailoverCandidate(st *compileRun, failedID string) bool {
	skip := map[string]struct{}{failedID: {}}
	for _, id := range st.excludedWorkers() {
		skip[id] = struct{}{}
	}
	return s.eligibleElsewhere(st, skip, false)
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
// dispatch loop is selecting for a request it narrows what List and
// ListByCapability — the two calls every scheduler (and the plugin
// scheduler's snapshot) uses to find candidates — return:
//
//   - workers that already failed this request (failover and compile retry);
//   - workers whose compiler toolchain cannot compile this request's
//     preprocessed source (see workerToolchainOK);
//   - workers in compile quarantine, for preprocessed C/C++ requests.
//
// Because the schedulers only ever see the narrowed view, the rules hold for
// every scheduler type — including those that ignore circuit state — without
// touching their selection logic. Everything else delegates to the real
// registry.
//
// Only dispatchLoop selects, one request at a time, so it sets and clears the
// view around each SelectWith call; the lock only guards the scheduler's own
// goroutines against torn reads.
type excludingRegistry struct {
	registry.Registry
	quarantine *workerQuarantine // nil: no quarantine

	mu   sync.RWMutex
	view selectionView
}

// selectionView is the per-request narrowing of the scheduler's registry view.
type selectionView struct {
	excluded map[string]struct{}
	// keep, when non-nil, must return true for a worker to be visible.
	keep func(*registry.WorkerInfo) bool
	// quarantine hides quarantined workers (preprocessed C/C++ requests).
	quarantine bool
}

func newExcludingRegistry(reg registry.Registry) *excludingRegistry {
	return &excludingRegistry{Registry: reg}
}

// setView replaces the narrowing applied to List and ListByCapability; the
// zero selectionView (what setExcluded(nil) used to do) clears it.
func (r *excludingRegistry) setView(ids []string, keep func(*registry.WorkerInfo) bool, quarantine bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.view = selectionView{keep: keep, quarantine: quarantine}
	if len(ids) > 0 {
		r.view.excluded = make(map[string]struct{}, len(ids))
		for _, id := range ids {
			r.view.excluded[id] = struct{}{}
		}
	}
}

// setExcluded replaces the hidden worker set; nil or empty clears it.
func (r *excludingRegistry) setExcluded(ids []string) {
	r.setView(ids, nil, false)
}

func (r *excludingRegistry) filter(workers []*registry.WorkerInfo) []*registry.WorkerInfo {
	r.mu.RLock()
	v := r.view
	r.mu.RUnlock()
	if len(v.excluded) == 0 && v.keep == nil && !v.quarantine {
		return workers
	}
	kept := make([]*registry.WorkerInfo, 0, len(workers))
	for _, w := range workers {
		if _, skip := v.excluded[w.ID]; skip {
			continue
		}
		if v.keep != nil && !v.keep(w) {
			continue
		}
		kept = append(kept, w)
	}
	if v.quarantine && r.quarantine != nil {
		open := make([]*registry.WorkerInfo, 0, len(kept))
		for _, w := range kept {
			if !r.quarantine.isQuarantined(w.ID) {
				open = append(open, w)
			}
		}
		// Never quarantine the last eligible worker: if hiding the
		// quarantined ones would leave nobody usable, show them.
		if hasUsableWorker(open) {
			kept = open
		}
	}
	return kept
}

// hasUsableWorker reports whether any worker in the list is not marked
// unhealthy.
func hasUsableWorker(workers []*registry.WorkerInfo) bool {
	for _, w := range workers {
		if w.State != registry.WorkerStateUnhealthy {
			return true
		}
	}
	return false
}

// List implements registry.Registry.
func (r *excludingRegistry) List() []*registry.WorkerInfo {
	return r.filter(r.Registry.List())
}

// ListByCapability implements registry.Registry.
func (r *excludingRegistry) ListByCapability(buildType pb.BuildType, arch pb.Architecture) []*registry.WorkerInfo {
	return r.filter(r.Registry.ListByCapability(buildType, arch))
}
