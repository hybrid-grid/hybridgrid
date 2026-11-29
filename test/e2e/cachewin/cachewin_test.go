// Package cachewin is an end-to-end check of the hgbuild client cache with
// the real binaries: a real coordinator, a real worker and the system gcc.
//
// It mirrors a user who rebuilds the same project over and over on Windows
// (cmd.exe -> a PowerShell script -> many concurrent `hgbuild -v cc
// --no-fallback -O2 -c src\x.c -o obj\x.o`, a new HG_BUILD_ID every run) and
// must get [cache] for every file on the second run. It runs on both OSes
// and skips only when gcc/g++ are missing.
package cachewin

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

type fixture struct {
	hgbuild   string
	coordAddr string // gRPC address handed to hgbuild
	httpAddr  string // coordinator ops HTTP (metrics)
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			t.Fatalf("go.mod not found above %s", dir)
		}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// cleanEnv is the environment the runner provides, minus anything that could
// steer hgbuild from the outside.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k := strings.ToUpper(strings.SplitN(kv, "=", 2)[0])
		if strings.HasPrefix(k, "HG_") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// withEnv returns env with the given KEY=VALUE pairs set (replacing any
// existing key, case-insensitively as Windows does).
func withEnv(env []string, kv ...string) []string {
	drop := map[string]bool{}
	for _, p := range kv {
		drop[strings.ToUpper(strings.SplitN(p, "=", 2)[0])] = true
	}
	out := make([]string, 0, len(env)+len(kv))
	for _, e := range env {
		if !drop[strings.ToUpper(strings.SplitN(e, "=", 2)[0])] {
			out = append(out, e)
		}
	}
	return append(out, kv...)
}

// isolatedHome returns a fresh home directory and the env vars that point
// os.UserHomeDir at it on every OS.
func isolatedHome(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	return []string{"HOME=" + home, "USERPROFILE=" + home}
}

func goBuild(t *testing.T, root, out, pkg string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, pkg)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, b)
	}
}

// startProc starts a long-running subprocess logging to a file and always
// kills it on cleanup.
func startProc(t *testing.T, name, bin string, args ...string) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), name+".log")
	lf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.Env = withEnv(cleanEnv(), isolatedHome(t)...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
		lf.Close()
		if t.Failed() {
			b, _ := os.ReadFile(logPath)
			t.Logf("---- %s log ----\n%s", name, b)
		}
	})
	return logPath
}

func setup(t *testing.T) *fixture {
	t.Helper()
	for _, c := range []string{"gcc", "g++"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skipf("%s not on PATH: %v", c, err)
		}
	}
	root := repoRoot(t)
	bin := t.TempDir()
	var wg sync.WaitGroup
	for _, n := range []string{"hgbuild", "hg-coord", "hg-worker"} {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			goBuild(t, root, filepath.Join(bin, exeName(n)), "./cmd/"+n)
		}(n)
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}

	f := &fixture{hgbuild: filepath.Join(bin, exeName("hgbuild"))}
	grpcPort, httpPort := freePort(t), freePort(t)
	f.coordAddr = fmt.Sprintf("127.0.0.1:%d", grpcPort)
	f.httpAddr = fmt.Sprintf("127.0.0.1:%d", httpPort)

	startProc(t, "hg-coord", filepath.Join(bin, exeName("hg-coord")), "serve",
		"--no-mdns",
		"--grpc-port", strconv.Itoa(grpcPort),
		"--http-port", strconv.Itoa(httpPort),
		"--artifact-dir", "", "--gradle-cache-dir", "")
	waitFor(t, 60*time.Second, "coordinator /health", func() bool {
		_, err := httpGet(f.httpAddr, "/health")
		return err == nil
	})

	workerPort := freePort(t)
	startProc(t, "hg-worker", filepath.Join(bin, exeName("hg-worker")), "serve",
		"--coordinator", f.coordAddr,
		"--port", strconv.Itoa(workerPort),
		"--http-port", strconv.Itoa(freePort(t)),
		"--advertise-address", fmt.Sprintf("127.0.0.1:%d", workerPort),
		"--worker-id", "cachewin-worker")
	waitFor(t, 90*time.Second, "worker registration", func() bool {
		out, _, err := runHg(f, f.env(isolatedHome(t)), t.TempDir(), 30*time.Second, "workers", "-C", f.coordAddr)
		return err == nil && strings.Contains(out, "cachewin-worker")
	})
	return f
}

