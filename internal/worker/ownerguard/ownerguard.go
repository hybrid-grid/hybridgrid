// Package ownerguard keeps a worker from competing with its machine's owner.
//
// Workers are other people's machines. When the owner's own work (anything
// that is not this worker or what it started) uses more than Limit percent
// of the CPU, the worker is "owner busy": it refuses new work, the
// coordinator routes around it, and a long build running on it is given
// back once the owner has needed the machine for YieldAfter. It becomes
// available again only when that use falls below Resume, so a load
// hovering at the limit does not flap.
//
// This is the cycle-stealing policy of HTCondor (START/SUSPEND/PREEMPT on
// the owner's load) and BOINC ("suspend when non-BOINC CPU usage is
// above"): judge the owner's use, never the worker's own, which its
// parallelism limit already bounds.
package ownerguard

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

// ErrOwnerBusy is the reason a build is given back to the coordinator.
var ErrOwnerBusy = fmt.Errorf("%w: the machine's owner needs it", progress.ErrGiveBack)

// Config sets the guard's thresholds, in percent of the whole machine.
type Config struct {
	// Limit marks the worker owner busy when the owner's smoothed CPU use
	// reaches it. Zero or less disables the guard.
	Limit float64
	// Resume marks it available again below this. By default it is
	// 15 percentage points below Limit, with a floor of half of Limit.
	Resume float64
	// YieldAfter gives a running long build back once the worker has been
	// owner busy this long. Zero never gives builds back.
	YieldAfter time.Duration
	// Alpha smooths the samples (default 0.5: with 2 s samples, a spike
	// shorter than a few seconds does not trip the guard).
	Alpha float64
}

// Guard tracks the owner's CPU use. A nil *Guard is a disabled guard.
type Guard struct {
	cfg Config
	now func() time.Time

	mu        sync.Mutex
	foreign   float64
	primed    bool
	busy      bool
	busySince time.Time
	onChange  func(busy bool, foreign float64)
}

// New returns a guard, or nil when cfg.Limit disables it.
func New(cfg Config) *Guard {
	cfg = normalized(cfg)
	if cfg.Limit == 0 {
		return nil
	}
	return &Guard{cfg: cfg, now: time.Now}
}

// NewManaged creates a guard that can be enabled or disabled while running.
func NewManaged(cfg Config) *Guard {
	return &Guard{cfg: normalized(cfg), now: time.Now}
}

func normalized(cfg Config) Config {
	if !(cfg.Limit > 0) {
		return Config{}
	}
	cfg.Limit = math.Min(cfg.Limit, 100)
	if !(cfg.Resume > 0 && cfg.Resume < cfg.Limit) {
		cfg.Resume = math.Max(cfg.Limit-15, cfg.Limit/2)
	}
	if !(cfg.Alpha > 0 && cfg.Alpha <= 1) {
		cfg.Alpha = 0.5
	}
	return cfg
}

// Configure applies new thresholds to the current observation. Repeated
// copies of the same settings leave the smoothing and busy timer intact.
func (g *Guard) Configure(cfg Config) {
	cfg = normalized(cfg)
	g.mu.Lock()
	if g.cfg == cfg {
		g.mu.Unlock()
		return
	}
	was := g.busy
	g.cfg = cfg
	if cfg.Limit == 0 {
		g.foreign, g.primed, g.busy = 0, false, false
	} else if g.primed {
		g.updateBusy()
	}
	fn, busy, foreign := g.onChange, g.busy, g.foreign
	g.mu.Unlock()
	if busy != was && fn != nil {
		fn(busy, foreign)
	}
}

func (g *Guard) updateBusy() {
	switch {
	case !g.busy && g.foreign >= g.cfg.Limit:
		g.busy, g.busySince = true, g.now()
	case g.busy && g.foreign < g.cfg.Resume:
		g.busy = false
	}
}

// OnChange registers fn, called (without the guard's lock) when the
// worker becomes owner busy or available again.
func (g *Guard) OnChange(fn func(busy bool, foreign float64)) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.onChange = fn
	g.mu.Unlock()
}

// Observe feeds one reading of the owner's CPU use (0..100).
func (g *Guard) Observe(foreignPercent float64) {
	if g == nil || math.IsNaN(foreignPercent) {
		return
	}
	g.mu.Lock()
	if g.cfg.Limit == 0 {
		g.mu.Unlock()
		return
	}
	if g.primed {
		g.foreign = g.cfg.Alpha*foreignPercent + (1-g.cfg.Alpha)*g.foreign
	} else {
		g.foreign, g.primed = foreignPercent, true
	}
	was := g.busy
	g.updateBusy()
	fn, busy, foreign := g.onChange, g.busy, g.foreign
	g.mu.Unlock()
	if busy != was && fn != nil {
		fn(busy, foreign)
	}
}

// Busy reports whether the owner currently needs the machine.
func (g *Guard) Busy() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.busy
}

// Foreign is the owner's smoothed CPU use (0..100).
func (g *Guard) Foreign() float64 {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.foreign
}

// Yield tells a running long build whether to give itself back: once the
// owner has needed the machine for YieldAfter. It is a progress.Config
// Yield function.
func (g *Guard) Yield() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg.YieldAfter > 0 && g.busy && g.now().Sub(g.busySince) >= g.cfg.YieldAfter {
		return fmt.Errorf("%w (other programs use %.0f%% of the CPU)", ErrOwnerBusy, g.foreign)
	}
	return nil
}

// IsOwnerBusy reports whether err gave a build back for the owner.
func IsOwnerBusy(err error) bool { return errors.Is(err, ErrOwnerBusy) }
