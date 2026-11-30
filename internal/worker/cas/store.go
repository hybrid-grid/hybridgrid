// Package cas is a worker's content-addressed file store: every file a
// client sends for a direct project build, and every build's outputs, kept
// once under its sha256 and evicted least recently used first.
//
// Blobs a running build still needs are pinned, so eviction never removes
// a file between the worker telling the client it has it and copying it
// into the build directory.
package cas

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	// ErrNotFound means the store does not hold the blob.
	ErrNotFound = errors.New("blob not in store")
	// ErrInvalidKey means a key is not a lowercase hex sha256.
	ErrInvalidKey = errors.New("invalid blob key")
	// ErrHashMismatch means received content does not match its key.
	ErrHashMismatch = errors.New("content does not match its sha256")
)

type entry struct {
	size int64
	used time.Time
	pins int
}

// Store is safe for concurrent use.
type Store struct {
	dir string
	max int64 // <= 0: unlimited

	mu      sync.Mutex
	total   int64
	entries map[string]*entry
	now     func() time.Time
}

// Open opens (creating) the store in dir, indexing what is already there
// and removing leftovers of interrupted writes. Past max bytes, the least
// recently used unpinned blobs are evicted.
func Open(dir string, max int64) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("failed to create content store: %w", err)
	}
	s := &Store{dir: dir, max: max, entries: map[string]*entry{}, now: time.Now}
	if err := s.index(); err != nil {
		return nil, fmt.Errorf("failed to index content store: %w", err)
	}
	s.mu.Lock()
	s.evictLocked()
	s.mu.Unlock()
	return s, nil
}

// index loads the blobs of the shard directories (dir/ab/ab...) and
// removes temp files of interrupted writes (dir/.in-*). Nothing else in
// dir is touched.
func (s *Store) index() error {
	top, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, d := range top {
		name := d.Name()
		if !d.IsDir() {
			if strings.HasPrefix(name, ".in-") {
				_ = os.Remove(filepath.Join(s.dir, name))
			}
			continue
		}
		if len(name) != 2 || !ValidKey(name+strings.Repeat("0", sha256.Size*2-2)) {
			continue
		}
		blobs, err := os.ReadDir(filepath.Join(s.dir, name))
		if err != nil {
			return err
		}
		for _, b := range blobs {
			if b.IsDir() || !ValidKey(b.Name()) || !strings.HasPrefix(b.Name(), name) {
				continue
			}
			info, err := b.Info()
			if err != nil {
				return err
			}
			s.entries[b.Name()] = &entry{size: info.Size(), used: info.ModTime()}
			s.total += info.Size()
		}
	}
	return nil
}

// TempFile creates an empty file in the store's directory, for content
// the caller later moves in with PutFile (a rename, so it must be on the
// same file system). An interrupted caller's file is removed on reopen.
func (s *Store) TempFile() (string, error) {
	f, err := os.CreateTemp(s.dir, ".in-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	return name, f.Close()
}

// ValidKey reports whether key is a lowercase hex sha256.
func ValidKey(key string) bool {
	if len(key) != sha256.Size*2 {
		return false
	}
	for _, r := range key {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func (s *Store) path(key string) string {
	return filepath.Join(s.dir, key[:2], key)
}

// Has reports whether the store holds key.
func (s *Store) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.entries[key]
	return ok
}

// Pin keeps each held key from eviction until Unpin and reports which
// keys the store holds. Keys it lacks are not pinned.
func (s *Store) Pin(keys []string) map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := make(map[string]bool, len(keys))
	now := s.now()
	for _, k := range keys {
		if held[k] {
			continue
		}
		if e, ok := s.entries[k]; ok {
			e.pins++
			e.used = now
			held[k] = true
		}
	}
	return held
}

// Unpin releases pins taken by Pin (or by Writer.Commit with pin set).
func (s *Store) Unpin(keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		if e, ok := s.entries[k]; ok && e.pins > 0 {
			e.pins--
		}
	}
	s.evictLocked()
}

// Writer receives one blob. Its content is hashed as it is written and
// only stored by Commit when the hash matches the key.
type Writer struct {
	store *Store
	key   string
	f     *os.File
	h     hash.Hash
	n     int64
	limit int64
}

// ErrTooLarge means a blob exceeded the size its writer allows.
var ErrTooLarge = errors.New("blob exceeds its size limit")

