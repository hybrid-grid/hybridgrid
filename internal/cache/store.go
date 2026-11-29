package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
)

// windowsReservedNames are device names that cannot be used as filenames on Windows.
var windowsReservedNames = []string{
	"CON", "PRN", "AUX", "NUL",
	"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
	"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
}

// windowsInvalidChars are characters that cannot be used in Windows filenames.
var windowsInvalidChars = []byte{'<', '>', ':', '"', '|', '?', '*'}

// hasWindowsInvalidChars checks if the string contains characters invalid on Windows.
func hasWindowsInvalidChars(s string) bool {
	for _, c := range windowsInvalidChars {
		if strings.ContainsRune(s, rune(c)) {
			return true
		}
	}
	return false
}

// validateCacheKey validates a cache key is valid for the current OS.
func validateCacheKey(key string) error {
	if key == "" {
		return fmt.Errorf("cache key cannot be empty")
	}

	if runtime.GOOS == "windows" {
		// Check for invalid characters
		if hasWindowsInvalidChars(key) {
			return fmt.Errorf("cache key contains invalid Windows characters")
		}

		// Check if key starts with a reserved name (e.g., "CON", "PRN.txt")
		keyUpper := strings.ToUpper(key)
		for _, reserved := range windowsReservedNames {
			if keyUpper == reserved || strings.HasPrefix(keyUpper, reserved+".") || strings.HasPrefix(keyUpper, reserved+"/") {
				return fmt.Errorf("cache key contains Windows reserved name: %s", reserved)
			}
		}
	}

	return nil
}

// Entry represents a cached item's metadata.
type Entry struct {
	Key        string    `json:"key"`
	Size       int64     `json:"size"`
	CreatedAt  time.Time `json:"created_at"`
	AccessedAt time.Time `json:"accessed_at"`
	Hits       int64     `json:"hits"`
}

// Store is a local file-based cache.
type Store struct {
	dir     string
	maxSize int64 // max size in bytes
	ttl     time.Duration

	mu        sync.RWMutex
	entries   map[string]*Entry
	totalSize int64
}

// NewStore creates a new cache store.
func NewStore(dir string, maxSizeMB int64, ttlHours int) (*Store, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create cache dir: %w", err)
	}

	s := &Store{
		dir:     dir,
		maxSize: maxSizeMB * 1024 * 1024,
		ttl:     time.Duration(ttlHours) * time.Hour,
		entries: make(map[string]*Entry),
	}

	// Load existing entries
	if err := s.loadIndex(); err != nil {
		// Index corruption, start fresh
		s.entries = make(map[string]*Entry)
	}

	return s, nil
}

// Get retrieves a cached item.
func (s *Store) Get(key string) (io.ReadCloser, bool) {
	m := metrics.Default()

	s.mu.RLock()
	entry, ok := s.entries[key]
	s.mu.RUnlock()

	if ok {
		if time.Since(entry.CreatedAt) > s.ttl {
			_ = s.Delete(key)
			m.RecordCacheMiss()
			return nil, false
		}
		f, err := openShared(s.keyPath(key))
		if err == nil {
			s.recordHit(key)
			m.RecordCacheHit()
			return f, true
		}
		_ = s.Delete(key)
	}

	// The in-memory index can be stale: every `hgbuild cc` invocation is a
	// separate process, and parallel make workers load the index before
	// their siblings save theirs. The blob on disk is the source of truth,
	// so fall back to it and adopt the entry for this process.
	f, err := openShared(s.keyPath(key))
	if err != nil {
		m.RecordCacheMiss()
		return nil, false
	}
	info, err := f.Stat()
	if err != nil || time.Since(info.ModTime()) > s.ttl {
		_ = f.Close()
		_ = s.Delete(key)
		m.RecordCacheMiss()
		return nil, false
	}

	s.mu.Lock()
	if _, exists := s.entries[key]; !exists {
		s.entries[key] = &Entry{
			Key:        key,
			Size:       info.Size(),
			CreatedAt:  info.ModTime(),
			AccessedAt: time.Now(),
			Hits:       1,
		}
		s.totalSize += info.Size()
	} else {
		s.entries[key].Hits++
		s.entries[key].AccessedAt = time.Now()
	}
	s.mu.Unlock()

	m.RecordCacheHit()
	return f, true
}

