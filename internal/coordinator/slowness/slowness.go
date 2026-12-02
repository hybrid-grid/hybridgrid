// Package slowness tells when a worker has become abnormally slow, so the
// coordinator can route work around it.
//
// "Slow" is relative to the worker itself, not to the cluster. A laptop that
// always compiles at half the speed of a desktop is a capacity difference the
// scheduler already weighs; what this package detects is a worker running
// well below its own usual speed: its owner started a heavy job, it is
// swapping, it is thermally throttled. Each task is scored as
//
//	r = duration / p50(duration of comparable tasks on the whole cluster)
//
// where comparable means the same task class and size bucket (powers of two
// of the input size). Per worker, a fast EWMA of r follows its current speed
// and a slow EWMA its usual speed (the baseline). The worker is slow while
//
//	fast / baseline ≥ Ratio
//
// The baseline barely moves while the worker is slow, so a slowdown is not
// absorbed into "usual". A slow worker gets new work again after Cooldown
// without fresh evidence; its next result either clears or renews the state.
//
// Tasks that never finish count too: an attempt abandoned after running much
// longer than comparable tasks (ObserveAbandoned), or a build that hit its
// timeout (MarkSlow), is evidence of slowness even without a duration.
//
// This follows the straggler literature: compare against the task's normal
// duration rather than a fixed timeout (LATE, OSDI'08; Mantri, OSDI'10), and
// prefer avoiding a struggling node to piling work onto it (Wrangler,
// SoCC'14).
package slowness

