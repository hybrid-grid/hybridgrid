package usage

import (
	"context"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

type processIdentity struct {
	pid       int32
	startedMS int64
}

type treeSample map[processIdentity]time.Duration

func sampleTree(ctx context.Context, pid int) treeSample {
	root, err := process.NewProcessWithContext(ctx, int32(pid))
	if err != nil {
		return nil
	}
	times := make(treeSample)
	seen := map[int32]bool{}
	var walk func(p *process.Process)
	walk = func(p *process.Process) {
		if seen[p.Pid] || ctx.Err() != nil {
			return
		}
		seen[p.Pid] = true
		if t, err := p.TimesWithContext(ctx); err == nil {
			started, _ := p.CreateTimeWithContext(ctx)
			times[processIdentity{pid: p.Pid, startedMS: started}] = time.Duration((t.User + t.System) * float64(time.Second))
		}
		children, _ := p.ChildrenWithContext(ctx)
		for _, c := range children {
			walk(c)
		}
	}
	walk(root)
	if ctx.Err() != nil || len(times) == 0 {
		return nil
	}
	return times
}

// cpuSince sums per-process deltas. An exited child dropping out of the
// tree must not subtract CPU time from children that are still working.
func (current treeSample) cpuSince(previous treeSample, since time.Time) time.Duration {
	var used time.Duration
	for process, total := range current {
		if before, ok := previous[process]; ok {
			used += max(total-before, 0)
		} else if process.startedMS >= since.UnixMilli() {
			used += total
		}
	}
	return used
}

// TrackTreeCPU returns a sampler of cumulative CPU time observed from
// this process tree since the first reading. Call it from one goroutine.
func TrackTreeCPU(ctx context.Context, pid int) func() (time.Duration, bool) {
	var last treeSample
	var lastAt time.Time
	var total time.Duration
	return func() (time.Duration, bool) {
		at := time.Now()
		current := sampleTree(ctx, pid)
		if current == nil {
			last = nil
			return total, false
		}
		if last != nil {
			total += current.cpuSince(last, lastAt)
		}
		last, lastAt = current, at
		return total, true
	}
}
