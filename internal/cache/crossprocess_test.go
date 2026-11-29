package cache

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The helper-process pattern: the test binary re-executes itself with
// helperEnv set, and TestCrossProcessHelper becomes the child's entry point.
// Every helper is a separate OS process, like each `hgbuild cc` invocation of
// a parallel make, so file-locking and rename semantics are the real ones of
// the host OS (notably Windows, where replacing an open file fails).
const (
	helperEnv     = "HG_CACHE_XPROC_HELPER"
	helperDirEnv  = "HG_CACHE_XPROC_DIR"
	helperIDEnv   = "HG_CACHE_XPROC_ID"
	xprocProcs    = 16
	xprocPerProc  = 4 // distinct keys per helper
	xprocShared   = 4 // keys every helper touches
	xprocBlobSize = 4096
)

// xprocKey returns the deterministic cache key for a distinct or shared slot.
func xprocKey(kind string, a, b int) string {
	return HashString(fmt.Sprintf("%s-%d-%d", kind, a, b))
}

// xprocBlob returns deterministic content for a key, so concurrent Puts of
// the same key write identical bytes and a truncated read is detectable.
func xprocBlob(key string) []byte {
	buf := make([]byte, 0, xprocBlobSize)
	for len(buf) < xprocBlobSize {
		buf = append(buf, HashString(key+fmt.Sprint(len(buf)))...)
	}
	return buf[:xprocBlobSize]
}

func xprocAllKeys() []string {
	var keys []string
	for p := 0; p < xprocProcs; p++ {
		for j := 0; j < xprocPerProc; j++ {
			keys = append(keys, xprocKey("distinct", p, j))
		}
	}
	for j := 0; j < xprocShared; j++ {
		keys = append(keys, xprocKey("shared", 0, j))
	}
	return keys
}

// TestCrossProcessHelper is not a test: it is the child process body.
func TestCrossProcessHelper(t *testing.T) {
	mode := os.Getenv(helperEnv)
	if mode == "" {
		t.Skip("helper process entry point")
	}
	dir := os.Getenv(helperDirEnv)
	var id int
	_, _ = fmt.Sscan(os.Getenv(helperIDEnv), &id)

	var errs []string
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	// One Store per operation, exactly like one hgbuild process per file.
	open := func() *Store {
		s, err := NewStore(dir, 1024, 24)
		if err != nil {
			fail("NewStore: %v", err)
			return nil
		}
		return s
	}

	switch mode {
	case "putget":
		var keys []string
		for j := 0; j < xprocPerProc; j++ {
			keys = append(keys, xprocKey("distinct", id, j))
		}
		for j := 0; j < xprocShared; j++ {
			keys = append(keys, xprocKey("shared", 0, j))
		}
		for _, key := range keys {
			s := open()
			if s == nil {
				continue
			}
			want := xprocBlob(key)
			if got, ok := s.GetBytes(key); ok && !bytes.Equal(got, want) {
				fail("early hit on %s returned %d bytes, want %d (torn read)", key, len(got), len(want))
			}
			if err := s.PutBytes(key, want); err != nil {
				fail("PutBytes %s: %v", key, err)
			}
			got, ok := s.GetBytes(key)
			switch {
			case !ok:
				fail("Get after Put missed for %s", key)
			case !bytes.Equal(got, want):
				fail("Get after Put for %s returned %d bytes, want %d", key, len(got), len(want))
			}
			if err := s.Close(); err != nil {
				fail("Close: %v", err)
			}
		}
	case "getonly":
		// Each helper reads its own keys, its neighbour's and the shared
		// ones: entries written by other processes must be visible too.
		var keys []string
		for _, owner := range []int{id, (id + 1) % xprocProcs} {
			for j := 0; j < xprocPerProc; j++ {
				keys = append(keys, xprocKey("distinct", owner, j))
			}
		}
		for j := 0; j < xprocShared; j++ {
			keys = append(keys, xprocKey("shared", 0, j))
		}
		for _, key := range keys {
			s := open()
			if s == nil {
				continue
			}
			got, ok := s.GetBytes(key)
			switch {
			case !ok:
				fail("second-pass miss for %s", key)
			case !bytes.Equal(got, xprocBlob(key)):
				fail("second-pass content mismatch for %s: %d bytes", key, len(got))
			}
			if err := s.Close(); err != nil {
				fail("Close: %v", err)
			}
		}
	default:
		fail("unknown helper mode %q", mode)
	}

	if len(errs) > 0 {
		fmt.Fprintf(os.Stderr, "HELPER-%d-ERRORS:\n%s\n", id, strings.Join(errs, "\n"))
		os.Exit(1)
	}
}

