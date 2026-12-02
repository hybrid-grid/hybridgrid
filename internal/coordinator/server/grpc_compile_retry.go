package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
)

// A compile error is usually the source's fault, and then every worker would
// report the same one. But a worker whose toolchain differs from the one that
// preprocessed the source (an older compiler reading newer headers, a missing
// target) fails perfectly valid code with errors that look ordinary. The
// failover in grpc_compile_failover.go deliberately ignores those, so this
// file adds a bounded safety net: a compile error is retried ONCE on a
// different eligible worker.
//
// Cost: a genuine source error compiles twice (once per worker) before the
// client sees it, and the second compile adds one round trip of latency. That
// is the price of catching toolchain mismatches that a major-version match
// cannot see; it is paid only on failing compiles, which already fail the
// build, and never when only one eligible worker exists.
//
// Outcomes:
//   - the retry succeeds: its result is returned, the first worker is charged
//     a "failed here, succeeded elsewhere" verdict (circuit breaker and
//     quarantine, see recordRetryVerdict);
//   - the retry fails too: the error is the source's. The FIRST worker's
//     response is returned (its diagnostics match the first attempt), nobody
//     is charged and there are no further retries;
//   - the retry cannot run (no capacity, rejected, cancelled): the first
//     worker's response is returned and nothing is charged.
//
// The archive build handlers (Flutter, Unity, ...) never come through here.

// compileRetry remembers the first attempt of a request whose compile error
// is being retried, so its response can still be returned.
type compileRetry struct {
	first compileAttempt
}

// compileAttempt is the per-attempt state of a compileRun that a later
// attempt overwrites.
type compileAttempt struct {
	worker           *registry.WorkerInfo
	dispatchInfo     scheduler.DispatchInfo
	selection        schedulerSelection
	resp             *pb.CompileResponse
	workerLatency    time.Duration
	queueTime        time.Duration
	taskStartTime    time.Time
	activeAtDispatch int32
	dispatchSeq      int64
	dispatchTS       time.Time
	candidates       []DispatchCandidate
}

func (st *compileRun) captureAttempt() compileAttempt {
	return compileAttempt{
		worker: st.worker, dispatchInfo: st.dispatchInfo, selection: st.selection, resp: st.resp,
		workerLatency: st.workerLatency, queueTime: st.queueTime,
		taskStartTime: st.taskStartTime, activeAtDispatch: st.activeAtDispatch,
		dispatchSeq: st.dispatchSeq, dispatchTS: st.dispatchTS, candidates: st.candidates,
	}
}

func (st *compileRun) restoreAttempt(a compileAttempt) {
	st.worker, st.dispatchInfo, st.resp, st.err = a.worker, a.dispatchInfo, a.resp, nil
	st.selection = a.selection
	st.workerLatency, st.queueTime = a.workerLatency, a.queueTime
	st.taskStartTime, st.activeAtDispatch = a.taskStartTime, a.activeAtDispatch
	st.dispatchSeq, st.dispatchTS, st.candidates = a.dispatchSeq, a.dispatchTS, a.candidates
}

// compileFailed reports whether the forward completed with a compiler
// failure: the worker ran the compile and it did not produce an object. A
// negative exit code is the worker's own compile timeout, a TIMEOUT status
// the same; neither says anything about the toolchain.
func compileFailed(resp *pb.CompileResponse, err error) bool {
	return err == nil && resp != nil &&
		resp.Status == pb.TaskStatus_STATUS_FAILED && resp.ExitCode >= 0 &&
		// The worker reports a compile cut short by its own deadline or the
		// client going away this way; retrying would only repeat the wait.
		!strings.HasPrefix(resp.Stderr, "execution error:")
}

// canRetryCompile reports whether st's last attempt is a compile error that
// should be retried on another worker: the request has not been retried yet,
// the client is still waiting, and another eligible worker with a free slot
// exists. Only one eligible worker means no retry.
func (s *Server) canRetryCompile(ctx context.Context, st *compileRun) bool {
	if st.retry != nil || ctx.Err() != nil || !compileFailed(st.resp, st.err) {
		return false
	}
	skip := map[string]struct{}{st.worker.ID: {}}
	for _, id := range st.excludedWorkers() {
		skip[id] = struct{}{}
	}
	return s.eligibleElsewhere(st, skip, true)
}

