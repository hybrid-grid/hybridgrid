package telemetry

import (
	"context"
	"fmt"
	"testing"

	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
)

func openDB(t *testing.T, dir string) *store.Store {
	t.Helper()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// runWithDB enables database persistence on a fresh store, runs fn, then
// shuts it down cleanly (final flush) as the coordinator does.
func runWithDB(t *testing.T, db *store.Store, configure func(*Store), fn func(*Store)) *Store {
	t.Helper()
	s := NewStore()
	if configure != nil {
		configure(s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := s.EnableDB(ctx, db); err != nil {
		t.Fatal(err)
	}
	fn(s)
	cancel()
	s.WaitPersistLoop()
	return s
}

func task(id, build string, startedMs int64, status string) *TaskInfo {
	return &TaskInfo{ID: id, BuildID: build, Status: status, StartedAtMs: startedMs, CompletedAtMs: startedMs + 10, BuildType: "cpp"}
}

func TestEnableDB_HistorySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	runWithDB(t, db, nil, func(s *Store) {
		s.SetScheduler("leastloaded", "")
		for i := 0; i < 5; i++ {
			s.RecordTask(task(fmt.Sprintf("a%d", i), "build-a", int64(100+i), "completed"))
		}
		s.RecordTask(task("b0", "build-b", 200, "running"))
		s.RecordTask(task("b0", "build-b", 200, "failed")) // an update of the same task
	})
	db.Close()

	db = openDB(t, dir) // the coordinator restarts
	defer db.Close()
	restored := runWithDB(t, db, nil, func(*Store) {})
	builds, tasks := restored.Counts()
	if builds != 2 || tasks != 6 {
		t.Fatalf("restored %d builds, %d tasks; want 2, 6", builds, tasks)
	}
	b, list, ok := restored.BuildDetail("build-b")
	if !ok || len(list) != 1 || list[0].Status != "failed" || b.Scheduler != "leastloaded" {
		t.Fatalf("build-b = %+v %+v", b, list)
	}
	if order := restored.Builds(); order[0].ID != "build-b" {
		t.Fatalf("newest build first: got %s", order[0].ID)
	}
}

func TestEnableDB_EvictedTasksLeaveTheDB(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	defer db.Close()
	runWithDB(t, db, func(s *Store) { s.maxTasksTotal = 3 }, func(s *Store) {
		for i := 0; i < 5; i++ {
			s.RecordTask(task(fmt.Sprintf("t%d", i), "build", int64(i), "completed"))
		}
	})
	if n, _ := db.Count(store.BucketTasks); n != 3 {
		t.Fatalf("db holds %d tasks, want the 3 retained", n)
	}
}

func TestEnableDB_RetentionAppliesToSavedHistory(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	defer db.Close()
	runWithDB(t, db, nil, func(s *Store) {
		for i := 0; i < 6; i++ {
			s.RecordTask(task(fmt.Sprintf("t%d", i), "build", int64(i), "completed"))
		}
	})
	// A coordinator restarted with a smaller limit drops the excess from
	// the database too, keeping the newest.
	restored := runWithDB(t, db, func(s *Store) { s.maxTasksTotal = 4 }, func(*Store) {})
	if _, tasks := restored.Counts(); tasks != 4 {
		t.Fatalf("restored %d tasks", tasks)
	}
	if n, _ := db.Count(store.BucketTasks); n != 4 {
		t.Fatalf("db holds %d tasks after pruning", n)
	}
	if _, list, _ := restored.BuildDetail("build"); list[len(list)-1].ID != "t2" {
		t.Fatalf("oldest kept = %s, want t2", list[len(list)-1].ID)
	}
}

func TestClear_EmptiesMemoryAndDB(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	defer db.Close()
	runWithDB(t, db, nil, func(s *Store) {
		s.RecordTask(task("t1", "build", 1, "completed"))
		s.flushDB()
		if err := s.Clear(); err != nil {
			t.Fatal(err)
		}
		if builds, tasks := s.Counts(); builds != 0 || tasks != 0 || len(s.RecentTasks()) != 0 {
			t.Fatal("history not cleared in memory")
		}
		s.RecordTask(task("t2", "build2", 2, "completed")) // still usable
	})
	if n, _ := db.Count(store.BucketTasks); n != 1 {
		t.Fatalf("db holds %d tasks, want only the one recorded after the reset", n)
	}
}