// runHelpers starts n helper processes at once and returns their failures.
func runHelpers(t *testing.T, mode, dir string, n int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// #nosec G204 -- re-executing the test binary
			cmd := exec.Command(exe, "-test.run=^TestCrossProcessHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(),
				helperEnv+"="+mode,
				helperDirEnv+"="+dir,
				fmt.Sprintf("%s=%d", helperIDEnv, i),
			)
			<-start
			out, err := cmd.CombinedOutput()
			if err != nil {
				results[i] = fmt.Sprintf("helper %d (%s) failed: %v\n%s", i, mode, err, out)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	failed := 0
	for _, r := range results {
		if r != "" {
			failed++
			if failed <= 3 {
				t.Error(r)
			}
		}
	}
	if failed > 0 {
		t.Errorf("%s phase: %d of %d helper processes failed", mode, failed, n)
	}
}

// TestCrossProcess_ParallelPutThenAllHit models two `make -j16` runs: the
// first populates a shared cache from 16 processes at once, the second must
// hit for every key.
func TestCrossProcess_ParallelPutThenAllHit(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes")
	}
	dir := filepath.Join(t.TempDir(), "cache")

	begin := time.Now()
	runHelpers(t, "putget", dir, xprocProcs)
	if t.Failed() {
		t.FailNow()
	}

	keys := xprocAllKeys()
	s, err := NewStore(dir, 1024, 24)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	for _, key := range keys {
		got, ok := s.GetBytes(key)
		if !ok {
			t.Errorf("key %s not retrievable after parallel Put phase", key)
			continue
		}
		if !bytes.Equal(got, xprocBlob(key)) {
			t.Errorf("key %s content differs: %d bytes", key, len(got))
		}
	}

	// The persisted index must be valid JSON and list every blob.
	onDisk, err := s.readIndex()
	if err != nil {
		t.Fatalf("index.json unreadable after parallel Put phase: %v", err)
	}
	indexed := make(map[string]*Entry, len(onDisk))
	for _, e := range onDisk {
		indexed[e.Key] = e
	}
	for _, key := range keys {
		e, ok := indexed[key]
		if !ok {
			t.Errorf("index.json is missing key %s (index update lost)", key)
			continue
		}
		if e.Size != xprocBlobSize {
			t.Errorf("index size for %s = %d, want %d", key, e.Size, xprocBlobSize)
		}
		if e.Hits < 0 {
			t.Errorf("negative hit counter for %s", key)
		}
	}
	if len(onDisk) != len(keys) {
		t.Errorf("index.json has %d entries, want %d", len(onDisk), len(keys))
	}
	_ = s.Close()

	// Second pass: nothing but Gets, all must hit.
	runHelpers(t, "getonly", dir, xprocProcs)

	s2, err := NewStore(dir, 1024, 24)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	stats := s2.Stats()
	if stats.Entries != len(keys) {
		t.Errorf("Entries = %d, want %d", stats.Entries, len(keys))
	}
	if stats.TotalSize != int64(len(keys))*xprocBlobSize {
		t.Errorf("TotalSize = %d, want %d", stats.TotalSize, int64(len(keys))*xprocBlobSize)
	}
	// Upper bound: every Get of both phases hit (the getonly helpers read
	// 2*perProc+shared keys each, putget helpers do an early Get and a
	// Get-after-Put per key). Counters from different processes merge by max
	// rather than sum, so the real total is lower.
	maxHits := int64(xprocProcs)*int64(2*xprocPerProc+xprocShared) + int64(xprocProcs)*int64(xprocPerProc+xprocShared)*2
	if stats.TotalHits < int64(len(keys)) || stats.TotalHits > maxHits {
		t.Errorf("TotalHits = %d, want within [%d, %d]", stats.TotalHits, len(keys), maxHits)
	}
	for _, key := range keys {
		if e, ok := s2.entries[key]; ok && e.Hits < 1 {
			t.Errorf("key %s has Hits=%d after the hit-only pass, want >= 1", key, e.Hits)
		}
	}
	t.Logf("cross-process: %d keys, %d procs, 2 phases in %v", len(keys), xprocProcs, time.Since(begin))
}
