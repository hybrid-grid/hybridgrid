package ownerguard

import (
	"errors"
	"testing"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newGuard(cfg Config) (*Guard, *clock) {
	c := &clock{t: time.Unix(1_000_000, 0)}
	g := New(cfg)
	g.now = c.now
	return g, c
}

func TestNew_Disabled(t *testing.T) {
	if New(Config{}) != nil || New(Config{Limit: -1}) != nil {
		t.Fatal("a guard without a limit was built")
	}
	var g *Guard
	g.Observe(100)
	if g.Busy() || g.Foreign() != 0 || g.Yield() != nil {
		t.Fatal("a nil guard reported state")
	}
}

func TestDefaults(t *testing.T) {
	g := New(Config{Limit: 80})
	if g.cfg.Resume != 65 || g.cfg.Alpha != 0.5 {
		t.Fatalf("defaults: resume=%v alpha=%v, want 65 and 0.5", g.cfg.Resume, g.cfg.Alpha)
	}
	if g := New(Config{Limit: 10}); g.cfg.Resume != 5 {
		t.Fatalf("resume for a low limit = %v, want 5", g.cfg.Resume)
	}
	if g := New(Config{Limit: 80, Resume: 90}); g.cfg.Resume != 65 {
		t.Fatalf("a resume above the limit was kept: %v", g.cfg.Resume)
	}
}

func TestHysteresis(t *testing.T) {
	g, _ := newGuard(Config{Limit: 80})
	var changes []bool
	g.OnChange(func(busy bool, _ float64) { changes = append(changes, busy) })

	g.Observe(30)
	if g.Busy() {
		t.Fatal("busy at 30%")
	}
	// A one-sample spike is smoothed away.
	g.Observe(100)
	if g.Busy() {
		t.Fatalf("one spike tripped the guard (smoothed %v)", g.Foreign())
	}
	g.Observe(95)
	g.Observe(95)
	if !g.Busy() {
		t.Fatalf("not busy after sustained 95%% (smoothed %v)", g.Foreign())
	}
	// Between resume and limit: stays busy.
	for i := 0; i < 5; i++ {
		g.Observe(72)
	}
	if !g.Busy() {
		t.Fatalf("left busy at 72%%, above the 65%% resume (smoothed %v)", g.Foreign())
	}
	for i := 0; i < 5; i++ {
		g.Observe(40)
	}
	if g.Busy() {
		t.Fatalf("still busy at 40%% (smoothed %v)", g.Foreign())
	}
	if len(changes) != 2 || !changes[0] || changes[1] {
		t.Fatalf("OnChange calls = %v, want [true false]", changes)
	}
}

func TestYield(t *testing.T) {
	g, c := newGuard(Config{Limit: 80, YieldAfter: 2 * time.Minute})
	if g.Yield() != nil {
		t.Fatal("yield while available")
	}
	g.Observe(99)
	if !g.Busy() {
		t.Fatal("not busy at 99%")
	}
	c.advance(time.Minute)
	if g.Yield() != nil {
		t.Fatal("yield before YieldAfter")
	}
	c.advance(time.Minute)
	err := g.Yield()
	if !IsOwnerBusy(err) || !errors.Is(err, progress.ErrGiveBack) {
		t.Fatalf("Yield = %v, want ErrOwnerBusy wrapping ErrGiveBack", err)
	}

	never, _ := newGuard(Config{Limit: 80})
	never.Observe(100)
	if never.Yield() != nil {
		t.Fatal("YieldAfter 0 gave a build back")
	}
}

func TestGuard_ConfigureWhileRunning(t *testing.T) {
	g := NewManaged(Config{})
	c := &clock{t: time.Unix(1_000_000, 0)}
	g.now = c.now
	g.Observe(95)
	if g.Busy() {
		t.Fatal("local guard should be disabled")
	}

	policy := Config{Limit: 80, YieldAfter: time.Minute}
	g.Configure(policy)
	g.Observe(95)
	if !g.Busy() || g.Yield() != nil {
		t.Fatal("expected a busy guard before its yield deadline")
	}
	c.advance(time.Minute)
	g.Configure(policy)
	if !IsOwnerBusy(g.Yield()) {
		t.Fatal("heartbeat with identical policy reset the yield timer")
	}
	g.Configure(Config{})
	if g.Busy() || g.Yield() != nil {
		t.Fatal("disabled policy did not release the guard")
	}
}
