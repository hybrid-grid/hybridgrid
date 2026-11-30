package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// KV is the coordinator database as the task history uses it
// (store.Store implements it).
type KV interface {
	ForEach(bucket string, fn func(key, value []byte) error) error
	Apply(bucket string, puts map[string][]byte, deletes []string) error
	ClearBucket(bucket string) error
}

// Buckets the task history uses; they match the store package's names.
const (
	kvTasks     = "tasks"
	kvTaskMeta  = "task_meta"
	kvStampsKey = "build_schedulers"
)

// dbFlushInterval batches task updates: a -j32 build changes dozens of
// tasks a second, written in one transaction per interval.
const dbFlushInterval = 2 * time.Second

// EnableDB keeps the task history in the coordinator database: it reloads
// the tasks saved there, then writes only what changed (new or updated
// tasks, evicted ones removed) every dbFlushInterval and once more when
// ctx ends. Retention stays the in-memory one.
func (s *Store) EnableDB(ctx context.Context, kv KV) error {
	var tasks []*TaskInfo
	var stale []string
	if err := kv.ForEach(kvTasks, func(k, v []byte) error {
		var t TaskInfo
		if json.Unmarshal(v, &t) != nil || t.ID == "" {
			stale = append(stale, string(k))
			return nil
		}
		tasks = append(tasks, &t)
		return nil
	}); err != nil {
		return fmt.Errorf("failed to load task history: %w", err)
	}
	// Replay in the order the tasks happened, so retention and build
	// order come out as they were.
	sort.SliceStable(tasks, func(i, j int) bool {
		a, b := tasks[i], tasks[j]
		if a.StartedAtMs != b.StartedAtMs {
			return a.StartedAtMs < b.StartedAtMs
		}
		if a.CompletedAtMs != b.CompletedAtMs {
			return a.CompletedAtMs < b.CompletedAtMs
		}
		return a.ID < b.ID
	})
	stamps := map[string]buildStamp{}
	_ = kv.ForEach(kvTaskMeta, func(k, v []byte) error {
		if string(k) == kvStampsKey {
			_ = json.Unmarshal(v, &stamps)
		}
		return nil
	})

	for _, t := range tasks {
		s.RecordTask(t)
	}
	s.mu.Lock()
	for id, stamp := range stamps {
		if _, ok := s.buildTasks[id]; ok {
			s.stamps[id] = stamp
		}
	}
	// Tasks the retention limits dropped while replaying are stale too.
	for _, t := range tasks {
		if _, kept := s.tasks[t.ID]; !kept {
			stale = append(stale, t.ID)
		}
	}
	s.kv = kv
	s.changedTasks = map[string]struct{}{}
	s.removedTasks = map[string]struct{}{}
	s.mu.Unlock()
	if len(stale) > 0 {
		if err := kv.Apply(kvTasks, nil, stale); err != nil {
			return fmt.Errorf("failed to prune task history: %w", err)
		}
	}

	s.persistWG.Add(1)
	go s.dbLoop(ctx)
	return nil
}

func (s *Store) dbLoop(ctx context.Context) {
	defer s.persistWG.Done()
	t := time.NewTicker(dbFlushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.flushDB()
			return
		case <-t.C:
			s.flushDB()
		}
	}
}

// flushDB writes the tasks changed and removed since the last flush.
func (s *Store) flushDB() {
	s.mu.Lock()
	kv := s.kv
	if kv == nil || (len(s.changedTasks) == 0 && len(s.removedTasks) == 0 && !s.stampsChanged) {
		s.mu.Unlock()
		return
	}
	puts := make(map[string][]byte, len(s.changedTasks))
	for id := range s.changedTasks {
		if t, ok := s.tasks[id]; ok {
			if data, err := json.Marshal(t); err == nil {
				puts[id] = data
			}
		}
	}
	deletes := make([]string, 0, len(s.removedTasks))
	for id := range s.removedTasks {
		deletes = append(deletes, id)
	}
	var stamps []byte
	if s.stampsChanged {
		stamps, _ = json.Marshal(s.stamps)
	}
	s.changedTasks = map[string]struct{}{}
	s.removedTasks = map[string]struct{}{}
	s.stampsChanged = false
	s.mu.Unlock()

	if err := kv.Apply(kvTasks, puts, deletes); err != nil {
		logPersistError(err)
		s.requeue(puts, deletes)
		return
	}
	if stamps != nil {
		if err := kv.Apply(kvTaskMeta, map[string][]byte{kvStampsKey: stamps}, nil); err != nil {
			logPersistError(err)
		}
	}
}

// requeue puts back the changes of a failed flush for the next one.
func (s *Store) requeue(puts map[string][]byte, deletes []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range puts {
		s.changedTasks[id] = struct{}{}
	}
	for _, id := range deletes {
		s.removedTasks[id] = struct{}{}
	}
}

// trackChanged and trackRemoved record database work for the next flush.
// Callers hold the write lock.
func (s *Store) trackChanged(id string) {
	if s.kv != nil {
		s.changedTasks[id] = struct{}{}
		delete(s.removedTasks, id)
		s.stampsChanged = true
	}
}

func (s *Store) trackRemoved(id string) {
	if s.kv != nil {
		s.removedTasks[id] = struct{}{}
		delete(s.changedTasks, id)
		s.stampsChanged = true
	}
}

// Clear forgets the whole task history (builds, tasks, recent events), in
// memory and in the database or history file.
func (s *Store) Clear() error {
	s.mu.Lock()
	s.tasks = make(map[string]*TaskInfo)
	s.taskOrder = nil
	s.buildTasks = make(map[string][]string)
	s.buildOrder = nil
	s.buildTruncated = make(map[string]bool)
	s.stamps = make(map[string]buildStamp)
	s.recentEvents = s.recentEvents[:0]
	kv := s.kv
	if kv != nil {
		s.changedTasks = map[string]struct{}{}
		s.removedTasks = map[string]struct{}{}
		s.stampsChanged = false
	}
	s.markDirty() // history file mode: the next write is the empty history
	s.mu.Unlock()
	if kv == nil {
		return nil
	}
	if err := kv.ClearBucket(kvTasks); err != nil {
		return err
	}
	return kv.ClearBucket(kvTaskMeta)
}

// Counts reports how many builds and tasks the history holds.
func (s *Store) Counts() (builds, tasks int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.buildOrder), len(s.tasks)
}