func (s *Store) recordHit(key string) {
	s.mu.Lock()
	if e, ok := s.entries[key]; ok {
		e.AccessedAt = time.Now()
		e.Hits++
	}
	s.mu.Unlock()
}

// Put stores an item in the cache.
func (s *Store) Put(key string, r io.Reader) error {
	// Validate cache key for platform compatibility
	if err := validateCacheKey(key); err != nil {
		return fmt.Errorf("invalid cache key: %w", err)
	}

	path := s.keyPath(key)

	// Create parent directories
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("failed to create cache subdir: %w", err)
	}

	// Write to a uniquely named temp file first: sibling processes may Put
	// the same key at the same time.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := f.Name()

	size, err := io.Copy(f, r)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to write cache: %w", err)
	}

	// Rename to final path
	if err := renameReplace(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to rename cache file: %w", err)
	}

	now := time.Now()
	entry := &Entry{
		Key:        key,
		Size:       size,
		CreatedAt:  now,
		AccessedAt: now,
		Hits:       0,
	}

	s.mu.Lock()
	// Remove old entry if exists
	if old, ok := s.entries[key]; ok {
		s.totalSize -= old.Size
	}
	s.entries[key] = entry
	s.totalSize += size
	s.mu.Unlock()

	// Evict if over size limit
	s.evictIfNeeded()

	return s.saveIndexAfterPut(key)
}

// PutBytes stores bytes in the cache.
func (s *Store) PutBytes(key string, data []byte) error {
	// Validate cache key for platform compatibility
	if err := validateCacheKey(key); err != nil {
		return fmt.Errorf("invalid cache key: %w", err)
	}

	path := s.keyPath(key)

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}

	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("failed to write cache file: %w", err)
	}

	now := time.Now()
	entry := &Entry{
		Key:        key,
		Size:       int64(len(data)),
		CreatedAt:  now,
		AccessedAt: now,
	}

	s.mu.Lock()
	if old, ok := s.entries[key]; ok {
		s.totalSize -= old.Size
	}
	s.entries[key] = entry
	s.totalSize += int64(len(data))
	s.mu.Unlock()

	s.evictIfNeeded()
	return s.saveIndexAfterPut(key)
}

// GetBytes retrieves bytes from cache.
func (s *Store) GetBytes(key string) ([]byte, bool) {
	rc, ok := s.Get(key)
	if !ok {
		return nil, false
	}
	defer rc.Close()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, false
	}
	return data, true
}

// Delete removes an item from the cache.
func (s *Store) Delete(key string) error {
	s.mu.Lock()
	entry, ok := s.entries[key]
	if ok {
		delete(s.entries, key)
		s.totalSize -= entry.Size
	}
	s.mu.Unlock()

	path := s.keyPath(key)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Warn().Err(err).Str("key", key).Msg("Failed to remove cache file")
	}
	return s.saveIndex()
}

// Clear removes all items from the cache.
func (s *Store) Clear() error {
	s.mu.Lock()
	s.entries = make(map[string]*Entry)
	s.totalSize = 0
	s.mu.Unlock()

	// Remove all files in cache directory
	entries, _ := os.ReadDir(s.dir)
	for _, e := range entries {
		if e.Name() != "index.json" {
			if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
				log.Warn().Err(err).Str("name", e.Name()).Msg("Failed to remove cache entry during clear")
			}
		}
	}

	return s.saveIndex()
}

// Close persists index state (notably hit counters, which Get updates in
// memory) so short-lived processes do not lose their stats on exit.
func (s *Store) Close() error {
	return s.saveIndex()
}

// Stats returns cache statistics.
type Stats struct {
	Entries   int   `json:"entries"`
	TotalSize int64 `json:"total_size"`
	MaxSize   int64 `json:"max_size"`
	TotalHits int64 `json:"total_hits"`
}

