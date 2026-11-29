package resilience

import (
	"errors"
	"testing"
	"time"
)

func TestCircuitManager_ReportResult(t *testing.T) {
	cfg := DefaultCircuitConfig()
	cfg.Timeout = 50 * time.Millisecond
	m := NewCircuitManager(cfg)

	boom := errors.New("boom")
	m.ReportResult("w", nil)
	m.ReportResult("w", boom)
	if m.IsOpen("w") {
		t.Fatal("circuit open below MinRequests")
	}
	m.ReportResult("w", boom)
	m.ReportResult("w", boom)
	if !m.IsOpen("w") {
		t.Fatalf("state = %v, want OPEN after repeated failures", m.GetState("w"))
	}
	// Reports while open are dropped, not panics or state changes.
	m.ReportResult("w", nil)
	if !m.IsOpen("w") {
		t.Fatal("a success reported while open closed the circuit")
	}

	// After the cooldown a success closes the half-open circuit.
	time.Sleep(80 * time.Millisecond)
	if got := m.GetState("w"); got != CircuitHalfOpen {
		t.Fatalf("state after cooldown = %v, want HALF_OPEN", got)
	}
	for i := 0; i < int(cfg.MaxRequests); i++ {
		m.ReportResult("w", nil)
	}
	if got := m.GetState("w"); got != CircuitClosed {
		t.Fatalf("state after successful probes = %v, want CLOSED", got)
	}

	if m.IsOpen("other") {
		t.Error("untouched worker reported open")
	}
}