func (f *fixture) env(extra []string, kv ...string) []string {
	return withEnv(cleanEnv(), append(append([]string{}, extra...), kv...)...)
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", d, what)
}

func httpGet(addr, path string) (string, error) {
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + addr + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		return string(b), fmt.Errorf("status %d", resp.StatusCode)
	}
	return string(b), nil
}

var metricRe = regexp.MustCompile(`(?m)^(hybridgrid_cache_(?:hits|misses)_total)\s+([0-9.e+]+)$`)

// cacheMetrics returns (hits, misses) from the coordinator's /metrics.
func (f *fixture) cacheMetrics(t *testing.T) (hits, misses int) {
	t.Helper()
	body, err := httpGet(f.httpAddr, "/metrics")
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	for _, m := range metricRe.FindAllStringSubmatch(body, -1) {
		v, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			t.Fatalf("metric %s=%q: %v", m[1], m[2], err)
		}
		if strings.Contains(m[1], "hits") {
			hits = int(v)
		} else {
			misses = int(v)
		}
	}
	return hits, misses
}

func runHg(f *fixture, env []string, dir string, timeout time.Duration, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.hgbuild, args...)
	cmd.Dir = dir
	cmd.Env = env
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err = cmd.Run()
	return so.String(), se.String(), err
}

// project is a tree of sources under src\ with an obj\ output directory.
type project struct {
	root  string
	files []string // relative paths, native separators
}

const cSource = `#include <stdint.h>
#include <stdio.h>

static uint32_t mix%[1]d(uint32_t x) { return x * 2654435761u + %[1]d; }

int unit_%[1]d(void) {
    uint32_t v = mix%[1]d(%[1]d);
    printf("unit %[1]d: %%u\n", (unsigned)v);
    return (int)(v & 0xff);
}
`

const cxxSource = `#include <cstdint>
#include <cstdio>
#include <vector>

namespace {
std::vector<std::uint32_t> table%[1]d() {
    std::vector<std::uint32_t> t;
    for (std::uint32_t i = 0; i < 16; ++i) t.push_back(i * %[1]d);
    return t;
}
}

int unit_%[1]d() {
    auto t = table%[1]d();
    std::printf("unit %[1]d: %%u\n", static_cast<unsigned>(t.back()));
    return static_cast<int>(t.size());
}
`

const brokenSource = "#include <stdio.h>\nint broken(void) { return not_declared_anywhere; }\n"