// Stats returns cache statistics.
func (s *Store) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var totalHits int64
	for _, e := range s.entries {
		totalHits += e.Hits
	}

	return Stats{
		Entries:   len(s.entries),
		TotalSize: s.totalSize,
		MaxSize:   s.maxSize,
		TotalHits: totalHits,
	}
}

func (s *Store) keyPath(key string) string {
	// Use first 2 chars as subdirectory for better filesystem performance
	if len(key) < 2 {
		return filepath.Join(s.dir, key)
	}
	return filepath.Join(s.dir, key[:2], key)
}

func (s *Store) evictIfNeeded() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.totalSize <= s.maxSize {
		return
	}

	// Find oldest entries to evict (LRU)
	type kv struct {
		key   string
		entry *Entry
	}
	var sorted []kv
	for k, v := range s.entries {
		sorted = append(sorted, kv{k, v})
	}

	// Sort by access time (oldest first)
	for i := 0; i < len(sorted)-1; i++ {
		for j := i + 1; j < len(sorted); j++ {
			if sorted[i].entry.AccessedAt.After(sorted[j].entry.AccessedAt) {
				sorted[i], sorted[j] = sorted[j], sorted[i]
			}
		}
	}

	// Evict until under limit
	for _, kv := range sorted {
		if s.totalSize <= s.maxSize*8/10 { // Evict to 80%
			break
		}
		delete(s.entries, kv.key)
		s.totalSize -= kv.entry.Size
		if err := os.Remove(s.keyPath(kv.key)); err != nil && !os.IsNotExist(err) {
			log.Warn().Err(err).Str("key", kv.key).Msg("Failed to remove evicted cache file")
		}
	}
}

func (s *Store) loadIndex() error {
	path := filepath.Join(s.dir, "index.json")
	data, err := readFileShared(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	var entries []*Entry
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, e := range entries {
		s.entries[e.Key] = e
		s.totalSize += e.Size
	}

	return nil
}

func (s *Store) saveIndex() error {
	s.mu.RLock()
	entries := make([]*Entry, 0, len(s.entries))
	for _, e := range s.entries {
		entries = append(entries, e)
	}
	s.mu.RUnlock()

	release, err := s.acquireIndexLock()
	if err != nil {
		return err
	}
	defer release()

	// Merge with the on-disk index instead of overwriting it: sibling
	// processes (parallel make) each save only the entries they know about.
	merged := make(map[string]*Entry)
	if existing, err := s.readIndex(); err == nil {
		for _, e := range existing {
			// A concurrent Clear or Delete removed the blob but this index
			// snapshot still lists it; never resurrect a file that is gone.
			if _, statErr := os.Stat(s.keyPath(e.Key)); statErr == nil {
				merged[e.Key] = e
			}
		}
	}
	for _, e := range entries {
		if old, ok := merged[e.Key]; ok {
			if old.Hits > e.Hits {
				e.Hits = old.Hits
			}
			if old.AccessedAt.After(e.AccessedAt) {
				e.AccessedAt = old.AccessedAt
			}
		}
		merged[e.Key] = e
	}

	out := make([]*Entry, 0, len(merged))
	for _, e := range merged {
		out = append(out, e)
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}

	path := filepath.Join(s.dir, "index.json")
	// The lock serializes writers, so one temp name is safe; readers are not
	// serialized, which is why the replace tolerates Windows sharing errors.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return fmt.Errorf("failed to write cache index: %w", err)
	}
	if err := renameReplace(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed to replace cache index: %w", err)
	}
	return nil
}

