package server

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/h3nr1-d14z/hybridgrid/internal/blobcache"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
	"github.com/h3nr1-d14z/hybridgrid/internal/telemetry"
)

// Database describes the coordinator database (store.Store).
type Database interface {
	Path() string
	SizeBytes() int64
}

// ClearableCache is a cache the dashboard can empty (blobcache.Cache).
type ClearableCache interface {
	Clear() error
	Stats() blobcache.Stats
}

// dataAdmin holds what data management needs beyond the Server's fields.
type dataAdmin struct {
	mu     sync.Mutex
	db     Database
	caches map[string]ClearableCache // name -> cache registered from main
}

// SetDatabase records the coordinator database for the dashboard's data
// page.
func (s *Server) SetDatabase(db Database) {
	s.admin.mu.Lock()
	defer s.admin.mu.Unlock()
	s.admin.db = db
}

// RegisterCache adds a cache the coordinator keeps outside the Server
// (e.g. the Gradle remote cache) to the dashboard's caches group.
func (s *Server) RegisterCache(name string, c ClearableCache) {
	s.admin.mu.Lock()
	defer s.admin.mu.Unlock()
	if s.admin.caches == nil {
		s.admin.caches = map[string]ClearableCache{}
	}
	s.admin.caches[name] = c
}

// Database implements telemetry.DataAdmin.
func (s *Server) Database() (string, int64) {
	s.admin.mu.Lock()
	db := s.admin.db
	s.admin.mu.Unlock()
	if db == nil {
		return "", 0
	}
	return db.Path(), db.SizeBytes()
}

// allCaches lists every result cache the coordinator keeps, by name.
func (s *Server) allCaches() map[string]ClearableCache {
	out := map[string]ClearableCache{}
	if s.results != nil {
		out["results"] = s.results
	}
	if s.deps.store != nil {
		out["deps"] = s.deps.store
	}
	s.admin.mu.Lock()
	for name, c := range s.admin.caches {
		out[name] = c
	}
	s.admin.mu.Unlock()
	return out
}

// DataInfo implements telemetry.DataAdmin.
func (s *Server) DataInfo() []telemetry.DataGroupInfo {
	c := s.readCounters()
	history := telemetry.DataGroupInfo{ID: telemetry.DataHistory, Available: true, Stats: map[string]int64{
		"console_tasks": int64(s.console.count()),
		"total_tasks":   c.Total,
		"cache_hits":    c.CacheHits,
	}}

	selection := s.activeScheduler()
	learner := telemetry.DataGroupInfo{ID: telemetry.DataLearner, Note: selection.name}
	if _, ok := selection.sched.(scheduler.StatefulScheduler); ok {
		learner.Available = true
		learner.Stats = map[string]int64{"outcomes": atomic.LoadInt64(selection.updates)}
		if selection.learner != nil {
			learner.Stats["persisted"] = 1
		}
	}

	art := telemetry.DataGroupInfo{ID: telemetry.DataArtifacts}
	if s.artifacts != nil {
		builds, files, bytes := s.artifacts.Usage()
		art.Available = true
		art.Stats = map[string]int64{"builds": int64(builds), "files": int64(files), "bytes": bytes}
	}

	caches := telemetry.DataGroupInfo{ID: telemetry.DataCaches, Available: true, Stats: map[string]int64{}}
	var entries, bytes int64
	for name, cache := range s.allCaches() {
		st := cache.Stats()
		caches.Stats[name+"_entries"] = st.Entries
		entries += st.Entries
		bytes += st.TotalBytes
	}
	if s.builderCache != nil {
		st := s.builderCache.Stats()
		caches.Stats["builder_entries"] = int64(st.Entries)
		entries += int64(st.Entries)
		bytes += st.TotalSize
	}
	s.flutterCacheMu.RLock()
	caches.Stats["flutter_entries"] = int64(len(s.flutterCache))
	entries += int64(len(s.flutterCache))
	s.flutterCacheMu.RUnlock()
	s.unityCacheMu.RLock()
	caches.Stats["unity_entries"] = int64(len(s.unityCache))
	entries += int64(len(s.unityCache))
	s.unityCacheMu.RUnlock()
	caches.Stats["entries"], caches.Stats["bytes"] = entries, bytes

	return []telemetry.DataGroupInfo{history, learner, art, caches}
}

// ResetData implements telemetry.DataAdmin.
func (s *Server) ResetData(group string) error {
	switch group {
	case telemetry.DataHistory:
		return s.resetHistory()
	case telemetry.DataLearner:
		return s.resetLearner()
	case telemetry.DataArtifacts:
		if s.artifacts == nil {
			return nil
		}
		return s.artifacts.Clear()
	case telemetry.DataCaches:
		return s.resetCaches()
	}
	return fmt.Errorf("unknown data group %q", group)
}

// resetHistory clears console output and the running totals; the task
// history itself is the telemetry service's.
func (s *Server) resetHistory() error {
	s.console.clear()
	s.writeCounters(counters{})
	if s.history != nil {
		if err := s.history.db.ClearBucket(store.BucketConsole); err != nil {
			return err
		}
		if err := s.history.db.ClearBucket(store.BucketCounters); err != nil {
			return err
		}
		s.history.lastSaved = counters{}
	}
	return nil
}

func (s *Server) resetLearner() error {
	selection := s.activeScheduler()
	sched, ok := selection.sched.(scheduler.StatefulScheduler)
	if !ok {
		return nil
	}
	sched.ResetState()
	atomic.StoreInt64(selection.updates, 0)
	if selection.learner != nil {
		// Overwrite the saved state now: a crash before the next periodic
		// save must not bring the old knowledge back.
		if err := selection.learner.save(); err != nil {
			return err
		}
		selection.learner.saved.Store(0)
	}
	return nil
}

func (s *Server) resetCaches() error {
	var errs []error
	for name, c := range s.allCaches() {
		if err := c.Clear(); err != nil {
			errs = append(errs, fmt.Errorf("%s cache: %w", name, err))
		}
	}
	if s.builderCache != nil {
		if err := s.builderCache.Clear(); err != nil {
			errs = append(errs, fmt.Errorf("builder cache: %w", err))
		}
	}
	s.flutterCacheMu.Lock()
	s.flutterCache = make(map[string]*flutterCacheEntry)
	s.flutterCacheMu.Unlock()
	s.unityCacheMu.Lock()
	s.unityCache = make(map[string]*unityCacheEntry)
	s.unityCacheMu.Unlock()
	// Workers keep their dependency layers; the coordinator no longer
	// does, so it must not assume a worker holds one either way.
	s.deps.mu.Lock()
	s.deps.held = map[string]map[string]bool{}
	s.deps.mu.Unlock()
	return errors.Join(errs...)
}

var _ telemetry.DataAdmin = (*Server)(nil)
