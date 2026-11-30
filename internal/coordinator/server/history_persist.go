package server

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
)

// historyFlushInterval batches console output and counter updates into one
// database transaction.
const historyFlushInterval = 2 * time.Second

// HistoryDB is the coordinator database as console output and counters use
// it (store.Store implements it).
type HistoryDB interface {
	LearnerStore
	ForEach(bucket string, fn func(key, value []byte) error) error
	Apply(bucket string, puts map[string][]byte, deletes []string) error
	ClearBucket(bucket string) error
}

// counters are the coordinator's running totals shown on the dashboard.
type counters struct {
	Total              int64 `json:"total"`
	Success            int64 `json:"success"`
	Failed             int64 `json:"failed"`
	CacheHits          int64 `json:"cache_hits"`
	CacheMisses        int64 `json:"cache_misses"`
	FlutterBuilds      int64 `json:"flutter_builds"`
	FlutterCacheHits   int64 `json:"flutter_cache_hits"`
	FlutterCacheMisses int64 `json:"flutter_cache_misses"`
	UnityBuilds        int64 `json:"unity_builds"`
	UnityCacheHits     int64 `json:"unity_cache_hits"`
	UnityCacheMisses   int64 `json:"unity_cache_misses"`
	BuilderCacheHits   int64 `json:"builder_cache_hits"`
}

const countersKey = "coordinator"

func (s *Server) counterFields() []*int64 {
	return []*int64{&s.totalTasks, &s.successTasks, &s.failedTasks, &s.cacheHits, &s.cacheMisses,
		&s.flutterBuilds, &s.flutterCacheHits, &s.flutterCacheMisses,
		&s.unityBuilds, &s.unityCacheHits, &s.unityCacheMisses, &s.builderCacheHits}
}

func (s *Server) readCounters() counters {
	f := s.counterFields()
	v := make([]int64, len(f))
	for i, p := range f {
		v[i] = atomic.LoadInt64(p)
	}
	return counters{v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7], v[8], v[9], v[10], v[11]}
}

func (s *Server) writeCounters(c counters) {
	v := []int64{c.Total, c.Success, c.Failed, c.CacheHits, c.CacheMisses, c.FlutterBuilds, c.FlutterCacheHits,
		c.FlutterCacheMisses, c.UnityBuilds, c.UnityCacheHits, c.UnityCacheMisses, c.BuilderCacheHits}
	for i, p := range s.counterFields() {
		atomic.StoreInt64(p, v[i])
	}
	// Prometheus counters restart from zero with the process and never go
	// down: mirror only what happens from now on (see SyncCacheMetrics).
	s.cacheMetricsMu.Lock()
	s.syncedCacheHits, s.syncedCacheMisses = c.CacheHits, c.CacheMisses
	s.cacheMetricsMu.Unlock()
}

// historyPersistence keeps console output and counters in the database.
type historyPersistence struct {
	db        HistoryDB
	lastSaved counters
	stop      chan struct{}
	done      chan struct{}
	once      sync.Once
}

// EnableHistoryPersistence keeps the console output of recent tasks and the
// running totals (tasks, successes, failures, cache hits) in db, so the
// dashboard shows them after a restart. It restores them now, writes
// changes every historyFlushInterval and once more on Stop.
func (s *Server) EnableHistoryPersistence(db HistoryDB) error {
	if raw, err := db.Get(store.BucketCounters, countersKey); err == nil {
		var c counters
		if err := json.Unmarshal(raw, &c); err != nil {
			log.Warn().Err(err).Msg("Saved counters are unreadable; starting from zero")
		} else {
			s.writeCounters(c)
		}
	}
	if err := s.loadConsole(db); err != nil {
		return err
	}
	p := &historyPersistence{db: db, lastSaved: s.readCounters(), stop: make(chan struct{}), done: make(chan struct{})}
	s.history = p
	go s.historyLoop(p)
	return nil
}

func (s *Server) loadConsole(db HistoryDB) error {
	type entry struct {
		id  string
		log consoleLog
	}
	var entries []entry
	var bad []string
	if err := db.ForEach(store.BucketConsole, func(k, v []byte) error {
		var l consoleLog
		if json.Unmarshal(v, &l) != nil {
			bad = append(bad, string(k))
			return nil
		}
		entries = append(entries, entry{string(k), l})
		return nil
	}); err != nil {
		return fmt.Errorf("failed to load console output: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].log.ReceivedAt < entries[j].log.ReceivedAt })

	c := s.console
	c.mu.Lock()
	for i := range entries {
		c.putLocked(entries[i].id, &entries[i].log)
	}
	// What the task cap dropped while loading goes from the database too.
	stale := bad
	for _, e := range entries {
		if _, kept := c.logs[e.id]; !kept {
			stale = append(stale, e.id)
		}
	}
	c.persist = true
	c.changed = map[string]struct{}{}
	c.removed = map[string]struct{}{}
	c.mu.Unlock()
	return db.Apply(store.BucketConsole, nil, stale)
}

func (s *Server) historyLoop(p *historyPersistence) {
	defer close(p.done)
	t := time.NewTicker(historyFlushInterval)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			s.flushHistory(p)
		}
	}
}

// flushHistory writes the console output and counters that changed.
func (s *Server) flushHistory(p *historyPersistence) {
	c := s.console
	c.mu.Lock()
	puts := make(map[string][]byte, len(c.changed))
	for id := range c.changed {
		if l, ok := c.logs[id]; ok {
			if data, err := json.Marshal(l); err == nil {
				puts[id] = data
			}
		}
	}
	deletes := make([]string, 0, len(c.removed))
	for id := range c.removed {
		deletes = append(deletes, id)
	}
	c.changed = map[string]struct{}{}
	c.removed = map[string]struct{}{}
	c.mu.Unlock()
	if err := p.db.Apply(store.BucketConsole, puts, deletes); err != nil {
		log.Warn().Err(err).Msg("Failed to save console output")
	}

	if now := s.readCounters(); now != p.lastSaved {
		if data, err := json.Marshal(now); err == nil {
			if err := p.db.Put(store.BucketCounters, countersKey, data); err != nil {
				log.Warn().Err(err).Msg("Failed to save counters")
			} else {
				p.lastSaved = now
			}
		}
	}
}

// close stops the loop and writes the final state.
func (p *historyPersistence) close(s *Server) {
	p.once.Do(func() {
		close(p.stop)
		<-p.done
		s.flushHistory(p)
	})
}
