package projectsync

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The hash cache remembers each file's content hash with its size and
// modification time, so a rebuild hashes only the files that changed. A
// file modified within racyWindow of being hashed is not cached: a write
// in the same timestamp tick could otherwise go unnoticed (git's "racily
// clean" problem).
const racyWindow = 2 * time.Second

// cacheDirOverride replaces the user cache directory in tests.
var cacheDirOverride string

type cachedHash struct {
	Size    int64  `json:"s"`
	MtimeNs int64  `json:"m"`
	SHA256  string `json:"h"`
}

type hashCache struct {
	path    string
	mu      sync.Mutex
	entries map[string]cachedHash
	dirty   bool
}

// cacheName turns a scope (a project root, or "paths") into a file name.
func cacheName(scope string) string {
	sum := sha256.Sum256([]byte(scope))
	return hex.EncodeToString(sum[:8])
}

func cacheDir() string {
	if cacheDirOverride != "" {
		return cacheDirOverride
	}
	if v := os.Getenv("HG_HASH_CACHE_DIR"); v != "" {
		return v
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "hybridgrid", "filehash")
}

// loadHashCache reads the cache named name; any problem gives an empty
// cache, which only costs a rehash.
func loadHashCache(name string) *hashCache {
	hc := &hashCache{entries: map[string]cachedHash{}}
	dir := cacheDir()
	if dir == "" || os.Getenv("HG_NO_HASH_CACHE") != "" {
		return hc
	}
	hc.path = filepath.Join(dir, name+".json")
	data, err := os.ReadFile(hc.path) // #nosec G304 -- inside the user's cache directory
	if err == nil {
		_ = json.Unmarshal(data, &hc.entries)
		if hc.entries == nil {
			hc.entries = map[string]cachedHash{}
		}
	}
	return hc
}

func (hc *hashCache) lookup(f *File) (string, bool) {
	info, err := os.Stat(f.Local)
	if err != nil {
		return "", false
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	c, ok := hc.entries[f.Local]
	if !ok || c.Size != info.Size() || c.MtimeNs != info.ModTime().UnixNano() {
		return "", false
	}
	return c.SHA256, true
}

func (hc *hashCache) store(f *File) {
	if hc.path == "" || f.SHA256 == "" {
		return
	}
	info, err := os.Stat(f.Local)
	if err != nil || info.Size() != f.Size || time.Since(info.ModTime()) < racyWindow {
		return
	}
	hc.mu.Lock()
	defer hc.mu.Unlock()
	hc.entries[f.Local] = cachedHash{Size: f.Size, MtimeNs: info.ModTime().UnixNano(), SHA256: f.SHA256}
	hc.dirty = true
}

// save writes the cache atomically. Concurrent writers (parallel rustc
// wrappers) race harmlessly: the last rename wins and a lost entry is
// only rehashed next time.
func (hc *hashCache) save() {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	if hc.path == "" || !hc.dirty {
		return
	}
	data, err := json.Marshal(hc.entries)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(hc.path), 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(hc.path), ".hashes-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return
	}
	if err := os.Rename(tmp.Name(), hc.path); err != nil {
		_ = os.Remove(tmp.Name())
		return
	}
	hc.dirty = false
}
