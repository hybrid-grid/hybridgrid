package server

import (
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestQuarantine() (*workerQuarantine, *fakeClock) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	q := newWorkerQuarantine()
	q.now = clock.Now
	return q, clock
}

func always() bool { return true }

func TestWorkerQuarantine_EngagesAfterThresholdAndReleasesAfterCooldown(t *testing.T) {
	q, clock := newTestQuarantine()

	for i := 1; i < quarantineThreshold; i++ {
		if q.recordVerdict("w", always) || q.isQuarantined("w") {
			t.Fatalf("quarantined after %d verdicts, want only at %d", i, quarantineThreshold)
		}
	}
	if !q.recordVerdict("w", always) || !q.isQuarantined("w") {
		t.Fatalf("not quarantined after %d verdicts", quarantineThreshold)
	}

	clock.advance(quarantineCooldown - time.Second)
	if !q.isQuarantined("w") {
		t.Error("released before the cooldown elapsed")
	}
	clock.advance(2 * time.Second)
	if q.isQuarantined("w") {
		t.Error("still quarantined after the cooldown")
	}
	// Verdicts start from zero after a quarantine.
	if q.recordVerdict("w", always) {
		t.Error("one fresh verdict re-quarantined a released worker")
	}
}

func TestWorkerQuarantine_OldVerdictsExpire(t *testing.T) {
	q, clock := newTestQuarantine()
	for i := 0; i < quarantineThreshold-1; i++ {
		q.recordVerdict("w", always)
	}
	clock.advance(quarantineWindow + time.Second)
	if q.recordVerdict("w", always) {
		t.Error("verdicts outside the window counted toward quarantine")
	}
}

func TestWorkerQuarantine_VerdictsArePerWorker(t *testing.T) {
	q, _ := newTestQuarantine()
	q.recordVerdict("a", always)
	q.recordVerdict("b", always)
	q.recordVerdict("a", always)
	if q.recordVerdict("b", always) {
		t.Error("verdicts of different workers were summed")
	}
}

func TestWorkerQuarantine_NeverQuarantinesLastEligible(t *testing.T) {
	q, _ := newTestQuarantine()
	alone := func() bool { return false }
	for i := 0; i < 3*quarantineThreshold; i++ {
		if q.recordVerdict("w", alone) {
			t.Fatal("quarantined although no other worker could take over")
		}
	}
	if q.isQuarantined("w") {
		t.Error("worker is quarantined")
	}
	// Once someone else is eligible the accumulated verdicts count.
	if !q.recordVerdict("w", always) {
		t.Error("not quarantined once another worker became eligible")
	}
}

func TestWorkerQuarantine_ReleaseOnReRegistration(t *testing.T) {
	q, _ := newTestQuarantine()
	for i := 0; i < quarantineThreshold; i++ {
		q.recordVerdict("w", always)
	}
	if !q.isQuarantined("w") {
		t.Fatal("setup: not quarantined")
	}
	q.release("w", "worker re-registered")
	if q.isQuarantined("w") {
		t.Error("still quarantined after release")
	}
}
