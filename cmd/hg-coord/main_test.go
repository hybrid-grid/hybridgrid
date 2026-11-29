package main

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	coordserver "github.com/h3nr1-d14z/hybridgrid/internal/coordinator/server"
	"github.com/h3nr1-d14z/hybridgrid/internal/telemetry"
)

func TestValidateDiscountFlags(t *testing.T) {
	tests := []struct {
		name      string
		scheduler string
		discount  float64
		mode      string
		wantError string
	}{
		{"default global", "hybrid-linucb-d", 0.98, "global", ""},
		{"arm", "hybrid-linucb-d", 0.95, "arm", ""},
		{"one", "hybrid-linucb-d", 1, "global", ""},
		{"zero", "hybrid-linucb-d", 0, "global", "--discount"},
		{"negative", "hybrid-linucb-d", -0.1, "global", "--discount"},
		{"greater than one", "hybrid-linucb-d", 1.5, "global", "--discount"},
		{"NaN", "hybrid-linucb-d", math.NaN(), "global", "--discount"},
		{"positive infinity", "hybrid-linucb-d", math.Inf(1), "global", "--discount"},
		{"negative infinity", "hybrid-linucb-d", math.Inf(-1), "global", "--discount"},
		{"invalid mode", "hybrid-linucb-d", 0.98, "bogus", "--discount-mode"},
		{"empty mode", "hybrid-linucb-d", 0.98, "", "--discount-mode"},
		{"other scheduler ignores invalid discount and mode", "hybrid-linucb", 0, "bogus", ""},
		{"other scheduler ignores NaN", "leastloaded", math.NaN(), "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateDiscountFlags(tt.scheduler, tt.discount, tt.mode)
			if tt.wantError == "" {
				if err != nil {
					t.Fatalf("validateDiscountFlags() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("validateDiscountFlags() = %v, want error containing %q", err, tt.wantError)
			}
		})
	}
}

func TestValidateSizeThreshold(t *testing.T) {
	tests := []struct {
		name      string
		scheduler string
		threshold int
		wantError bool
	}{
		{"p90 missing", "p90", 0, true},
		{"sed-p90 negative", "sed-p90", -1, true},
		{"p90 positive", "p90", 1, false},
		{"sed-p90 positive", "sed-p90", 1024, false},
		{"leastloaded ignores negative", "leastloaded", -1, false},
		{"sed ignores zero", "sed", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSizeThreshold(tt.scheduler, tt.threshold)
			if tt.wantError {
				if err == nil || !strings.Contains(err.Error(), "--size-threshold") {
					t.Fatalf("validateSizeThreshold() = %v, want --size-threshold error", err)
				}
			} else if err != nil {
				t.Fatalf("validateSizeThreshold() = %v, want nil", err)
			}
		})
	}
}

