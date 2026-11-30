package server

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
)

func TestHistoryPersistence_ConsoleAndCountersSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	first.console.maxTasks = 3
	if err := first.EnableHistoryPersistence(db); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ { // the cap keeps the last 3
		first.console.Put(fmt.Sprintf("t%d", i), fmt.Sprintf("out %d", i), "")
	}
	atomic.StoreInt64(&first.totalTasks, 42)
	atomic.StoreInt64(&first.successTasks, 40)
	atomic.StoreInt64(&first.cacheHits, 7)
	first.Stop()
	db.Close()

	db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n, _ := db.Count(store.BucketConsole); n != 3 {
		t.Fatalf("db holds %d console entries, want 3", n)
	}
	second := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second})
	if err := second.EnableHistoryPersistence(db); err != nil {
		t.Fatal(err)
	}
	defer second.Stop()
	if out, _, _, ok := second.console.Get("t4"); !ok || out != "out 4" {
		t.Fatalf("console t4 = %q %v", out, ok)
	}
	if _, _, _, ok := second.console.Get("t0"); ok {
		t.Fatal("evicted console output came back")
	}
	c := second.readCounters()
	if c.Total != 42 || c.Success != 40 || c.CacheHits != 7 {
		t.Fatalf("counters = %+v", c)
	}
	if second.syncedCacheHits != 7 {
		t.Fatal("restored hits would be pushed to Prometheus again")
	}
}