import (
	"math"
	"math/bits"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Config tunes the detector. Zero fields take DefaultConfig's values, except
// Ratio: zero or negative disables detection.
type Config struct {
	// Ratio is how many times slower than its own baseline a worker must
	// be to count as slow.
	Ratio float64
	// Cooldown is how long a slow worker is avoided without new evidence.
	Cooldown time.Duration
	// Window is how many recent durations each size bucket keeps.
	Window int
	// MinBucketSamples is how many durations a bucket needs before it is
	// trusted as a reference.
	MinBucketSamples int
	// MinWorkerSamples is how many scored tasks a worker needs before its
	// baseline is trusted; until then its EWMAs are a plain mean.
	MinWorkerSamples int
	// FastAlpha and BaselineAlpha smooth the current and usual speed.
	FastAlpha     float64
	BaselineAlpha float64
	// AbandonFloor is the shortest abandoned attempt counted as evidence,
	// so cancelling a build (Ctrl-C) does not mark busy workers slow.
	AbandonFloor time.Duration
	// MaxScore caps one task's score so a single outlier cannot keep a
	// worker slow for long.
	MaxScore float64
}

// DefaultConfig returns the detector's defaults.
func DefaultConfig() Config {
	return Config{
		Ratio:            3,
		Cooldown:         time.Minute,
		Window:           128,
		MinBucketSamples: 10,
		MinWorkerSamples: 5,
		FastAlpha:        0.3,
		BaselineAlpha:    0.05,
		AbandonFloor:     10 * time.Second,
		MaxScore:         20,
	}
}

func (c Config) withDefaults() Config {
	d := DefaultConfig()
	if c.Cooldown <= 0 {
		c.Cooldown = d.Cooldown
	}
	if c.Window <= 0 {
		c.Window = d.Window
	}
	if c.MinBucketSamples <= 0 {
		c.MinBucketSamples = d.MinBucketSamples
	}
	if c.MinWorkerSamples <= 0 {
		c.MinWorkerSamples = d.MinWorkerSamples
	}
	if c.FastAlpha <= 0 || c.FastAlpha > 1 {
		c.FastAlpha = d.FastAlpha
	}
	if c.BaselineAlpha <= 0 || c.BaselineAlpha > 1 {
		c.BaselineAlpha = d.BaselineAlpha
	}
	if c.AbandonFloor <= 0 {
		c.AbandonFloor = d.AbandonFloor
	}
	if c.MaxScore <= 0 {
		c.MaxScore = d.MaxScore
	}
	return c
}

// Tracker scores finished and abandoned tasks per worker. Safe for
// concurrent use; a nil *Tracker is a disabled tracker.
type Tracker struct {
	cfg Config
	now func() time.Time

	mu       sync.Mutex
	buckets  map[string]*window
	workers  map[string]*workerState
	onChange func(workerID string, slow bool, factor float64)
}

type workerState struct {
	fast, baseline float64
	samples        int
	slow           bool
	lastEvidence   time.Time
	forcedUntil    time.Time
}

// New returns a tracker, or nil when cfg.Ratio disables detection.
func New(cfg Config) *Tracker {
	if cfg.Ratio <= 0 || math.IsNaN(cfg.Ratio) {
		return nil
	}
	return &Tracker{
		cfg:     cfg.withDefaults(),
		now:     time.Now,
		buckets: make(map[string]*window),
		workers: make(map[string]*workerState),
	}
}

// OnChange registers fn, called (without the tracker's lock) whenever a
// worker's slow verdict flips on a new observation.
func (t *Tracker) OnChange(fn func(workerID string, slow bool, factor float64)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.onChange = fn
	t.mu.Unlock()
}

// Expected returns the median and 90th percentile duration of comparable
// tasks, and whether the bucket has enough samples to be trusted.
func (t *Tracker) Expected(class string, size int) (p50, p90 time.Duration, ok bool) {
	if t == nil {
		return 0, 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.expectedLocked(bucketKey(class, size))
}

func (t *Tracker) expectedLocked(key string) (p50, p90 time.Duration, ok bool) {
	w := t.buckets[key]
	if w == nil || w.len() < t.cfg.MinBucketSamples {
		return 0, 0, false
	}
	q := w.quantiles(0.5, 0.9)
	return q[0], q[1], q[0] > 0
}

// ObserveCompleted records a task that finished on workerID in d (the time
// the worker spent on it, not the network's). The duration joins the
// cluster reference for its bucket and scores the worker.
func (t *Tracker) ObserveCompleted(workerID, class string, size int, d time.Duration) {
	if t == nil || workerID == "" || d <= 0 {
		return
	}
	key := bucketKey(class, size)
	t.mu.Lock()
	p50, _, ok := t.expectedLocked(key)
	w := t.buckets[key]
	if w == nil {
		w = newWindow(t.cfg.Window)
		t.buckets[key] = w
	}
	w.add(d)
	if !ok {
		t.mu.Unlock()
		return
	}
	notify := t.scoreLocked(workerID, float64(d)/float64(p50))
	t.mu.Unlock()
	notify()
}

// ObserveAbandoned records an attempt on workerID that ended without a
// result after running for elapsed: it timed out, or its client gave up.
// It counts only once elapsed is well past what comparable tasks take
// (Ratio times their p90, and at least AbandonFloor).
func (t *Tracker) ObserveAbandoned(workerID, class string, size int, elapsed time.Duration) {
	if t == nil || workerID == "" {
		return
	}
	t.mu.Lock()
	p50, p90, ok := t.expectedLocked(bucketKey(class, size))
	if !ok || elapsed < t.cfg.AbandonFloor || float64(elapsed) < t.cfg.Ratio*float64(p90) {
		t.mu.Unlock()
		return
	}
	notify := t.scoreLocked(workerID, float64(elapsed)/float64(p50))
	t.mu.Unlock()
	notify()
}

// MarkSlow flags workerID as slow for one Cooldown, for evidence that has no
// comparable reference, such as a project build that ran out of time.
func (t *Tracker) MarkSlow(workerID string) {
	if t == nil || workerID == "" {
		return
	}
	t.mu.Lock()
	st := t.stateLocked(workerID)
	now := t.now()
	wasSlow := t.isSlowLocked(st, now)
	st.forcedUntil = now.Add(t.cfg.Cooldown)
	st.lastEvidence = now
	fn, factor := t.onChange, st.factor()
	t.mu.Unlock()
	if !wasSlow && fn != nil {
		fn(workerID, true, factor)
	}
}

// IsSlow reports whether workerID should be avoided now.
func (t *Tracker) IsSlow(workerID string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.workers[workerID]
	return st != nil && t.isSlowLocked(st, t.now())
}

// SlowWorkers lists the workers to avoid now, sorted.
func (t *Tracker) SlowWorkers() []string {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	var ids []string
	for id, st := range t.workers {
		if t.isSlowLocked(st, now) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// Factor is how many times slower than its baseline workerID currently
// runs (0 before it has a baseline).
func (t *Tracker) Factor(workerID string) float64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if st := t.workers[workerID]; st != nil && st.samples >= t.cfg.MinWorkerSamples {
		return st.factor()
	}
	return 0
}

// Forget drops the state of workers not in keep (they left the cluster).
func (t *Tracker) Forget(keep map[string]bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.workers {
		if !keep[id] {
			delete(t.workers, id)
		}
	}
}

func (t *Tracker) stateLocked(workerID string) *workerState {
	st := t.workers[workerID]
	if st == nil {
		st = &workerState{}
		t.workers[workerID] = st
	}
	return st
}

func (t *Tracker) isSlowLocked(st *workerState, now time.Time) bool {
	if now.Before(st.forcedUntil) {
		return true
	}
	return st.slow && now.Sub(st.lastEvidence) < t.cfg.Cooldown
}

// scoreLocked folds one task score into the worker's EWMAs and returns a
// function that reports a verdict change; call it after unlocking.
func (t *Tracker) scoreLocked(workerID string, score float64) func() {
	if math.IsNaN(score) || score <= 0 {
		return func() {}
	}
	score = math.Min(score, t.cfg.MaxScore)
	st := t.stateLocked(workerID)
	now := t.now()
	wasSlow := t.isSlowLocked(st, now)
	st.samples++
	st.lastEvidence = now
	if st.samples <= t.cfg.MinWorkerSamples {
		// Plain running mean until the baseline is trusted.
		st.fast += (score - st.fast) / float64(st.samples)
		st.baseline = st.fast
		return func() {}
	}
	st.fast = ewma(st.fast, score, t.cfg.FastAlpha)
	// A slow worker's scores, and a score already Ratio times its baseline,
	// are not its usual speed: let them move the baseline only a quarter
	// as fast, so a slowdown is not learned as normal before it is even
	// detected, yet a permanent change is eventually accepted.
	alpha := t.cfg.BaselineAlpha
	if st.slow || score >= t.cfg.Ratio*st.baseline {
		alpha /= 4
	}
	st.baseline = ewma(st.baseline, score, alpha)
	st.slow = st.factor() >= t.cfg.Ratio
	isSlow := t.isSlowLocked(st, now)
	if isSlow == wasSlow || t.onChange == nil {
		return func() {}
	}
	fn, factor := t.onChange, st.factor()
	return func() { fn(workerID, isSlow, factor) }
}

func (st *workerState) factor() float64 {
	if st.baseline <= 0 {
		return 0
	}
	return st.fast / st.baseline
}

func ewma(prev, sample, alpha float64) float64 {
	return alpha*sample + (1-alpha)*prev
}

// bucketKey groups tasks of one class whose size has the same bit length
// (sizes within a factor of two).
func bucketKey(class string, size int) string {
	if size < 0 {
		size = 0
	}
	return class + "/" + strconv.Itoa(bits.Len(uint(size)))
}

// window is a ring of the most recent durations.
type window struct {
	buf  []time.Duration
	next int
	full bool
}

func newWindow(n int) *window { return &window{buf: make([]time.Duration, n)} }

func (w *window) add(d time.Duration) {
	w.buf[w.next] = d
	w.next++
	if w.next == len(w.buf) {
		w.next, w.full = 0, true
	}
}

func (w *window) len() int {
	if w.full {
		return len(w.buf)
	}
	return w.next
}

// quantiles returns the nearest-rank quantiles qs of the window.
func (w *window) quantiles(qs ...float64) []time.Duration {
	n := w.len()
	sorted := append([]time.Duration(nil), w.buf[:n]...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	out := make([]time.Duration, len(qs))
	for i, q := range qs {
		idx := int(math.Ceil(q*float64(n))) - 1
		idx = min(max(idx, 0), n-1)
		out[i] = sorted[idx]
	}
	return out
}