// readIndex reads the current on-disk index without touching in-memory state.
func (s *Store) readIndex() ([]*Entry, error) {
	data, err := readFileShared(filepath.Join(s.dir, "index.json"))
	if err != nil {
		return nil, err
	}
	var entries []*Entry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// indexLockTimeout bounds how long a process waits for a sibling to finish
// its index update. Parallel builds put dozens of processes behind one lock
// and every holder walks the whole index, so it must be generous: a lost
// update silently zeroes the hit counters and drops entries from the index.
var indexLockTimeout = 15 * time.Second

// indexLockStale is the age after which a lock is assumed to belong to a
// crashed process and is reclaimed.
const indexLockStale = 10 * time.Second

// isTransientFileError reports errors that mean "another process is touching
// this file right now, try again". On Windows, creating or replacing a file
// that a sibling has just deleted (delete pending) or still has open without
// FILE_SHARE_DELETE fails with ERROR_ACCESS_DENIED or ERROR_SHARING_VIOLATION
// instead of the POSIX outcomes (EEXIST / success).
func isTransientFileError(err error) bool {
	if err == nil || runtime.GOOS != "windows" {
		return false
	}
	return os.IsPermission(err) || errors.Is(err, os.ErrExist) || isSharingViolation(err)
}

// retryFileOp runs op, retrying with a short backoff while it fails with a
// transient Windows sharing error. On other platforms it runs op exactly once.
func retryFileOp(op func() error) error {
	err := op()
	if !isTransientFileError(err) {
		return err
	}
	delay := time.Millisecond
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(delay)
		if delay < 25*time.Millisecond {
			delay *= 2
		}
		if err = op(); !isTransientFileError(err) {
			return err
		}
	}
	return err
}

// openShared opens a cache file for reading, riding out the instant on
// Windows in which a sibling process is replacing it.
func openShared(path string) (*os.File, error) {
	var f *os.File
	err := retryFileOp(func() error {
		var openErr error
		f, openErr = os.Open(path)
		return openErr
	})
	return f, err
}

// readFileShared is os.ReadFile with the same tolerance as openShared.
func readFileShared(path string) ([]byte, error) {
	var data []byte
	err := retryFileOp(func() error {
		var readErr error
		data, readErr = os.ReadFile(path)
		return readErr
	})
	return data, err
}

// writeFileAtomic writes data to path through a uniquely named temp file in
// the same directory, so a concurrent reader sees either the old or the new
// content, never a half-written object.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := renameReplace(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// renameReplace renames src over dst, retrying on Windows while a reader of
// dst (another hgbuild process loading the index or serving a cache hit) has
// it open, which makes MoveFileEx fail with "Access is denied".
func renameReplace(src, dst string) error {
	return retryFileOp(func() error { return os.Rename(src, dst) })
}

// saveIndexAfterPut persists the index once a blob is on disk. The blob is
// already retrievable at that point (Get falls back to it), so a failure
// here loses only index bookkeeping, but it must not vanish: hit counters
// and `hgbuild cache stats` depend on the index.
func (s *Store) saveIndexAfterPut(key string) error {
	if err := s.saveIndex(); err != nil {
		log.Debug().Err(err).Str("key", key).Str("dir", s.dir).Msg("Cache entry written but index update failed")
		return fmt.Errorf("cache entry %s written but index update failed: %w", key, err)
	}
	return nil
}

// acquireIndexLock serializes index writes across processes with a lock
// file. Stale locks are reclaimed so a crashed writer cannot wedge the
// cache forever.
func (s *Store) acquireIndexLock() (func(), error) {
	lockPath := filepath.Join(s.dir, "index.lock")
	deadline := time.Now().Add(indexLockTimeout)
	delay := time.Millisecond
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_ = f.Close()
			return func() {
				if err := retryFileOp(func() error { return os.Remove(lockPath) }); err != nil && !os.IsNotExist(err) {
					log.Warn().Err(err).Str("path", lockPath).Msg("Failed to release cache index lock")
				}
			}, nil
		}
		// Windows reports a lock that a sibling just deleted (or still holds
		// open) as "Access is denied" rather than "file exists".
		if !os.IsExist(err) && !isTransientFileError(err) {
			return nil, err
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > indexLockStale {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for cache index lock %s: %w", lockPath, err)
		}
		time.Sleep(delay)
		if delay < 10*time.Millisecond {
			delay *= 2
		}
	}
}
