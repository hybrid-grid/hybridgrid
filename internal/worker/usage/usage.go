// Package usage samples the worker machine's live CPU and memory use, for
// the dashboard's per-worker resource charts.
package usage

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
)

// Sample is one reading of the whole machine (not just this process).
type Sample struct {
	At time.Time
	// CPUPercent is system-wide utilisation across all cores, 0..100.
	CPUPercent float64
	// MemoryUsedBytes is Total - Available: memory the OS cannot hand to a
	// new process right now. gopsutil's Used would also count reclaimable
	// file cache, which on macOS makes every machine look nearly full.
	MemoryUsedBytes  uint64
	MemoryTotalBytes uint64
	// Load1 is the 1-minute load average; 0 where unsupported (Windows).
	Load1 float64
	// OwnCPUPercent is the share of the whole machine (0..100, like
	// CPUPercent) used by this worker and every process it started, over
	// the same interval; 0 on the first reading.
	OwnCPUPercent float64
	// ForeignCPUPercent is CPUPercent minus OwnCPUPercent: what everything
	// else on the machine (its owner's work) uses.
	ForeignCPUPercent float64
	// ForeignCPUValid indicates that two process-tree readings were available.
	ForeignCPUValid bool
}

// Sampler takes readings. CPU percent is measured over the interval since
// the previous Sample call, so the first reading of a fresh Sampler is
// taken over a short blocking window instead.
type Sampler struct {
	primed bool

	// ownPID is the process whose tree counts as the worker's own work
	// (default: this process); readTree replaces sampleTree in tests.
	ownPID   int
	readTree func(context.Context, int) treeSample
	lastOwn  treeSample
	lastAt   time.Time
}

// firstWindow is how long the very first CPU reading blocks to measure.
const firstWindow = 200 * time.Millisecond

// Sample reads CPU, memory and load. Memory or CPU failures are errors;
// a missing load average is not.
func (s *Sampler) Sample(ctx context.Context) (Sample, error) {
	window := time.Duration(0)
	if !s.primed {
		window = firstWindow
	}
	percents, err := cpu.PercentWithContext(ctx, window, false)
	if err != nil {
		return Sample{}, fmt.Errorf("failed to read cpu usage: %w", err)
	}
	s.primed = true
	out := Sample{At: time.Now()}
	if len(percents) > 0 {
		out.CPUPercent = clampPercent(percents[0])
		s.sampleOwn(ctx, &out)
	}
	vm, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return Sample{}, fmt.Errorf("failed to read memory usage: %w", err)
	}
	out.MemoryTotalBytes = vm.Total
	if vm.Total >= vm.Available {
		out.MemoryUsedBytes = vm.Total - vm.Available
	}
	if avg, err := load.AvgWithContext(ctx); err == nil {
		out.Load1 = avg.Load1
	}
	return out, nil
}

// sampleOwn fills the worker's own and the foreign share of the CPU from
// how much CPU time the worker's process tree used since the last call.
func (s *Sampler) sampleOwn(ctx context.Context, out *Sample) {
	pid := s.ownPID
	if pid == 0 {
		pid = os.Getpid()
	}
	read := s.readTree
	if read == nil {
		read = sampleTree
	}
	current := read(ctx, pid)
	if elapsed := out.At.Sub(s.lastAt); current != nil && s.lastOwn != nil && elapsed > 0 {
		capacity := float64(elapsed) * float64(runtime.NumCPU())
		out.OwnCPUPercent = clampPercent(100 * float64(current.cpuSince(s.lastOwn, s.lastAt)) / capacity)
		out.ForeignCPUPercent = clampPercent(out.CPUPercent - out.OwnCPUPercent)
		out.ForeignCPUValid = true
	}
	s.lastOwn, s.lastAt = current, out.At
}

func clampPercent(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 100:
		return 100
	default:
		return v
	}
}
