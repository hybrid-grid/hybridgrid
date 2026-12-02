package usage

import (
	"context"
	"runtime"
	"testing"
	"time"
)

func TestSampleReadsThisMachine(t *testing.T) {
	var s Sampler
	for i := 0; i < 2; i++ { // first call primes the CPU window, second is a delta
		got, err := s.Sample(context.Background())
		if err != nil {
			t.Fatalf("Sample #%d: %v", i, err)
		}
		if got.MemoryTotalBytes == 0 {
			t.Fatalf("Sample #%d: zero total memory", i)
		}
		if got.MemoryUsedBytes > got.MemoryTotalBytes {
			t.Fatalf("Sample #%d: used %d > total %d", i, got.MemoryUsedBytes, got.MemoryTotalBytes)
		}
		if got.CPUPercent < 0 || got.CPUPercent > 100 {
			t.Fatalf("Sample #%d: cpu %v out of range", i, got.CPUPercent)
		}
		if got.At.IsZero() {
			t.Fatalf("Sample #%d: zero timestamp", i)
		}
	}
}

func TestClampPercent(t *testing.T) {
	for in, want := range map[float64]float64{-3: 0, 0: 0, 42.5: 42.5, 100: 100, 130: 100} {
		if got := clampPercent(in); got != want {
			t.Errorf("clampPercent(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestSampleOwn_SplitsOwnAndForeignCPU(t *testing.T) {
	var used time.Duration
	s := &Sampler{ownPID: 1, readTree: func(context.Context, int) treeSample {
		return treeSample{{pid: 1}: used}
	}}
	at := time.Unix(1_000_000, 0)

	first := Sample{At: at, CPUPercent: 50}
	s.sampleOwn(t.Context(), &first)
	if first.ForeignCPUValid {
		t.Fatal("first reading has no process CPU baseline")
	}

	// Over 2 s the worker's tree used a quarter of the machine.
	used += time.Duration(float64(2*time.Second) * float64(runtime.NumCPU()) / 4)
	second := Sample{At: at.Add(2 * time.Second), CPUPercent: 60}
	s.sampleOwn(t.Context(), &second)
	if !second.ForeignCPUValid {
		t.Fatal("second reading should have a process CPU baseline")
	}
	if d := second.OwnCPUPercent - 25; d < -0.01 || d > 0.01 {
		t.Fatalf("own = %v, want 25", second.OwnCPUPercent)
	}
	if d := second.ForeignCPUPercent - 35; d < -0.01 || d > 0.01 {
		t.Fatalf("foreign = %v, want 35", second.ForeignCPUPercent)
	}

	// The worker alone keeps the machine busy: nothing is foreign.
	used += 2 * time.Second * time.Duration(runtime.NumCPU())
	third := Sample{At: at.Add(4 * time.Second), CPUPercent: 100}
	s.sampleOwn(t.Context(), &third)
	if third.ForeignCPUPercent != 0 {
		t.Fatalf("foreign = %v while the worker used the whole machine", third.ForeignCPUPercent)
	}
}

func TestSampleOwn_UnreadableTreeHasNoForeignReading(t *testing.T) {
	s := &Sampler{ownPID: 1, readTree: func(context.Context, int) treeSample { return nil }}
	got := Sample{At: time.Now(), CPUPercent: 70}
	s.sampleOwn(t.Context(), &got)
	if got.ForeignCPUValid {
		t.Fatal("unreadable process tree reported foreign CPU usage")
	}
}

func TestTreeSample_ExitedChildDoesNotEraseCPUProgress(t *testing.T) {
	at := time.Unix(1_000_000, 0)
	root := processIdentity{pid: 1}
	oldChild := processIdentity{pid: 2, startedMS: at.Add(-time.Minute).UnixMilli()}
	newChild := processIdentity{pid: 2, startedMS: at.Add(time.Second).UnixMilli()}
	before := treeSample{root: time.Second, oldChild: time.Minute}
	after := treeSample{root: 2 * time.Second, newChild: 500 * time.Millisecond}
	if got := after.cpuSince(before, at); got != 1500*time.Millisecond {
		t.Fatalf("cpuSince() = %v, want 1.5s", got)
	}
}
