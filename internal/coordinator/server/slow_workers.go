package server

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/slowness"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
)

// Slow workers are avoided softly: a selection first runs without them and
// falls back to the full set when that finds nobody, so a cluster whose
// only matching worker is slow still builds (slowly) instead of failing.
// This applies to every scheduler, since it works on the registry view the
// scheduler reads, and to project builds, which bypass the scheduler.

// slowClassCompile is the slowness class of C/C++ compiles.
const slowClassCompile = "cpp"

func newSlownessTracker(ratio float64) *slowness.Tracker {
	cfg := slowness.DefaultConfig()
	cfg.Ratio = ratio
	t := slowness.New(cfg)
	t.OnChange(func(workerID string, slow bool, factor float64) {
		if slow {
			log.Warn().Str("worker_id", workerID).Float64("factor", factor).
				Msg("Worker is running well below its usual speed; new work avoids it")
			return
		}
		log.Info().Str("worker_id", workerID).Float64("factor", factor).
			Msg("Worker is back to its usual speed")
	})
	return t
}

// slowWorkerIDs lists the workers new work should avoid: slow ones, and
// those whose owner needs the machine (owner_busy.go).
func (s *Server) slowWorkerIDs() []string {
	return append(s.slowness.SlowWorkers(), s.ownerBusyIDs()...)
}

// observeCompile scores a finished compile attempt for slow-worker
// detection: a completed compile by the time the worker spent on it, an
// attempt that ended without any result by how long it had run. Compile
// errors say nothing about speed and are ignored.
func (s *Server) observeCompile(st *compileRun) {
	if s.slowness == nil || st.worker == nil {
		return
	}
	size := st.sizes.total()
	if resp := st.resp; resp != nil {
		if resp.Status == pb.TaskStatus_STATUS_COMPLETED && resp.CompilationTimeMs > 0 {
			s.slowness.ObserveCompleted(st.worker.ID, slowClassCompile, size,
				time.Duration(resp.CompilationTimeMs)*time.Millisecond)
		}
		return
	}
	if isAbandoned(st.err) && !st.dispatchTS.IsZero() {
		s.slowness.ObserveAbandoned(st.worker.ID, slowClassCompile, size, time.Since(st.dispatchTS))
	}
}

// observeBuildTimeout flags a worker whose project build ran out of time or
// that gave the build back because it stalled (slow), or because its owner
// needs the machine (owner busy). Project builds are too varied for a
// duration reference, but any of these is evidence enough.
func (s *Server) observeBuildTimeout(workerID string, err error) {
	reason := giveback.ReasonOf(err)
	if reason == giveback.ReasonOwnerBusy {
		s.markOwnerBusy(workerID)
		return
	}
	if s.slowness == nil {
		return
	}
	if isTimeout(err) || reason == giveback.ReasonStalled {
		s.slowness.MarkSlow(workerID)
	}
}

// isAbandoned reports whether err ended an attempt without a result
// because time ran out or the caller gave up.
func isAbandoned(err error) bool {
	if isTimeout(err) || errors.Is(err, context.Canceled) {
		return true
	}
	return status.Code(err) == codes.Canceled
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded
}

// withoutSlow returns ids plus the slow workers, or nil when no worker is
// slow (the caller then has nothing to retry).
func withoutSlow(ids []string, slow []string) []string {
	if len(slow) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids)+len(slow))
	out = append(out, ids...)
	return append(out, slow...)
}

// notSlow wraps a selection filter so it also rejects slow workers.
func notSlow(filter func(*registry.WorkerInfo) bool, slow []string) func(*registry.WorkerInfo) bool {
	set := make(map[string]struct{}, len(slow))
	for _, id := range slow {
		set[id] = struct{}{}
	}
	return func(w *registry.WorkerInfo) bool {
		if _, skip := set[w.ID]; skip {
			return false
		}
		return filter(w)
	}
}