// newProject writes nC C files and nCxx C++ files (CRLF line endings, as a
// Windows checkout has them).
func newProject(t *testing.T, nC, nCxx int) *project {
	t.Helper()
	p := &project{root: t.TempDir()}
	for _, d := range []string{"src", "obj"} {
		if err := os.MkdirAll(filepath.Join(p.root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	add := func(name, body string) {
		body = strings.ReplaceAll(body, "\n", "\r\n")
		if err := os.WriteFile(filepath.Join(p.root, "src", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		p.files = append(p.files, filepath.Join("src", name))
	}
	for i := 0; i < nC; i++ {
		add(fmt.Sprintf("unit_%04d.c", i), fmt.Sprintf(cSource, i))
	}
	for i := 0; i < nCxx; i++ {
		add(fmt.Sprintf("unit_%04d.cc", nC+i), fmt.Sprintf(cxxSource, nC+i))
	}
	return p
}

func (p *project) addBroken(t *testing.T) string {
	t.Helper()
	rel := filepath.Join("src", "broken.c")
	if err := os.WriteFile(filepath.Join(p.root, rel), []byte(brokenSource), 0o644); err != nil {
		t.Fatal(err)
	}
	p.files = append(p.files, rel)
	return rel
}

// objOf is obj\<name>.o for a src\<name> path.
func objOf(src string) string { return filepath.Join("obj", filepath.Base(src)+".o") }

// hgArgs is the user's command line: hgbuild -v cc|c++ --no-fallback -O2
// [-std=c++17] -c src\x.c -o obj\x.c.o
func hgArgs(src string) []string {
	sub, extra := "cc", []string(nil)
	if strings.HasSuffix(src, ".cc") {
		sub, extra = "c++", []string{"-std=c++17"}
	}
	args := []string{"-v", sub, "--no-fallback", "-O2"}
	args = append(args, extra...)
	return append(args, "-c", src, "-o", objOf(src))
}

type outcome struct {
	src            string
	out, errOut    string
	err            error
	served         string // "cache", "remote", "local" or ""
	objectProduced bool
}

var servedRe = regexp.MustCompile(`(?m)^\[(cache|remote|local)\] `)

func classify(p *project, o *outcome) {
	if m := servedRe.FindStringSubmatch(o.out + "\n" + o.errOut); m != nil {
		o.served = m[1]
	}
	if st, err := os.Stat(filepath.Join(p.root, objOf(o.src))); err == nil && st.Size() > 0 {
		o.objectProduced = true
	}
}

func (o *outcome) dump() string {
	return fmt.Sprintf("--- %s (err=%v served=%q object=%v)\nstdout:\n%s\nstderr:\n%s\n",
		o.src, o.err, o.served, o.objectProduced, o.out, o.errOut)
}

// runPass compiles every file with at most jobs hgbuild processes at once.
func (f *fixture) runPass(t *testing.T, p *project, env []string, buildID string, jobs int) []*outcome {
	t.Helper()
	// Every pass starts from an empty obj\ so "produces the object file" is
	// really observed.
	_ = os.RemoveAll(filepath.Join(p.root, "obj"))
	if err := os.MkdirAll(filepath.Join(p.root, "obj"), 0o755); err != nil {
		t.Fatal(err)
	}
	env = withEnv(env, "HG_COORDINATOR="+f.coordAddr, "HG_BUILD_ID="+buildID)
	res := make([]*outcome, len(p.files))
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	for i, src := range p.files {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, src string) {
			defer wg.Done()
			defer func() { <-sem }()
			o := &outcome{src: src}
			o.out, o.errOut, o.err = runHg(f, env, p.root, 3*time.Minute, hgArgs(src)...)
			classify(p, o)
			res[i] = o
		}(i, src)
	}
	wg.Wait()
	return res
}

// expect asserts every successful compile was served as want and that
// failing sources (names containing "broken") fail and leave no object.
func expect(t *testing.T, label string, res []*outcome, want string) {
	t.Helper()
	bad := 0
	var dumps strings.Builder
	count := map[string]int{}
	for _, o := range res {
		if strings.Contains(o.src, "broken") {
			if o.err == nil || o.objectProduced {
				bad++
				dumps.WriteString("expected failure: " + o.dump())
			}
			continue
		}
		count[o.served]++
		all := o.out + o.errOut
		diag := strings.Contains(all, "[cache] Cache directory") // -v self-diagnosis
		if want == "remote" {
			diag = diag && strings.Contains(all, "[cache] Cache miss") && strings.Contains(all, "cache_key=")
		}
		if o.err != nil || o.served != want || !o.objectProduced || !diag {
			bad++
			dumps.WriteString(o.dump())
		}
	}
	t.Logf("%s: served counts (excluding failing sources) = %v", label, count)
	if bad > 0 {
		t.Errorf("%s: %d file(s) not served as [%s]:\n%s", label, bad, want, dumps.String())
	}
}

// buildIDFor is the HG_BUILD_ID prefix of run n of the current (sub)test:
// the subtest name's "/" is outside the build-ID charset, which would make
// hgbuild replace the ID with a generated one.
func buildIDFor(t *testing.T, n int) string {
	t.Helper()
	return fmt.Sprintf("e2e-%s-%d", strings.NewReplacer("/", "-", " ", "_").Replace(t.Name()), n)
}

// expectCacheBuild asks the coordinator (telemetry gRPC, the same data the
// dashboard's /api/v1/builds is built from) about a build whose compiles were
// served from the client cache: the build must exist and hold wantHits
// from_cache tasks, finished and without a worker. A build that also had a
// failing source (hasFailure) is allowed to be "failed" overall; otherwise
// it must be "completed" with exactly wantHits tasks.
func (f *fixture) expectCacheBuild(t *testing.T, buildID string, wantHits int, hasFailure bool) {
	t.Helper()
	conn, err := grpc.NewClient(f.coordAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial coordinator: %v", err)
	}
	defer conn.Close()
	tele := pb.NewTelemetryServiceClient(conn)

	var resp *pb.GetTelemetryBuildResponse
	waitFor(t, 15*time.Second, "coordinator to know build "+buildID, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err = tele.GetBuild(ctx, &pb.GetTelemetryBuildRequest{BuildId: buildID})
		return err == nil
	})

	fromCache := 0
	for _, task := range resp.GetTasks() {
		if !task.GetFromCache() {
			continue
		}
		fromCache++
		if task.GetStatus() != "completed" || task.GetWorkerId() != "" || task.GetBuildType() != "cpp" ||
			task.GetSourceFile() == "" || task.GetCompletedAtMs() == 0 {
			t.Errorf("from_cache task %s = %v, want completed, no worker, cpp, with a source file", task.GetId(), task)
		}
	}
	b := resp.GetBuild()
	t.Logf("coordinator build %s: status=%s total=%d completed=%d failed=%d running=%d from_cache=%d (tasks listed with from_cache: %d)",
		buildID, b.GetStatus(), b.GetTotalTasks(), b.GetCompletedTasks(), b.GetFailedTasks(), b.GetRunningTasks(), b.GetFromCacheCount(), fromCache)
	if fromCache != wantHits || int(b.GetFromCacheCount()) != wantHits {
		t.Errorf("build %s: %d from_cache tasks listed, from_cache_count=%d; want %d (one per cached compile)",
			buildID, fromCache, b.GetFromCacheCount(), wantHits)
	}
	if b.GetRunningTasks() != 0 || b.GetStatus() == "running" {
		t.Errorf("build %s not finished: status=%s running=%d", buildID, b.GetStatus(), b.GetRunningTasks())
	}
	if !hasFailure && (b.GetStatus() != "completed" || int(b.GetTotalTasks()) != wantHits) {
		t.Errorf("cache-only build %s: status=%s total=%d, want completed with %d tasks", buildID, b.GetStatus(), b.GetTotalTasks(), wantHits)
	}
}

func (f *fixture) cacheStats(t *testing.T, env []string, dir string) string {
	t.Helper()
	out, errOut, err := runHg(f, env, dir, time.Minute, "cache", "stats")
	if err != nil {
		t.Fatalf("cache stats: %v\n%s%s", err, out, errOut)
	}
	return out
}

// scenario is the core check: run 1 all [remote], run 2 (new HG_BUILD_ID)
// all [cache], coordinator hit counter == files, cache stats consistent.
func (f *fixture) scenario(t *testing.T, p *project, env []string, jobs int, runPass func(buildID string) []*outcome) {
	t.Helper()
	files := 0
	for _, src := range p.files {
		if !strings.Contains(src, "broken") {
			files++
		}
	}
	hits0, _ := f.cacheMetrics(t)

	stats0 := f.cacheStats(t, env, p.root)
	t.Logf("cache stats before:\n%s", stats0)

	r1 := runPass(buildIDFor(t, 1) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10))
	expect(t, "run 1", r1, "remote")
	stats1 := f.cacheStats(t, env, p.root)
	t.Logf("cache stats after run 1:\n%s", stats1)
	if hits, _ := f.cacheMetrics(t); hits != hits0 {
		t.Errorf("run 1 reported %d cache hits to the coordinator, want 0", hits-hits0)
	}

	build2 := buildIDFor(t, 2) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	r2 := runPass(build2)
	expect(t, "run 2", r2, "cache")
	f.expectCacheBuild(t, build2, files, files < len(p.files))
	stats2 := f.cacheStats(t, env, p.root)
	t.Logf("cache stats after run 2:\n%s", stats2)
	if !strings.Contains(stats2, "Entries:") {
		t.Errorf("cache stats has no Entries line:\n%s", stats2)
	}
	if hits, _ := f.cacheMetrics(t); hits-hits0 != files {
		t.Errorf("coordinator hybridgrid_cache_hits_total grew by %d after run 2, want %d", hits-hits0, files)
	}
	if t.Failed() {
		t.Logf("stats before:\n%s\nafter run 1:\n%s\nafter run 2:\n%s", stats0, stats1, stats2)
	}
}

func TestClientCacheEndToEnd(t *testing.T) {
	f := setup(t)

	// Sequential, isolated home: the baseline.
	t.Run("sequential", func(t *testing.T) {
		p := newProject(t, 3, 3)
		env := f.env(isolatedHome(t))
		f.scenario(t, p, env, 1, func(id string) []*outcome { return f.runPass(t, p, env, id, 1) })
	})

	// 16 hgbuild processes at once over 32 files, plus one source that does
	// not compile (a toolchain mismatch on a worker): the rest must cache.
	t.Run("concurrent16_with_failing_source", func(t *testing.T) {
		p := newProject(t, 16, 15)
		p.addBroken(t)
		env := f.env(isolatedHome(t))
		f.scenario(t, p, env, 16, func(id string) []*outcome { return f.runPass(t, p, env, id, 16) })
	})

	// The runner's own environment: no HOME/USERPROFILE override at all, as
	// on the user's machine. Only on CI, where that home is disposable.
	t.Run("runner_environment", func(t *testing.T) {
		if os.Getenv("GITHUB_ACTIONS") != "true" {
			t.Skip("uses the real home directory; only runs on GitHub Actions")
		}
		p := newProject(t, 4, 4)
		env := f.env(nil)
		if out, errOut, err := runHg(f, env, p.root, time.Minute, "cache", "clear"); err != nil {
			t.Fatalf("cache clear: %v\n%s%s", err, out, errOut)
		}
		f.scenario(t, p, env, 16, func(id string) []*outcome { return f.runPass(t, p, env, id, 16) })
	})

	// Launched exactly like the user's build.ps1: Start-Process with a single
	// ArgumentList string, redirected stdout/stderr files, -WorkingDirectory.
	t.Run("powershell_start_process", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("Windows PowerShell only")
		}
		ps, err := exec.LookPath("powershell")
		if err != nil {
			t.Skipf("powershell not found: %v", err)
		}
		p := newProject(t, 6, 6)
		env := f.env(isolatedHome(t))
		f.scenario(t, p, env, 4, func(id string) []*outcome { return f.runPowerShellPass(t, ps, p, env, id, 4) })
	})
}