func TestValidateExperimentFlags(t *testing.T) {
	type flags struct {
		scheduler    string
		rewardCenter string
		features     string
		discountMode string
		ewmaAlpha    float64
		discount     float64
		diag         bool
		warmStart    int
	}
	defaults := flags{scheduler: "leastloaded", rewardCenter: "none", features: "full", ewmaAlpha: 0.2, warmStart: 100, discount: 0.98, discountMode: "global"}
	tests := []struct {
		name      string
		change    func(*flags)
		wantError string
	}{
		{"defaults", func(*flags) {}, ""},
		{"invalid reward center", func(f *flags) { f.rewardCenter = "other" }, "--reward-center"},
		{"invalid features", func(f *flags) { f.features = "other" }, "--features"},
		{"zero ewma alpha", func(f *flags) { f.ewmaAlpha = 0 }, "--ewma-alpha"},
		{"negative ewma alpha", func(f *flags) { f.ewmaAlpha = -0.1 }, "--ewma-alpha"},
		{"large ewma alpha", func(f *flags) { f.ewmaAlpha = 1.1 }, "--ewma-alpha"},
		{"NaN ewma alpha", func(f *flags) { f.ewmaAlpha = math.NaN() }, "--ewma-alpha"},
		{"ewma alpha", func(f *flags) { f.scheduler = "ewma"; f.ewmaAlpha = 0.4 }, ""},
		{"ewma alpha unrelated", func(f *flags) { f.ewmaAlpha = 0.4 }, "--ewma-alpha"},
		{"compact linucb", func(f *flags) { f.scheduler = "linucb"; f.features = "compact" }, ""},
		{"compact hybrid", func(f *flags) { f.scheduler = "hybrid-linucb"; f.features = "compact" }, ""},
		{"compact discounted", func(f *flags) { f.scheduler = "hybrid-linucb-d"; f.features = "compact" }, ""},
		{"compact unrelated", func(f *flags) { f.features = "compact" }, "--features"},
		{"diagnostics linucb", func(f *flags) { f.scheduler = "linucb"; f.diag = true }, ""},
		{"diagnostics hybrid", func(f *flags) { f.scheduler = "hybrid-linucb"; f.diag = true }, ""},
		{"diagnostics discounted", func(f *flags) { f.scheduler = "hybrid-linucb-d"; f.diag = true }, ""},
		{"diagnostics unrelated", func(f *flags) { f.diag = true }, "--diag-candidates"},
		{"warm hybrid", func(f *flags) { f.scheduler = "hybrid-linucb"; f.rewardCenter = "warm" }, ""},
		{"warm linucb", func(f *flags) { f.scheduler = "linucb"; f.rewardCenter = "warm" }, "--reward-center"},
		{"warm unrelated", func(f *flags) { f.rewardCenter = "warm" }, "--reward-center"},
		{"warm without start", func(f *flags) { f.scheduler = "hybrid-linucb"; f.rewardCenter = "warm"; f.warmStart = 0 }, "--warm-start"},
		{"warm discounted global", func(f *flags) { f.scheduler = "hybrid-linucb-d"; f.rewardCenter = "warm" }, "--discount-mode"},
		{"warm discounted arm", func(f *flags) { f.scheduler = "hybrid-linucb-d"; f.rewardCenter = "warm"; f.discountMode = "arm" }, ""},
		{"warm discounted gamma one", func(f *flags) { f.scheduler = "hybrid-linucb-d"; f.rewardCenter = "warm"; f.discount = 1 }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := defaults
			tt.change(&f)
			err := validateExperimentFlags(f.scheduler, f.rewardCenter, f.features, f.ewmaAlpha, f.diag, f.warmStart, f.discount, f.discountMode)
			if tt.wantError == "" {
				if err != nil {
					t.Fatalf("validateExperimentFlags() = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("validateExperimentFlags() = %v, want error containing %q", err, tt.wantError)
			}
		})
	}
}

func TestTaskInfoFromEvent(t *testing.T) {
	ev := &coordserver.TaskEvent{
		ID: "t1", BuildType: "cpp", BuildID: "b1", Status: "completed", WorkerID: "w1",
		StartedAtMs: 1, CompletedAtMs: 3, DurationMs: 2, QueueTimeMs: 4, CompileTimeMs: 5,
		ExitCode: 7, FromCache: true, ErrorMessage: "boom",
		SourceFile: "main.c", Command: "gcc -c",
	}
	got := taskInfoFromEvent(ev)
	want := telemetry.TaskInfo{
		ID: "t1", BuildType: "cpp", BuildID: "b1", Status: "completed", WorkerID: "w1",
		StartedAtMs: 1, CompletedAtMs: 3, DurationMs: 2, QueueMs: 4, CompileMs: 5,
		ExitCode: 7, FromCache: true, ErrorMessage: "boom",
		SourceFile: "main.c", Command: "gcc -c",
	}
	if *got != want {
		t.Fatalf("taskInfoFromEvent = %+v, want %+v", *got, want)
	}
}

// TestRegisterServeFlagsUnique: a duplicate serve flag registration panics
// at command-build time ("flag redefined") and killed hg-coord serve at
// startup after the paper merge while every test stayed green. Building
// the serve flag set now fails a test instead.
func TestRegisterServeFlagsUnique(t *testing.T) {
	cmd := &cobra.Command{Use: "serve"}
	require.NotPanics(t, func() { registerServeFlags(cmd) })

	seen := make(map[string]bool)
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if seen[f.Name] {
			t.Fatalf("duplicate serve flag: --%s", f.Name)
		}
		seen[f.Name] = true
	})
	if len(seen) == 0 {
		t.Fatal("expected serve flags to be registered")
	}
}

// TestClientCacheHitReport_CreatesCacheOnlyBuild wires the real coordinator
// server to the telemetry store the way serve does: a report made only of
// client cache hits must show up as a finished build whose tasks are all
// from_cache, even though no compile ever reached a worker.
func TestClientCacheHitReport_CreatesCacheOnlyBuild(t *testing.T) {
	srv := coordserver.New(coordserver.Config{HeartbeatTTL: time.Minute})
	defer srv.Stop()
	store := telemetry.NewStore()
	svc := telemetry.NewService(store, srv.NewStatsProvider())
	srv.SetEventNotifier(&eventNotifierWrapper{tele: svc})

	_, err := srv.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{
		Hits:    2,
		BuildId: "cachedonly-1",
		Entries: []*pb.CacheHitEntry{
			{TaskId: "task-a", SourceFilename: "a.c", Command: "gcc -c -O2", SavedMs: 30},
			{TaskId: "task-b", SourceFilename: "b.c", Command: "gcc -c -O2"},
		},
	})
	require.NoError(t, err)

	builds := store.Builds()
	require.Len(t, builds, 1)
	b := builds[0]
	require.Equal(t, "cachedonly-1", b.ID)
	require.Equal(t, "cpp", b.BuildType)
	require.Equal(t, "completed", b.Status, "a cache-only build must reach a terminal state")
	require.Equal(t, 2, b.TotalTasks)
	require.Equal(t, 2, b.CompletedTasks)
	require.Equal(t, 0, b.RunningTasks)
	require.Equal(t, 2, b.FromCacheCount)

	_, tasks, ok := store.BuildDetail("cachedonly-1")
	require.True(t, ok)
	require.Len(t, tasks, 2)
	for _, task := range tasks {
		require.True(t, task.FromCache)
		require.Equal(t, "completed", task.Status)
		require.Empty(t, task.WorkerID)
		require.NotEmpty(t, task.SourceFile)
	}

	// The cluster counters keep their meaning: hits counted once, tasks
	// dispatched to workers untouched.
	stats := srv.NewStatsProvider().GetStats()
	require.Equal(t, int64(2), stats.CacheHits)
	require.Equal(t, int64(0), stats.TotalTasks)
}
