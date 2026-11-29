package server

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
)

func cacheHitEntry(taskID, source string) *pb.CacheHitEntry {
	return &pb.CacheHitEntry{TaskId: taskID, SourceFilename: source, Command: "gcc -c " + source}
}

// TestReportCacheHit_EntriesBecomeFromCacheTasks: a report with per-hit
// entries records one started+completed from_cache event pair per entry for
// the reported build, and moves the hit counter exactly once.
func TestReportCacheHit_EntriesBecomeFromCacheTasks(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	notifier := &lockedEventNotifier{}
	s.SetEventNotifier(notifier)

	before := readTaskCounters(s)
	resp, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{
		Hits:    2,
		BuildId: "cachedonly-1",
		Entries: []*pb.CacheHitEntry{
			{TaskId: "task-a", SourceFilename: "a.c", Command: "gcc -c -O2", SavedMs: 42},
			cacheHitEntry("task-b", "b.c"),
		},
	})
	if err != nil || !resp.Acknowledged {
		t.Fatalf("ReportCacheHit = %v, %v", resp, err)
	}

	if got := atomic.LoadInt64(&s.cacheHits); got != 2 {
		t.Errorf("cacheHits = %d, want 2 (counted once, not per entry on top of hits)", got)
	}
	if after := readTaskCounters(s); after != before {
		t.Errorf("task counters moved from %+v to %+v; client hits must not touch totalTasks/successTasks", before, after)
	}

	started, completed := notifier.snapshot()
	if len(started) != 2 || len(completed) != 2 {
		t.Fatalf("events started=%d completed=%d, want 2 and 2", len(started), len(completed))
	}
	for i, id := range []string{"task-a", "task-b"} {
		if started[i].ID != id || started[i].Status != "running" || started[i].BuildID != "cachedonly-1" || started[i].BuildType != "cpp" {
			t.Errorf("started[%d] = %+v", i, started[i])
		}
		c := completed[i]
		if c.ID != id || c.Status != "completed" || !c.FromCache || c.WorkerID != "" ||
			c.BuildID != "cachedonly-1" || c.BuildType != "cpp" || c.ExitCode != 0 || c.CompletedAtMs == 0 {
			t.Errorf("completed[%d] = %+v", i, c)
		}
	}
	if c := completed[0]; c.SourceFile != "a.c" || c.Command != "gcc -c -O2" || c.CompileTimeMs != 42 || c.DurationMs != 42 {
		t.Errorf("completed[0] detail = %+v, want source a.c, command, 42ms saved", c)
	}
	if c := completed[1]; c.CompileTimeMs != 0 {
		t.Errorf("completed[1].CompileTimeMs = %d, want 0 when saved_ms is unknown", c.CompileTimeMs)
	}
}

// TestReportCacheHit_CountOnlyUnchanged: an old client's count-only report
// behaves exactly as before: the counter moves and no event is emitted.
func TestReportCacheHit_CountOnlyUnchanged(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	notifier := &lockedEventNotifier{}
	s.SetEventNotifier(notifier)

	if _, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{Hits: 4}); err != nil {
		t.Fatalf("ReportCacheHit: %v", err)
	}
	if got := atomic.LoadInt64(&s.cacheHits); got != 4 {
		t.Errorf("cacheHits = %d, want 4", got)
	}
	started, completed := notifier.snapshot()
	if len(started)+len(completed) != 0 {
		t.Errorf("count-only report emitted %d+%d events, want none", len(started), len(completed))
	}
}

// TestReportCacheHit_WithoutNotifier: entries are harmless when nothing
// listens for task events (the counter still moves).
func TestReportCacheHit_WithoutNotifier(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()

	_, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{
		Hits: 1, BuildId: "b", Entries: []*pb.CacheHitEntry{cacheHitEntry("task-a", "a.c")},
	})
	if err != nil {
		t.Fatalf("ReportCacheHit: %v", err)
	}
	if got := atomic.LoadInt64(&s.cacheHits); got != 1 {
		t.Errorf("cacheHits = %d, want 1", got)
	}
}