const psScript = `param([string]$HgBuild, [string]$Root, [string]$Files, [int]$Jobs)
$ErrorActionPreference = "Continue"
Set-Location -LiteralPath $Root
[Environment]::CurrentDirectory = $Root
New-Item -ItemType Directory -Path "logs" -Force | Out-Null
$active = New-Object System.Collections.ArrayList
foreach ($f in ($Files -split ';')) {
    while ($active.Count -ge $Jobs) {
        Start-Sleep -Milliseconds 50
        foreach ($j in @($active)) { if ($j.HasExited) { [void]$active.Remove($j) } }
    }
    $name = [System.IO.Path]::GetFileName($f)
    if ($f.EndsWith(".cc")) { $sub = "c++"; $extra = "-std=c++17" } else { $sub = "cc"; $extra = "" }
    $argLine = "-v $sub --no-fallback -O2 $extra -c $f -o obj\${name}.o"
    $p = Start-Process -FilePath $HgBuild -ArgumentList $argLine -WorkingDirectory $Root ` + "`" + `
        -NoNewWindow -PassThru ` + "`" + `
        -RedirectStandardOutput ("logs\" + $name + ".out.txt") ` + "`" + `
        -RedirectStandardError ("logs\" + $name + ".err.txt")
    $null = $p.Handle
    [void]$active.Add($p)
}
while ($active.Count -gt 0) {
    Start-Sleep -Milliseconds 50
    foreach ($j in @($active)) { if ($j.HasExited) { [void]$active.Remove($j) } }
}
exit 0
`

