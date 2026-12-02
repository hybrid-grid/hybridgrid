package slowness

import (
	"sync"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestTracker(t *testing.T) (*Tracker, *fakeClock) {
	t.Helper()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	tr := New(DefaultConfig())
	tr.now = clock.now
	return tr, clock
}

const (
	class = "cpp"
	size  = 300_000
)

// warm fills the bucket and gives each worker a baseline at its own speed.
func warm(tr *Tracker, speeds map[string]time.Duration, rounds int) {
	for i := 0; i < rounds; i++ {
		for id, d := range speeds {
			tr.ObserveCompleted(id, class, size, d)
		}
	}
}

func TestNew_DisabledByRatio(t *testing.T) {
	for _, ratio := range []float64{0, -1} {
		cfg := DefaultConfig()
		cfg.Ratio = ratio
		if tr := New(cfg); tr != nil {
			t.Fatalf("New(Ratio=%v) = %v, want nil", ratio, tr)
		}
	}
	var tr *Tracker
	tr.ObserveCompleted("w", class, size, time.Second)
	tr.ObserveAbandoned("w", class, size, time.Hour)
	tr.MarkSlow("w")
	if tr.IsSlow("w") || tr.SlowWorkers() != nil || tr.Factor("w") != 0 {
		t.Fatal("nil tracker reported state")
	}
	if _, _, ok := tr.Expected(class, size); ok {
		t.Fatal("nil tracker reported an expectation")
	}
}

func TestExpected_NeedsEnoughSamples(t *testing.T) {
	tr, _ := newTestTracker(t)
	for i := 1; i < DefaultConfig().MinBucketSamples; i++ {
		tr.ObserveCompleted("w", class, size, time.Duration(i)*time.Second)
	}
	if _, _, ok := tr.Expected(class, size); ok {
		t.Fatal("bucket trusted before MinBucketSamples")
	}
	tr.ObserveCompleted("w", class, size, 10*time.Second)
	p50, p90, ok := tr.Expected(class, size)
	if !ok || p50 != 5*time.Second || p90 != 9*time.Second {
		t.Fatalf("Expected = %v, %v, %v; want 5s, 9s, true", p50, p90, ok)
	}
	if _, _, ok := tr.Expected(class, size*4); ok {
		t.Fatal("a different size bucket shared the samples")
	}
	if _, _, ok := tr.Expected("rust", size); ok {
		t.Fatal("a different class shared the samples")
	}
}

// TestSteadilySlowerWorkerIsNotSlow: a weaker machine is a capacity
// difference, not a slowdown.
func TestSteadilySlowerWorkerIsNotSlow(t *testing.T) {
	tr, _ := newTestTracker(t)
	warm(tr, map[string]time.Duration{"desktop": time.Second, "laptop": 4 * time.Second}, 50)
	if tr.IsSlow("laptop") || tr.IsSlow("desktop") {
		t.Fatalf("steady speeds flagged: laptop=%v desktop=%v", tr.IsSlow("laptop"), tr.IsSlow("desktop"))
	}
	if f := tr.Factor("laptop"); f < 0.8 || f > 1.25 {
		t.Fatalf("laptop factor = %v, want about 1", f)
	}
}

func TestSuddenSlowdownIsDetectedAndClears(t *testing.T) {
	tr, clock := newTestTracker(t)
	var mu sync.Mutex
	var changes []bool
	tr.OnChange(func(id string, slow bool, _ float64) {
		mu.Lock()
		defer mu.Unlock()
		if id == "w1" {
			changes = append(changes, slow)
		}
	})
	warm(tr, map[string]time.Duration{"w1": time.Second, "w2": time.Second}, 20)

	// The owner of w1 starts a heavy job: its compiles take 6x longer, and
	// three of them are enough to tell.
	for i := 0; i < 3 && !tr.IsSlow("w1"); i++ {
		tr.ObserveCompleted("w1", class, size, 6*time.Second)
	}
	if !tr.IsSlow("w1") {
		t.Fatalf("w1 not slow after 6x slowdown, factor %v", tr.Factor("w1"))
	}
	if got := tr.SlowWorkers(); len(got) != 1 || got[0] != "w1" {
		t.Fatalf("SlowWorkers = %v, want [w1]", got)
	}

	// Without new evidence the worker gets work again after the cooldown.
	clock.advance(DefaultConfig().Cooldown)
	if tr.IsSlow("w1") {
		t.Fatal("w1 still avoided after the cooldown")
	}

	// It recovered: normal results clear the verdict.
	for i := 0; i < 5; i++ {
		tr.ObserveCompleted("w1", class, size, time.Second)
	}
	if tr.IsSlow("w1") {
		t.Fatalf("w1 slow after recovering, factor %v", tr.Factor("w1"))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(changes) == 0 || !changes[0] {
		t.Fatalf("OnChange calls = %v, want a slow=true first", changes)
	}
}

func TestBaselineNeedsMinWorkerSamples(t *testing.T) {
	tr, _ := newTestTracker(t)
	warm(tr, map[string]time.Duration{"ref": time.Second}, 20)
	// A new worker whose first tasks are slow has no baseline to compare
	// against: those tasks become its baseline.
	for i := 0; i < DefaultConfig().MinWorkerSamples; i++ {
		tr.ObserveCompleted("new", class, size, 8*time.Second)
	}
	if tr.IsSlow("new") {
		t.Fatal("worker flagged before it had a baseline")
	}
}

func TestObserveAbandoned(t *testing.T) {
	tr, _ := newTestTracker(t)
	warm(tr, map[string]time.Duration{"w1": 4 * time.Second, "w2": 4 * time.Second}, 20)

	// Cancelled early (Ctrl-C): no evidence.
	tr.ObserveAbandoned("w1", class, size, 5*time.Second)
	if tr.IsSlow("w1") {
		t.Fatal("short abandoned attempt marked the worker slow")
	}
	// Ran 30x longer than comparable tasks before it was given up on.
	tr.ObserveAbandoned("w1", class, size, 2*time.Minute)
	if !tr.IsSlow("w1") {
		t.Fatalf("long abandoned attempt not counted, factor %v", tr.Factor("w1"))
	}
	// No reference for this bucket: ignored.
	tr.ObserveAbandoned("w2", "rust", size, time.Hour)
	if tr.IsSlow("w2") {
		t.Fatal("abandoned attempt without a reference marked the worker slow")
	}
}

func TestMarkSlow(t *testing.T) {
	tr, clock := newTestTracker(t)
	calls := 0
	tr.OnChange(func(string, bool, float64) { calls++ })
	tr.MarkSlow("w1")
	tr.MarkSlow("w1")
	if !tr.IsSlow("w1") {
		t.Fatal("MarkSlow did not mark the worker")
	}
	if calls != 1 {
		t.Fatalf("OnChange called %d times, want 1", calls)
	}
	clock.advance(DefaultConfig().Cooldown)
	if tr.IsSlow("w1") {
		t.Fatal("MarkSlow outlasted the cooldown")
	}
}

func TestForget(t *testing.T) {
	tr, _ := newTestTracker(t)
	tr.MarkSlow("gone")
	tr.MarkSlow("kept")
	tr.Forget(map[string]bool{"kept": true})
	if tr.IsSlow("gone") || !tr.IsSlow("kept") {
		t.Fatalf("Forget: gone=%v kept=%v", tr.IsSlow("gone"), tr.IsSlow("kept"))
	}
}

func TestScoreIsCapped(t *testing.T) {
	tr, _ := newTestTracker(t)
	warm(tr, map[string]time.Duration{"w1": time.Second, "w2": time.Second}, 20)
	tr.ObserveCompleted("w1", class, size, 24*time.Hour)
	if f := tr.Factor("w1"); f > DefaultConfig().MaxScore {
		t.Fatalf("factor %v exceeds MaxScore", f)
	}
}

func TestConcurrentUse(t *testing.T) {
	tr, _ := newTestTracker(t)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			id := string(rune('a' + g))
			for i := 0; i < 200; i++ {
				tr.ObserveCompleted(id, class, size, time.Duration(i%7+1)*time.Second)
				tr.ObserveAbandoned(id, class, size, time.Minute)
				_ = tr.IsSlow(id)
				_ = tr.SlowWorkers()
				_, _, _ = tr.Expected(class, size)
			}
		}(g)
	}
	wg.Wait()
}
