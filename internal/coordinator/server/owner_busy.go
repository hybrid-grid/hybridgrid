package server

import (
	"math"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

// Owner-busy workers: a worker run with --limit-usage reports when its
// machine's owner needs the CPU (internal/worker/ownerguard). New work
// avoids it, softly and for every scheduler, exactly like a slow worker
// (slow_workers.go); the worker also refuses work itself, so a report the
// coordinator has not seen yet costs one rejected attempt, not a build.

type usageRegistry interface {
	UpdateUsage(id string, foreignCPUPercent float64, ownerBusy bool, at time.Time) error
	OwnerBusyIDs(since time.Time) []string
}

// recordOwnerUsage stores a worker's reported use of its machine by others.
func (s *Server) recordOwnerUsage(workerID string, foreign float64, busy bool, at time.Time) {
	u, ok := s.registry.(usageRegistry)
	if !ok {
		return
	}
	if math.IsNaN(foreign) || foreign < 0 {
		foreign = 0
	} else if foreign > 100 {
		foreign = 100
	}
	prev, known := s.registry.Get(workerID)
	if err := u.UpdateUsage(workerID, foreign, busy, at); err != nil {
		return
	}
	if known && prev.OwnerBusy != busy {
		ev := log.Info()
		msg := "Worker's owner no longer needs the machine; it takes work again"
		if busy {
			ev, msg = log.Warn(), "Worker's owner needs the machine; new work avoids it"
		} else {
			s.signalDispatchCapacity()
		}
		ev.Str("worker_id", workerID).Float64("other_cpu_percent", foreign).Msg(msg)
	}
}

// markOwnerBusy records that a worker handed a build back for its owner,
// without waiting for its next usage report.
func (s *Server) markOwnerBusy(workerID string) {
	w, ok := s.registry.Get(workerID)
	if !ok {
		return
	}
	now := time.Now()
	s.recordOwnerUsage(workerID, w.RecentForeignCPUPercent(now), true, now)
}

// ownerBusyIDs lists the workers whose owner needs the machine now.
func (s *Server) ownerBusyIDs() []string {
	if r, ok := s.registry.(usageRegistry); ok {
		return r.OwnerBusyIDs(time.Now().Add(-registry.WorkerUsageFreshness))
	}
	return nil
}
