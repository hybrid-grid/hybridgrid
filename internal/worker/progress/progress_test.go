package progress

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/worker/usage"
)

// fakeCPU is a CPU-time sampler the test advances by hand.
type fakeCPU struct{ used atomic.Int64 }

func (f *fakeCPU) sample() (time.Duration, bool) { return time.Duration(f.used.Load()), true }

func newTestWatch(cfg Config, cpu *fakeCPU) *Watch {
	w := New(cfg)
	w.cpuTime = cpu.sample
	return w
}

// runWatch runs w until it stops the build or within passes, and returns
// the cause it stopped with (nil if it did not).
func runWatch(t *testing.T, w *Watch, within time.Duration, during func()) error {
	t.Helper()
	ctx, stop := context.WithCancelCause(context.Background())
	defer stop(nil)
	done := make(chan struct{})
	go func() {
		w.Run(ctx, 0, stop)
		close(done)
	}()
	if during != nil {
		during()
	}
	select {
	case <-done:
		return context.Cause(ctx)
	case <-time.After(within):
		return nil
	}
}

var fastCfg = Config{StallAfter: 60 * time.Millisecond, Interval: 10 * time.Millisecond}

func TestWatch_StopsAStalledBuild(t *testing.T) {
	err := runWatch(t, newTestWatch(fastCfg, &fakeCPU{}), time.Second, nil)
	if !errors.Is(err, ErrStalled) || !errors.Is(err, ErrGiveBack) {
		t.Fatalf("cause = %v, want ErrStalled wrapping ErrGiveBack", err)
	}
}

func TestWatch_OutputIsProgress(t *testing.T) {
	w := newTestWatch(fastCfg, &fakeCPU{})
	var sink bytes.Buffer
	out := w.Output(&sink)
	written := make(chan struct{})
	err := runWatch(t, w, 300*time.Millisecond, func() {
		go func() {
			defer close(written)
			for i := 0; i < 30; i++ {
				_, _ = out.Write([]byte("Running Gradle task...\n"))
				time.Sleep(10 * time.Millisecond)
			}
		}()
	})
	<-written
	if err != nil {
		t.Fatalf("a build printing output was stopped: %v", err)
	}
	if sink.Len() == 0 {
		t.Fatal("output did not reach the wrapped writer")
	}
}

func TestWatch_CPUIsProgress(t *testing.T) {
	cpu := &fakeCPU{}
	w := newTestWatch(fastCfg, cpu)
	stopBurning := make(chan struct{})
	defer close(stopBurning)
	go func() {
		// Half a core: silent but working (R8, a long Kotlin compile).
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopBurning:
				return
			case <-tick.C:
				cpu.used.Add(int64(2500 * time.Microsecond))
			}
		}
	}()
	if err := runWatch(t, w, 300*time.Millisecond, nil); err != nil {
		t.Fatalf("a silent build using CPU was stopped: %v", err)
	}
}

func TestWatch_IdleCPUIsNotProgress(t *testing.T) {
	cpu := &fakeCPU{}
	w := newTestWatch(fastCfg, cpu)
	stopTicking := make(chan struct{})
	defer close(stopTicking)
	go func() {
		// 1% of a core: below MinCPU, e.g. a JVM idling on a dead socket.
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopTicking:
				return
			case <-tick.C:
				cpu.used.Add(int64(100 * time.Microsecond))
			}
		}
	}()
	if err := runWatch(t, w, time.Second, nil); !errors.Is(err, ErrStalled) {
		t.Fatalf("cause = %v, want ErrStalled for an idle build", err)
	}
}

func TestWatch_LogFileGrowthIsProgress(t *testing.T) {
	log := filepath.Join(t.TempDir(), "Editor.log")
	if err := os.WriteFile(log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w := newTestWatch(fastCfg, &fakeCPU{})
	w.File(log)
	err := runWatch(t, w, 300*time.Millisecond, func() {
		go func() {
			f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return
			}
			defer f.Close()
			for i := 0; i < 30; i++ {
				_, _ = f.WriteString("Compiling shaders...\n")
				time.Sleep(10 * time.Millisecond)
			}
		}()
	})
	if err != nil {
		t.Fatalf("a build writing its log file was stopped: %v", err)
	}
}

func TestWatch_Yield(t *testing.T) {
	errOwnerBusy := errors.Join(ErrGiveBack, errors.New("owner busy"))
	var calls atomic.Int32
	cfg := Config{Interval: 10 * time.Millisecond, Yield: func() error {
		if calls.Add(1) >= 3 {
			return errOwnerBusy
		}
		return nil
	}}
	err := runWatch(t, newTestWatch(cfg, &fakeCPU{}), time.Second, nil)
	if !errors.Is(err, errOwnerBusy) {
		t.Fatalf("cause = %v, want the yield reason", err)
	}
}

func TestWatch_DisabledDoesNothing(t *testing.T) {
	w := newTestWatch(Config{}, &fakeCPU{})
	ctx, stop := context.WithCancelCause(context.Background())
	defer stop(nil)
	done := make(chan struct{})
	go func() { w.Run(ctx, 0, stop); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a disabled watch kept running")
	}
	if context.Cause(ctx) != nil {
		t.Fatal("a disabled watch stopped the build")
	}
}

func TestTap_CountsGradleTasks(t *testing.T) {
	w := New(Config{})
	out := w.Output(&bytes.Buffer{})
	chunks := []string{
		"> Task :app:preBuild UP-TO-DATE\n> Task :app:compileFlutterBuild",
		"Release\nsome other line\n> Ta",
		"sk :app:assembleRelease\nBUILD SUCCESSFUL\n",
	}
	for _, c := range chunks {
		if _, err := out.Write([]byte(c)); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.Tasks(); got != 3 {
		t.Fatalf("Tasks = %d, want 3 (one split across writes)", got)
	}
}

// TestTreeCPU_SeesChildren: the CPU of a grandchild counts for the build.
func TestTreeCPU_SeesChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	cmd := exec.Command("sh", "-c", "sh -c 'i=0; while [ $i -lt 3000000 ]; do i=$((i+1)); done' ; sleep 5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	sample := usage.TrackTreeCPU(t.Context(), cmd.Process.Pid)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if used, ok := sample(); ok && used >= 200*time.Millisecond {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	used, ok := sample()
	t.Fatalf("tree CPU = %v (ok=%v), want the busy grandchild counted", used, ok)
}
