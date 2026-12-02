// Package progress watches a long build (Flutter, Unity) while it runs and
// stops it when the worker should give it back: it made no progress for
// too long (stalled), or the machine's owner needs it (Yield).
//
// A build that is slow but working is left alone; progress is any of
//
//   - output: bytes written to the build's stdout/stderr, or to a log file
//     it writes (Unity's -logFile);
//   - CPU: the build's process tree used at least MinCPU of a core over the
//     last interval.
//
// A frozen build (deadlock, waiting on a dead network peer, a process
// stopped by its owner) shows neither. Without output, a working build
// still burns CPU; without CPU, a build that downloads still writes
// progress lines. Elapsed time alone is not a signal: long builds are
// legitimate, and their timeout stays the last resort.
//
// A stopped build ends with an error wrapping ErrGiveBack, which the
// worker reports as Unavailable so the coordinator re-runs the build on
// another worker (Mantri, OSDI'10: restart a task whose remaining time
// exceeds a fresh run's).
package progress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// ErrGiveBack is wrapped by every reason a build is stopped and handed to
// another worker.
var ErrGiveBack = errors.New("build given back")

// ErrStalled: the build made no progress for Config.StallAfter.
var ErrStalled = fmt.Errorf("%w: stalled", ErrGiveBack)

// Config tunes a Watch. A zero StallAfter disables stall detection.
type Config struct {
	// StallAfter is how long a build may go without progress.
	StallAfter time.Duration
	// Interval is how often progress is sampled (default 10s).
	Interval time.Duration
	// MinCPU is the share of one core the build's processes must use over
	// an interval to count as progress (default 0.05).
	MinCPU float64
	// Yield, when set, is asked every interval whether the build must be
	// given back now; a non-nil error stops it with that error, which
	// should wrap ErrGiveBack.
	Yield func() error
}

func (c Config) withDefaults() Config {
	if c.Interval <= 0 {
		c.Interval = 10 * time.Second
	}
	if c.MinCPU <= 0 {
		c.MinCPU = 0.05
	}
	return c
}

// Enabled reports whether a Watch with this config can ever stop a build.
func (c Config) Enabled() bool { return c.StallAfter > 0 || c.Yield != nil }

// Watch follows one running build.
type Watch struct {
	cfg Config
	now func() time.Time
	// cpuTime returns the CPU time used so far by the build's process
	// tree; replaced in tests.
	cpuTime func() (time.Duration, bool)

	output atomic.Int64
	tasks  atomic.Int64

	mu    sync.Mutex
	files []string
}

// New returns a watch for one build.
func New(cfg Config) *Watch {
	return &Watch{cfg: cfg.withDefaults(), now: time.Now}
}

// Output wraps a build output writer so what passes through counts as
// progress. Lines naming a finished Gradle task are counted too (Tasks).
func (w *Watch) Output(dst io.Writer) io.Writer {
	return &tap{w: w, dst: dst}
}

// File adds a log file the build writes: its growth counts as progress.
func (w *Watch) File(path string) {
	w.mu.Lock()
	w.files = append(w.files, path)
	w.mu.Unlock()
}

// Tasks is how many Gradle task lines the build has printed so far.
func (w *Watch) Tasks() int64 { return w.tasks.Load() }

// Run samples the build whose root process is pid until ctx is done, and
// calls stop with the reason when the build must be given back. Run it in
// its own goroutine once the process has started.
func (w *Watch) Run(ctx context.Context, pid int, stop context.CancelCauseFunc) {
	if !w.cfg.Enabled() {
		return
	}
	if w.cpuTime == nil {
		w.cpuTime = treeCPU(pid)
	}
	ticker := time.NewTicker(w.cfg.Interval)
	defer ticker.Stop()
	last := w.snapshot()
	lastProgress := w.now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		cur := w.snapshot()
		now := w.now()
		if w.progressed(last, cur) {
			lastProgress = now
		}
		last = cur
		if w.cfg.StallAfter > 0 && now.Sub(lastProgress) >= w.cfg.StallAfter {
			stop(fmt.Errorf("%w: no output and no CPU use for %v", ErrStalled, w.cfg.StallAfter))
			return
		}
		if w.cfg.Yield != nil {
			if err := w.cfg.Yield(); err != nil {
				stop(err)
				return
			}
		}
	}
}

type sample struct {
	output int64
	files  int64
	cpu    time.Duration
	cpuOK  bool
}

func (w *Watch) snapshot() sample {
	s := sample{output: w.output.Load()}
	w.mu.Lock()
	files := append([]string(nil), w.files...)
	w.mu.Unlock()
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil {
			s.files += fi.Size()
		}
	}
	s.cpu, s.cpuOK = w.cpuTime()
	return s
}

func (w *Watch) progressed(prev, cur sample) bool {
	if cur.output != prev.output || cur.files != prev.files {
		return true
	}
	if !cur.cpuOK || !prev.cpuOK {
		// CPU unknown (process tree gone or unreadable): without output,
		// count it as no progress.
		return false
	}
	return float64(cur.cpu-prev.cpu) >= w.cfg.MinCPU*float64(w.cfg.Interval)
}

// tap counts output bytes and Gradle task lines on their way to dst.
type tap struct {
	w       *Watch
	dst     io.Writer
	partial []byte
}

var gradleTask = []byte("> Task :")

func (t *tap) Write(p []byte) (int, error) {
	t.w.output.Add(int64(len(p)))
	// Count task lines; keep only an unfinished line's tail between writes.
	data := append(t.partial, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		if bytes.Contains(data[:i], gradleTask) {
			t.w.tasks.Add(1)
		}
		data = data[i+1:]
	}
	if len(data) > 256 {
		data = data[len(data)-256:]
	}
	t.partial = append(t.partial[:0], data...)
	return t.dst.Write(p)
}

// treeCPU returns a sampler of the CPU time (user + system) used by pid and
// all its descendants.
func treeCPU(pid int) func() (time.Duration, bool) {
	return func() (time.Duration, bool) {
		root, err := process.NewProcess(int32(pid))
		if err != nil {
			return 0, false
		}
		var total time.Duration
		ok := false
		seen := map[int32]bool{}
		var walk func(p *process.Process)
		walk = func(p *process.Process) {
			if seen[p.Pid] {
				return
			}
			seen[p.Pid] = true
			if t, err := p.Times(); err == nil {
				total += time.Duration((t.User + t.System) * float64(time.Second))
				ok = true
			}
			children, _ := p.Children()
			for _, c := range children {
				walk(c)
			}
		}
		walk(root)
		return total, ok
	}
}
