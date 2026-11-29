package toolchain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// probeTimeout bounds each compiler invocation of a probe.
const probeTimeout = 10 * time.Second

// cacheFileName is the on-disk probe cache inside the hgbuild cache dir.
const cacheFileName = "compiler-identity.json"

// maxCacheEntries bounds the on-disk probe cache; past it the file restarts.
const maxCacheEntries = 64

// runner runs a command and returns its stdout. Replaced in tests.
var runner = func(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err
}

// ErrUnknownCompiler is returned when the compiler runs but is not a
// recognisable GCC or Clang.
var ErrUnknownCompiler = errors.New("unrecognised compiler")

// Probe runs `<compiler> --version`, `-dumpfullversion -dumpversion` and
// `-dumpmachine` — concurrently, so the wall cost is one process start — and
// parses the identity out of them.
func Probe(ctx context.Context, compiler string) (Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	var (
		wg                     sync.WaitGroup
		versionOut, fullOut    string
		machineOut             string
		versionErr, machineErr error
		fullErr                error
		versionArgs, fullArgs  = []string{"--version"}, []string{"-dumpfullversion", "-dumpversion"}
		machineArgs            = []string{"-dumpmachine"}
	)
	wg.Add(3)
	go func() { defer wg.Done(); versionOut, versionErr = runner(ctx, compiler, versionArgs...) }()
	go func() { defer wg.Done(); fullOut, fullErr = runner(ctx, compiler, fullArgs...) }()
	go func() { defer wg.Done(); machineOut, machineErr = runner(ctx, compiler, machineArgs...) }()
	wg.Wait()

	if versionErr != nil {
		return Identity{}, fmt.Errorf("failed to run %s --version: %w", compiler, versionErr)
	}
	if fullErr != nil {
		// GCC before 7 has no -dumpfullversion.
		fullOut, _ = runner(ctx, compiler, "-dumpversion")
	}
	if machineErr != nil {
		machineOut = ""
	}
	id, ok := ParseIdentity(versionOut, fullOut, machineOut)
	if !ok {
		return Identity{}, fmt.Errorf("%s: %w", compiler, ErrUnknownCompiler)
	}
	return id, nil
}

type memoEntry struct {
	id  Identity
	err error
}

var (
	memoMu sync.Mutex
	memo   = map[string]memoEntry{}
)

// ProbeCached is Probe with two caches so a build of thousands of
// translation units does not probe per file: an in-process memo (including
// failures) and, when cacheDir is non-empty, an on-disk cache keyed by the
// resolved compiler path, size and mtime, shared by the many short-lived
// hgbuild processes a `make -jN` starts. A changed compiler binary changes
// size/mtime and is re-probed. Disk cache errors are ignored: it only saves
// time.
func ProbeCached(ctx context.Context, compiler, cacheDir string) (Identity, error) {
	memoKey := cacheDir + "\x00" + compiler
	memoMu.Lock()
	if e, ok := memo[memoKey]; ok {
		memoMu.Unlock()
		return e.id, e.err
	}
	memoMu.Unlock()

	id, err := probeWithDisk(ctx, compiler, cacheDir)

	memoMu.Lock()
	memo[memoKey] = memoEntry{id: id, err: err}
	memoMu.Unlock()
	return id, err
}

type diskEntry struct {
	Size    int64    `json:"size"`
	ModNano int64    `json:"mod_ns"`
	ID      Identity `json:"id"`
}

func probeWithDisk(ctx context.Context, compiler, cacheDir string) (Identity, error) {
	if cacheDir == "" {
		return Probe(ctx, compiler)
	}
	resolved, err := exec.LookPath(compiler)
	if err != nil {
		return Probe(ctx, compiler)
	}
	if abs, absErr := filepath.Abs(resolved); absErr == nil {
		resolved = abs
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		return Probe(ctx, compiler)
	}
	path := filepath.Join(cacheDir, cacheFileName)
	entries := readDiskCache(path)
	if e, ok := entries[resolved]; ok && e.Size == fi.Size() && e.ModNano == fi.ModTime().UnixNano() {
		return e.ID, nil
	}

	id, err := Probe(ctx, compiler)
	if err != nil {
		return id, err
	}
	if len(entries) >= maxCacheEntries {
		entries = map[string]diskEntry{}
	}
	entries[resolved] = diskEntry{Size: fi.Size(), ModNano: fi.ModTime().UnixNano(), ID: id}
	writeDiskCache(path, entries)
	return id, nil
}

func readDiskCache(path string) map[string]diskEntry {
	entries := map[string]diskEntry{}
	data, err := os.ReadFile(path)
	if err != nil {
		return entries
	}
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return map[string]diskEntry{}
	}
	return entries
}

// writeDiskCache replaces the cache file atomically (temp file + rename) so
// concurrent hgbuild processes never read a torn file. Errors are ignored.
func writeDiskCache(path string, entries map[string]diskEntry) {
	data, err := json.Marshal(entries)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), cacheFileName+".*.tmp")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), path) != nil {
		_ = os.Remove(tmp.Name())
	}
}