// NewWriter starts receiving the blob key, at most limit bytes (< 0: no
// limit).
func (s *Store) NewWriter(key string, limit int64) (*Writer, error) {
	if !ValidKey(key) {
		return nil, ErrInvalidKey
	}
	f, err := os.CreateTemp(s.dir, ".in-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create blob: %w", err)
	}
	return &Writer{store: s, key: key, f: f, h: sha256.New(), limit: limit}, nil
}

func (w *Writer) Write(p []byte) (int, error) {
	if w.limit >= 0 && w.n+int64(len(p)) > w.limit {
		return 0, ErrTooLarge
	}
	n, err := w.f.Write(p)
	w.h.Write(p[:n])
	w.n += int64(n)
	return n, err
}

// Abort discards the blob.
func (w *Writer) Abort() {
	_ = w.f.Close()
	_ = os.Remove(w.f.Name())
}

// Commit stores the blob if its content matches its key, pinning it when
// pin is set.
func (w *Writer) Commit(pin bool) error {
	if err := w.f.Close(); err != nil {
		_ = os.Remove(w.f.Name())
		return fmt.Errorf("failed to write blob: %w", err)
	}
	if hex.EncodeToString(w.h.Sum(nil)) != w.key {
		_ = os.Remove(w.f.Name())
		return ErrHashMismatch
	}
	return w.store.commit(w.key, w.f.Name(), w.n, pin)
}

// PutFile moves the file at path (whose sha256 the caller computed as
// key) into the store.
func (s *Store) PutFile(key, path string) error {
	if !ValidKey(key) {
		return ErrInvalidKey
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return s.commit(key, path, info.Size(), false)
}

func (s *Store) commit(key, tmp string, size int64, pin bool) error {
	dst := s.path(key)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed to store blob: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[key]; ok {
		_ = os.Remove(tmp) // same content already here
		e.used = s.now()
		if pin {
			e.pins++
		}
		return nil
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed to store blob: %w", err)
	}
	e := &entry{size: size, used: s.now()}
	if pin {
		e.pins = 1
	}
	s.entries[key] = e
	s.total += size
	s.evictLocked()
	return nil
}

// Open returns the blob for reading and its size, marking it used.
func (s *Store) Open(key string) (*os.File, int64, error) {
	if !ValidKey(key) {
		return nil, 0, ErrInvalidKey
	}
	s.mu.Lock()
	e, ok := s.entries[key]
	if ok {
		e.used = s.now()
	}
	s.mu.Unlock()
	if !ok {
		return nil, 0, ErrNotFound
	}
	f, err := os.Open(s.path(key))
	if err != nil {
		return nil, 0, ErrNotFound
	}
	return f, e.size, nil
}

// Materialize writes the blob key to dest (which must not exist) with the
// given permission bits: a copy-on-write clone where the file system
// supports one, else a copy. The caller holds a pin on key.
func (s *Store) Materialize(key, dest string, mode os.FileMode) error {
	if !s.Has(key) {
		return ErrNotFound
	}
	src := s.path(key)
	if err := cloneFile(src, dest); err != nil {
		if err := copyFile(src, dest); err != nil {
			return err
		}
	}
	return os.Chmod(dest, mode.Perm()|0o200) // builds may rewrite their sources
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- dest is inside a build directory the worker created
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Stats reports the store's size.
type Stats struct {
	Blobs int   `json:"blobs"`
	Bytes int64 `json:"bytes"`
}

// Stats returns the number and total size of the blobs held.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Blobs: len(s.entries), Bytes: s.total}
}

// evictLocked removes least recently used unpinned blobs once the store
// is past its limit, down to 90% of it, so a store at its limit does not
// sort its index on every new blob.
func (s *Store) evictLocked() {
	if s.max <= 0 || s.total <= s.max {
		return
	}
	target := s.max / 10 * 9
	type cand struct {
		key  string
		used time.Time
	}
	var cands []cand
	for k, e := range s.entries {
		if e.pins == 0 {
			cands = append(cands, cand{k, e.used})
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].used.Before(cands[j].used) })
	for _, c := range cands {
		if s.total <= target {
			return
		}
		e := s.entries[c.key]
		if err := os.Remove(s.path(c.key)); err != nil && !errors.Is(err, os.ErrNotExist) {
			continue
		}
		s.total -= e.size
		delete(s.entries, c.key)
	}
}
