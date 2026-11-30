package metrics

import "testing"

func TestLatencyTracker_UnmeasuredWorkerGetsTheMean(t *testing.T) {
	lt := NewLatencyTrackerWithConfig(1, 100) // alpha 1: the last sample
	if got := lt.Get("new"); got != 100 {
		t.Fatalf("nothing measured: %v, want the default", got)
	}
	lt.Record("a", 2)
	lt.Record("b", 6)
	if got := lt.Get("a"); got != 2 {
		t.Fatalf("a = %v", got)
	}
	if got := lt.Get("new"); got != 4 {
		t.Fatalf("unmeasured worker = %v, want the mean 4", got)
	}
	if !lt.Measured("a") || lt.Measured("new") {
		t.Fatal("Measured wrong")
	}

	lt.Retain(map[string]bool{"b": true})
	if lt.Measured("a") || !lt.Measured("b") {
		t.Fatal("Retain kept a worker that left, or dropped one that stayed")
	}
}