func (f *fixture) runPowerShellPass(t *testing.T, ps string, p *project, env []string, buildID string, jobs int) []*outcome {
	t.Helper()
	_ = os.RemoveAll(filepath.Join(p.root, "obj"))
	_ = os.RemoveAll(filepath.Join(p.root, "logs"))
	if err := os.MkdirAll(filepath.Join(p.root, "obj"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "run.ps1")
	if err := os.WriteFile(script, []byte(psScript), 0o644); err != nil {
		t.Fatal(err)
	}
	env = withEnv(env, "HG_COORDINATOR="+f.coordAddr, "HG_BUILD_ID="+buildID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, ps, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script,
		"-HgBuild", f.hgbuild, "-Root", p.root, "-Files", strings.Join(p.files, ";"), "-Jobs", strconv.Itoa(jobs))
	cmd.Env = env
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("powershell driver: %v\n%s", err, b)
	}
	var res []*outcome
	for _, src := range p.files {
		o := &outcome{src: src}
		name := filepath.Base(src)
		ob, _ := os.ReadFile(filepath.Join(p.root, "logs", name+".out.txt"))
		eb, _ := os.ReadFile(filepath.Join(p.root, "logs", name+".err.txt"))
		o.out, o.errOut = string(ob), string(eb)
		// The driver does not propagate exit codes; the object file and the
		// status line decide.
		classify(p, o)
		if !o.objectProduced {
			o.err = fmt.Errorf("no object produced")
		}
		res = append(res, o)
	}
	return res
}
