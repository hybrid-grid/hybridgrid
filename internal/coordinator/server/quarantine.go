package server

import (
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// Quarantine tuning. A "verdict" is one request that failed to compile on a
// worker and then compiled fine on another: evidence that the worker's
// toolchain, not the source, is the problem. The values are deliberately
// conservative constants rather than flags: three independent requests
// within ten minutes is not a coincidence, and five minutes is long enough to
// stop a mismatched worker eating a retry per file yet short enough that a
// fixed worker rejoins on its own (re-registering releases it at once).
const (
	quarantineThreshold = 3
	quarantineWindow    = 10 * time.Minute
	quarantineCooldown  = 5 * time.Minute
)

// workerQuarantine takes workers out of C/C++ preprocessed dispatch after
// repeated "failed here, succeeded elsewhere" verdicts. It is independent of
// the circuit breaker because the default schedulers (leastloaded, simple,
// p90) ignore circuit state; instead the exclusion is applied in the
// registry view every scheduler reads (excludingRegistry).
type workerQuarantine struct {
	now func() time.Time

	mu       sync.Mutex
	verdicts map[string][]time.Time // worker ID -> recent verdict times
	until    map[string]time.Time   // worker ID -> quarantined until
}

func newWorkerQuarantine() *workerQuarantine {
	return &workerQuarantine{
		now:      time.Now,
		verdicts: make(map[string][]time.Time),
		until:    make(map[string]time.Time),
	}
}

// isQuarantined reports whether the worker is currently quarantined,
// releasing it (with a log line) when its cooldown has elapsed.
func (q *workerQuarantine) isQuarantined(id string) bool {
	q.mu.Lock()
	until, ok := q.until[id]
	if !ok {
		q.mu.Unlock()
		return false
	}
	if q.now().Before(until) {
		q.mu.Unlock()
		return true
	}
	delete(q.until, id)
	q.mu.Unlock()
	log.Warn().Str("worker_id", id).Msg("Worker released from compile quarantine: cooldown elapsed")
	return false
}

// release lifts a quarantine and forgets earlier verdicts, e.g. when the
// worker re-registers (it may have been fixed or upgraded).
func (q *workerQuarantine) release(id, reason string) {
	q.mu.Lock()
	_, was := q.until[id]
	delete(q.until, id)
	delete(q.verdicts, id)
	q.mu.Unlock()
	if was {
		log.Warn().Str("worker_id", id).Str("reason", reason).Msg("Worker released from compile quarantine")
	}
}

// recordVerdict counts one "failed here, succeeded elsewhere" verdict against
// the worker. When it reaches quarantineThreshold within quarantineWindow the
// worker is quarantined for quarantineCooldown — unless canQuarantine reports
// that no other worker could take its place, because quarantining the last
// eligible worker would turn a toolchain problem into an outage. It returns
// whether the worker is now quarantined by this call.
func (q *workerQuarantine) recordVerdict(id string, canQuarantine func() bool) bool {
	q.mu.Lock()
	now := q.now()
	recent := q.verdicts[id][:0:0]
	for _, ts := range q.verdicts[id] {
		if now.Sub(ts) < quarantineWindow {
			recent = append(recent, ts)
		}
	}
	recent = append(recent, now)
	q.verdicts[id] = recent
	count := len(recent)
	_, already := q.until[id]
	q.mu.Unlock()

	if count < quarantineThreshold || already {
		return false
	}
	// canQuarantine inspects the registry and this quarantine; it must run
	// without q.mu held.
	if !canQuarantine() {
		log.Warn().
			Str("worker_id", id).
			Int("verdicts", count).
			Msg("Worker keeps failing compiles that other workers complete, but is the last eligible worker; not quarantining it")
		return false
	}

	q.mu.Lock()
	q.until[id] = q.now().Add(quarantineCooldown)
	delete(q.verdicts, id)
	q.mu.Unlock()
	log.Warn().
		Str("worker_id", id).
		Int("verdicts", count).
		Dur("window", quarantineWindow).
		Dur("cooldown", quarantineCooldown).
		Msg("Worker quarantined from C/C++ compiles: it repeatedly fails compiles that other workers complete (toolchain mismatch?)")
	return true
}