// TestReportCacheHit_MalformedEntriesSkipped: bad entries are dropped
// without failing the report or the counters; good ones still land.
func TestReportCacheHit_MalformedEntriesSkipped(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	notifier := &lockedEventNotifier{}
	s.SetEventNotifier(notifier)

	longTask := strings.Repeat("x", 129)
	resp, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{
		Hits:    6,
		BuildId: "b-1",
		Entries: []*pb.CacheHitEntry{
			nil,
			cacheHitEntry("", "empty-id.c"),
			cacheHitEntry("bad id!", "space.c"),
			cacheHitEntry(longTask, "long.c"),
			cacheHitEntry("../escape", "path.c"),
			cacheHitEntry("task-ok", "ok.c"),
			cacheHitEntry("task-ok", "dup.c"),
		},
	})
	if err != nil || !resp.Acknowledged {
		t.Fatalf("ReportCacheHit = %v, %v", resp, err)
	}
	if got := atomic.LoadInt64(&s.cacheHits); got != 6 {
		t.Errorf("cacheHits = %d, want 6", got)
	}
	started, completed := notifier.snapshot()
	if len(started) != 1 || len(completed) != 1 || completed[0].ID != "task-ok" || completed[0].SourceFile != "ok.c" {
		t.Fatalf("events = %d started, %d completed (%+v), want only task-ok/ok.c", len(started), len(completed), completed)
	}
}

// TestReportCacheHit_BoundsFields: oversized strings and silly times are
// clamped, an invalid build ID is dropped (the task is still recorded, like
// the compile path), and the entry count is capped.
func TestReportCacheHit_BoundsFields(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	notifier := &lockedEventNotifier{}
	s.SetEventNotifier(notifier)

	_, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{
		Hits:    2,
		BuildId: "has spaces",
		Entries: []*pb.CacheHitEntry{
			{TaskId: "task-big", SourceFilename: strings.Repeat("é", 400), Command: strings.Repeat("c", maxEventCommandLen*3), SavedMs: 1 << 60},
			{TaskId: "task-neg", SourceFilename: "n.c", SavedMs: -5},
		},
	})
	if err != nil {
		t.Fatalf("ReportCacheHit: %v", err)
	}
	_, completed := notifier.snapshot()
	if len(completed) != 2 {
		t.Fatalf("completed = %d, want 2", len(completed))
	}
	big, neg := completed[0], completed[1]
	if big.BuildID != "" {
		t.Errorf("BuildID = %q, want empty for an invalid build id", big.BuildID)
	}
	if len(big.SourceFile) > maxCacheHitSourceLen || len(big.SourceFile) == 0 {
		t.Errorf("SourceFile length = %d, want 1..%d", len(big.SourceFile), maxCacheHitSourceLen)
	}
	if len(big.Command) > maxEventCommandLen {
		t.Errorf("Command length = %d, want <= %d", len(big.Command), maxEventCommandLen)
	}
	if big.CompileTimeMs != maxCacheHitSavedMs {
		t.Errorf("CompileTimeMs = %d, want clamp to %d", big.CompileTimeMs, maxCacheHitSavedMs)
	}
	if neg.CompileTimeMs != 0 {
		t.Errorf("negative saved_ms recorded as %d, want 0", neg.CompileTimeMs)
	}
}

func TestReportCacheHit_EntryCountCapped(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	notifier := &lockedEventNotifier{}
	s.SetEventNotifier(notifier)

	n := maxCacheHitEntries + 100
	entries := make([]*pb.CacheHitEntry, n)
	for i := range entries {
		entries[i] = cacheHitEntry(fmt.Sprintf("task-%d", i), "f.c")
	}
	if _, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{Hits: int32(n), BuildId: "big", Entries: entries}); err != nil {
		t.Fatalf("ReportCacheHit: %v", err)
	}
	if got := atomic.LoadInt64(&s.cacheHits); got != int64(n) {
		t.Errorf("cacheHits = %d, want %d (the count is not capped)", got, n)
	}
	if _, completed := notifier.snapshot(); len(completed) != maxCacheHitEntries {
		t.Errorf("completed = %d, want cap %d", len(completed), maxCacheHitEntries)
	}
}

// TestReportCacheHit_PrometheusStaysInSync: the Prometheus hit counter
// mirrors the coordinator's hit counter after a report with entries, i.e.
// each hit is counted once, not once for hits plus once per entry.
func TestReportCacheHit_PrometheusStaysInSync(t *testing.T) {
	s, client, cleanup := setupTestServer(t, Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	defer cleanup()
	s.SetEventNotifier(&lockedEventNotifier{})

	if _, err := client.ReportCacheHit(context.Background(), &pb.ReportCacheHitRequest{
		Hits: 3, BuildId: "b", Entries: []*pb.CacheHitEntry{cacheHitEntry("t1", "a.c"), cacheHitEntry("t2", "b.c"), cacheHitEntry("t3", "c.c")},
	}); err != nil {
		t.Fatalf("ReportCacheHit: %v", err)
	}
	m := metrics.New()
	reg := prometheus.NewRegistry()
	m.Register(reg)
	s.syncCacheMetricsTo(m)
	if hits, _ := cacheCounters(t, reg); hits != 3 {
		t.Errorf("hybridgrid_cache_hits_total = %v, want 3", hits)
	}
}