// retryCompileErrorElsewhere starts the single retry of a compile error when
// canRetryCompile allows it: it settles the failed attempt exactly once
// (registry, slot, scheduler outcome — as failover does, and before the
// re-dispatch overwrites a learner's pending decision), hides that worker
// from the next selection and returns true.
func (s *Server) retryCompileErrorElsewhere(ctx context.Context, st *compileRun) bool {
	if !s.canRetryCompile(ctx, st) {
		return false
	}
	failedID := st.worker.ID
	first := st.captureAttempt()
	s.registry.DecrementTasks(failedID, false, time.Duration(st.resp.CompilationTimeMs)*time.Millisecond)
	s.releaseWorkerSlot(st.m, failedID)
	st.unbooked = true
	s.recordSchedulerReward(st, false)
	st.rewarded = true
	st.retry = &compileRetry{first: first}
	s.signalDispatchCapacity()

	log.Debug().
		Str("task_id", st.req.TaskId).
		Str("worker_id", failedID).
		Msg("Compile failed; retrying once on another worker")
	return true
}

// finishCompileRetry settles the outcome of the retry attempt in st.
func (s *Server) finishCompileRetry(ctx context.Context, st *compileRun) {
	switch {
	case compileSuccess(st.resp, st.err):
		s.recordRetryVerdict(st)
	case compileFailed(st.resp, st.err) && ctx.Err() == nil:
		// Both workers failed: a genuine source error. Settle the retry
		// attempt, then answer with the first worker's response.
		s.registry.DecrementTasks(st.worker.ID, false, time.Duration(st.resp.CompilationTimeMs)*time.Millisecond)
		s.releaseWorkerSlot(st.m, st.worker.ID)
		s.recordSchedulerReward(st, false)
		s.signalDispatchCapacity()
		s.reportFirstWorkerHealthy(st)
		st.restoreAttempt(st.retry.first)
		st.unbooked, st.rewarded = true, true
	}
	// Anything else (worker error, cancellation) flows through the normal
	// completion path for the retry attempt.
}

// abandonCompileRetry gives up a retry that could not run and answers with
// the first worker's response. Its slot and scheduler outcome were settled
// when the retry started; the caller releases whatever the retry booked.
func (s *Server) abandonCompileRetry(st *compileRun) {
	s.reportFirstWorkerHealthy(st)
	st.restoreAttempt(st.retry.first)
	st.unbooked, st.rewarded = true, true
	s.signalDispatchCapacity()
}

// reportFirstWorkerHealthy reports to the first worker's circuit breaker the
// success that was withheld while its compile error awaited the retry's
// verdict: the error turned out to be the source's, or could not be judged.
func (s *Server) reportFirstWorkerHealthy(st *compileRun) {
	if s.circuitManager != nil {
		s.circuitManager.ReportResult(st.retry.first.worker.ID, nil)
	}
}

// recordRetryVerdict charges the first worker with a "failed here, succeeded
// elsewhere" verdict now that the retry on another worker completed:
//   - a Warn log with an excerpt of the first worker's stderr;
//   - a failure on its circuit breaker (consulted by the learning schedulers);
//   - a count toward quarantine, the scheduler-independent exclusion for
//     schedulers that ignore circuit state (see workerQuarantine).
func (s *Server) recordRetryVerdict(st *compileRun) {
	first := st.retry.first
	log.Warn().
		Str("task_id", st.req.TaskId).
		Str("failed_worker", first.worker.ID).
		Str("succeeded_worker", st.worker.ID).
		Int32("exit_code", first.resp.ExitCode).
		Str("stderr_excerpt", stderrExcerpt(first.resp.Stderr)).
		Msg("Worker failed a compile that another worker completed; suspect a toolchain mismatch on the failing worker")

	if s.circuitManager != nil {
		s.circuitManager.ReportResult(first.worker.ID, errCompiledElsewhere)
	}
	if s.quarantine == nil || !st.preprocessed {
		return
	}
	s.quarantine.recordVerdict(first.worker.ID, func() bool {
		skip := map[string]struct{}{first.worker.ID: {}}
		return s.eligibleElsewhere(st, skip, false)
	})
}

// errCompiledElsewhere is the failure reported to a worker's circuit breaker
// when it failed a compile another worker completed.
var errCompiledElsewhere = errors.New("compile failed here but succeeded on another worker")

// maxStderrExcerpt bounds the diagnostics copied into the verdict log line.
const maxStderrExcerpt = 400

// stderrExcerpt shortens compiler diagnostics for a log line: whitespace is
// collapsed and the tail, which holds the actual error, is kept.
func stderrExcerpt(stderr string) string {
	text := strings.Join(strings.Fields(stderr), " ")
	if len(text) <= maxStderrExcerpt {
		return text
	}
	return "..." + strings.ToValidUTF8(text[len(text)-maxStderrExcerpt:], "")
}
