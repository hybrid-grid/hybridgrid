package toolchain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseIdentity(t *testing.T) {
	tests := []struct {
		name        string
		version     string
		fullVersion string
		machine     string
		want        Identity
		wantOK      bool
	}{
		{
			name:        "WinLibs MinGW GCC 16",
			version:     "gcc.exe (MinGW-W64 x86_64-ucrt-posix-seh, built by Brecht Sanders, r2) 16.2.0\nCopyright (C) 2026 Free Software Foundation, Inc.\n",
			fullVersion: "16.2.0\r\n",
			machine:     "x86_64-w64-mingw32\r\n",
			want:        Identity{Family: FamilyGCC, Version: "16.2.0", Target: "x86_64-w64-mingw32"},
			wantOK:      true,
		},
		{
			name:        "MSYS2 MinGW GCC 13",
			version:     "gcc.exe (Rev3, Built by MSYS2 project) 13.2.0\n",
			fullVersion: "13.2.0\n",
			machine:     "x86_64-w64-mingw32\n",
			want:        Identity{Family: FamilyGCC, Version: "13.2.0", Target: "x86_64-w64-mingw32"},
			wantOK:      true,
		},
		{
			name:        "Ubuntu GCC",
			version:     "gcc (Ubuntu 13.2.0-23ubuntu4) 13.2.0\nCopyright (C) 2023 Free Software Foundation, Inc.\n",
			fullVersion: "13.2.0\n",
			machine:     "x86_64-linux-gnu\n",
			want:        Identity{Family: FamilyGCC, Version: "13.2.0", Target: "x86_64-linux-gnu"},
			wantOK:      true,
		},
		{
			name:        "Arch GCC with date",
			version:     "gcc (GCC) 16.2.1 20260810\nCopyright (C) 2026 Free Software Foundation, Inc.\n",
			fullVersion: "16.2.1\n",
			machine:     "x86_64-pc-linux-gnu\n",
			want:        Identity{Family: FamilyGCC, Version: "16.2.1", Target: "x86_64-pc-linux-gnu"},
			wantOK:      true,
		},
		{
			name:    "old GCC without -dumpfullversion falls back to --version",
			version: "gcc (Debian 6.3.0-18+deb9u1) 6.3.0 20170516\n",
			machine: "x86_64-linux-gnu\n",
			want:    Identity{Family: FamilyGCC, Version: "6.3.0", Target: "x86_64-linux-gnu"},
			wantOK:  true,
		},
		{
			name:        "cc alias on Ubuntu has no gcc in the name",
			version:     "cc (Ubuntu 11.4.0-1ubuntu1~22.04) 11.4.0\nCopyright (C) 2021 Free Software Foundation, Inc.\n",
			fullVersion: "11.4.0\n",
			machine:     "x86_64-linux-gnu\n",
			want:        Identity{Family: FamilyGCC, Version: "11.4.0", Target: "x86_64-linux-gnu"},
			wantOK:      true,
		},
		{
			name:        "g++ Red Hat",
			version:     "g++ (GCC) 14.1.1 20240522 (Red Hat 14.1.1-5)\n",
			fullVersion: "14.1.1\n",
			machine:     "x86_64-redhat-linux\n",
			want:        Identity{Family: FamilyGCC, Version: "14.1.1", Target: "x86_64-redhat-linux"},
			wantOK:      true,
		},
		{
			name:        "LLVM clang on Linux ignores fake -dumpversion",
			version:     "clang version 17.0.6\nTarget: x86_64-pc-linux-gnu\nThread model: posix\nInstalledDir: /usr/bin\n",
			fullVersion: "4.2.1\n",
			machine:     "x86_64-pc-linux-gnu\n",
			want:        Identity{Family: FamilyClang, Version: "17.0.6", Target: "x86_64-pc-linux-gnu"},
			wantOK:      true,
		},
		{
			name:        "Debian clang",
			version:     "Debian clang version 14.0.6\nTarget: x86_64-pc-linux-gnu\n",
			fullVersion: "4.2.1\n",
			machine:     "x86_64-pc-linux-gnu\n",
			want:        Identity{Family: FamilyClang, Version: "14.0.6", Target: "x86_64-pc-linux-gnu"},
			wantOK:      true,
		},
		{
			name:        "Apple clang answering to gcc on macOS",
			version:     "Apple clang version 15.0.0 (clang-1500.3.9.4)\nTarget: arm64-apple-darwin23.4.0\nThread model: posix\n",
			fullVersion: "4.2.1\n",
			machine:     "arm64-apple-darwin23.4.0\n",
			want:        Identity{Family: FamilyAppleClang, Version: "15.0.0", Target: "arm64-apple-darwin23.4.0"},
			wantOK:      true,
		},
		{
			name:        "old Apple LLVM",
			version:     "Apple LLVM version 10.0.0 (clang-1000.11.45.5)\nTarget: x86_64-apple-darwin18.2.0\n",
			fullVersion: "4.2.1\n",
			machine:     "x86_64-apple-darwin18.2.0\n",
			want:        Identity{Family: FamilyAppleClang, Version: "10.0.0", Target: "x86_64-apple-darwin18.2.0"},
			wantOK:      true,
		},
		{
			name:        "llvm-mingw clang",
			version:     "clang version 18.1.8\nTarget: x86_64-w64-windows-gnu\n",
			fullVersion: "4.2.1\n",
			machine:     "x86_64-w64-windows-gnu\n",
			want:        Identity{Family: FamilyClang, Version: "18.1.8", Target: "x86_64-w64-windows-gnu"},
			wantOK:      true,
		},
		{
			name:    "unrecognised compiler",
			version: "tcc version 0.9.27\n",
			wantOK:  false,
		},
		{
			name:    "garbage",
			version: "",
			wantOK:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseIdentity(tt.version, tt.fullVersion, tt.machine)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (got %+v)", ok, tt.wantOK, got)
			}
			if ok && got != tt.want {
				t.Errorf("identity = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNormalizeTarget(t *testing.T) {
	tests := []struct{ in, want string }{
		{"x86_64-w64-mingw32", "x86_64-mingw32"},
		{"x86_64-pc-linux-gnu", "x86_64-linux-gnu"},
		{"x86_64-linux-gnu", "x86_64-linux-gnu"},
		{"x86_64-redhat-linux", "x86_64-linux-gnu"},
		{"x86_64-unknown-linux-gnu", "x86_64-linux-gnu"},
		{"aarch64-linux-gnu", "aarch64-linux-gnu"},
		{"arm64-apple-darwin23.4.0", "aarch64-darwin"},
		{"aarch64-apple-darwin22.1.0", "aarch64-darwin"},
		{"AMD64-pc-windows-msvc", "x86_64-windows-msvc"},
		{"x86_64-alpine-linux-musl", "x86_64-linux-musl"},
		{" x86_64-w64-mingw32\r\n", "x86_64-mingw32"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := NormalizeTarget(tt.in); got != tt.want {
			t.Errorf("NormalizeTarget(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestNormalizeName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"gcc", "gcc"},
		{"/usr/bin/gcc", "gcc"},
		{`C:\winlibs\mingw64\bin\GCC.EXE`, "gcc"},
		{"x86_64-w64-mingw32-g++", "x86_64-w64-mingw32-g++"},
		{"cl.exe", "cl"},
	}
	for _, tt := range tests {
		if got := NormalizeName(tt.in); got != tt.want {
			t.Errorf("NormalizeName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCompatible(t *testing.T) {
	gcc16 := Identity{Family: FamilyGCC, Version: "16.2.0", Target: "x86_64-w64-mingw32"}
	tests := []struct {
		name   string
		worker Identity
		want   bool
	}{
		{"identical", gcc16, true},
		{"same major, other minor", Identity{Family: FamilyGCC, Version: "16.1.0", Target: "x86_64-w64-mingw32"}, true},
		{"older major", Identity{Family: FamilyGCC, Version: "13.2.0", Target: "x86_64-w64-mingw32"}, false},
		{"other family", Identity{Family: FamilyClang, Version: "16.0.0", Target: "x86_64-w64-mingw32"}, false},
		{"other target", Identity{Family: FamilyGCC, Version: "16.2.0", Target: "i686-w64-mingw32"}, false},
		{"vendor spelling differences are ignored", Identity{Family: FamilyGCC, Version: "16.2.0", Target: "x86_64-pc-mingw32"}, true},
		{"worker version unknown", Identity{Family: FamilyGCC, Target: "x86_64-w64-mingw32"}, true},
		{"worker target unknown", Identity{Family: FamilyGCC, Version: "16.2.0"}, true},
		{"worker entirely unknown", Identity{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := Compatible(gcc16, tt.worker)
			if got != tt.want {
				t.Errorf("Compatible = %v (%s), want %v", got, reason, tt.want)
			}
			if !got && reason == "" {
				t.Error("incompatible result must explain itself")
			}
		})
	}
}

func TestIdentity_ProtoRoundTrip(t *testing.T) {
	in := Identity{Name: "gcc", Family: FamilyGCC, Version: "16.2.0", Target: "x86_64-w64-mingw32"}
	if got := FromProto(in.ToProto()); got != in {
		t.Errorf("round trip = %+v, want %+v", got, in)
	}
	if (Identity{}).ToProto() != nil {
		t.Error("zero identity must serialize as nil so old coordinators see no field")
	}
	if FromProto(nil).Known() {
		t.Error("nil proto must give an unknown identity")
	}
}

func fakeRunner(outputs map[string]string, calls *atomic.Int32) func(context.Context, string, ...string) (string, error) {
	return func(_ context.Context, name string, args ...string) (string, error) {
		calls.Add(1)
		out, ok := outputs[strings.Join(args, " ")]
		if !ok {
			return "", errors.New("unsupported flag")
		}
		return out, nil
	}
}

func withRunner(t *testing.T, r func(context.Context, string, ...string) (string, error)) {
	t.Helper()
	old := runner
	runner = r
	memoMu.Lock()
	memo = map[string]memoEntry{}
	memoMu.Unlock()
	t.Cleanup(func() {
		runner = old
		memoMu.Lock()
		memo = map[string]memoEntry{}
		memoMu.Unlock()
	})
}

func TestProbe(t *testing.T) {
	var calls atomic.Int32
	withRunner(t, fakeRunner(map[string]string{
		"--version":                     "gcc.exe (MinGW-W64 x86_64-ucrt-posix-seh, built by Brecht Sanders, r2) 16.2.0\n",
		"-dumpfullversion -dumpversion": "16.2.0\n",
		"-dumpmachine":                  "x86_64-w64-mingw32\n",
	}, &calls))

	id, err := Probe(context.Background(), "gcc")
	if err != nil {
		t.Fatal(err)
	}
	want := Identity{Family: FamilyGCC, Version: "16.2.0", Target: "x86_64-w64-mingw32"}
	if id != want {
		t.Errorf("identity = %+v, want %+v", id, want)
	}
}

func TestProbe_OldGCCFallsBackToDumpversion(t *testing.T) {
	var calls atomic.Int32
	withRunner(t, fakeRunner(map[string]string{
		"--version":    "gcc (GCC) 4.8.5 20150623 (Red Hat 4.8.5-44)\n",
		"-dumpversion": "4.8.5\n",
		"-dumpmachine": "x86_64-redhat-linux\n",
	}, &calls))

	id, err := Probe(context.Background(), "gcc")
	if err != nil {
		t.Fatal(err)
	}
	if id.Version != "4.8.5" {
		t.Errorf("version = %q, want 4.8.5", id.Version)
	}
}

func TestProbe_Failures(t *testing.T) {
	var calls atomic.Int32
	withRunner(t, fakeRunner(nil, &calls))
	if _, err := Probe(context.Background(), "gcc"); err == nil {
		t.Error("compiler that cannot run must be an error")
	}

	withRunner(t, fakeRunner(map[string]string{"--version": "tcc version 0.9.27\n"}, &calls))
	if _, err := Probe(context.Background(), "tcc"); !errors.Is(err, ErrUnknownCompiler) {
		t.Errorf("err = %v, want ErrUnknownCompiler", err)
	}
}

func TestProbeCached_MemoAndDisk(t *testing.T) {
	// A real file stands in for the compiler binary: the disk cache keys on
	// its resolved path, size and mtime.
	binDir := t.TempDir()
	name := "fakecc"
	if runtime.GOOS == "windows" {
		name += ".exe" // LookPath only resolves executable extensions there
	}
	compilerPath := filepath.Join(binDir, name)
	if err := os.WriteFile(compilerPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cacheDir := t.TempDir()

	var calls atomic.Int32
	withRunner(t, fakeRunner(map[string]string{
		"--version":                     "gcc (GCC) 13.2.0\n",
		"-dumpfullversion -dumpversion": "13.2.0\n",
		"-dumpmachine":                  "x86_64-linux-gnu\n",
	}, &calls))

	first, err := ProbeCached(context.Background(), name, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("first probe ran %d commands, want 3", got)
	}

	// Same process: served from memory.
	if _, err := ProbeCached(context.Background(), name, cacheDir); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("memoised probe ran commands: %d total", got)
	}

	// A new process (empty memo): served from the disk cache.
	memoMu.Lock()
	memo = map[string]memoEntry{}
	memoMu.Unlock()
	second, err := ProbeCached(context.Background(), name, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("disk-cached probe ran commands: %d total", got)
	}
	if second != first {
		t.Errorf("disk cache returned %+v, want %+v", second, first)
	}

	// The compiler binary changes (size differs): re-probe.
	if err := os.WriteFile(compilerPath, []byte("#!/bin/sh\n# upgraded\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	memoMu.Lock()
	memo = map[string]memoEntry{}
	memoMu.Unlock()
	if _, err := ProbeCached(context.Background(), name, cacheDir); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 6 {
		t.Errorf("changed compiler was not re-probed: %d commands total, want 6", got)
	}
}

func TestProbeCached_MemoisesFailure(t *testing.T) {
	var calls atomic.Int32
	withRunner(t, fakeRunner(nil, &calls))
	for range 5 {
		if _, err := ProbeCached(context.Background(), "nocc", ""); err == nil {
			t.Fatal("want error")
		}
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("failing probe ran %d commands over 5 calls, want 3 (one probe)", got)
	}
}
