package build

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/compiler"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
)

type captureCompileServer struct {
	pb.UnimplementedBuildServiceServer
	requests chan *pb.CompileRequest
}

func (s *captureCompileServer) Compile(_ context.Context, req *pb.CompileRequest) (*pb.CompileResponse, error) {
	s.requests <- req
	return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED}, nil
}

func TestCompileRemote_BuildIDPropagated(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	capture := &captureCompileServer{requests: make(chan *pb.CompileRequest, 4)}
	grpcServer := grpc.NewServer()
	pb.RegisterBuildServiceServer(grpcServer, capture)
	go func() { _ = grpcServer.Serve(listener) }()
	defer grpcServer.Stop()
	grpcClient, err := client.New(client.Config{Address: listener.Addr().String(), Insecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer grpcClient.Close()
	svc := &Service{client: grpcClient, maxRetries: 1}
	req := &Request{TaskID: "task", SourceFile: "source.c", Args: &compiler.ParsedArgs{Compiler: "gcc"},
		TargetArch: pb.Architecture_ARCH_X86_64, Timeout: time.Second}
	for _, tc := range []struct {
		name, buildID string
	}{
		{"generated", ""}, {"environment", "my-build-42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HG_BUILD_ID", tc.buildID)
			for _, raw := range []bool{false, true} {
				var err error
				if raw {
					_, err = svc.compileRemoteRaw(context.Background(), req, []byte("int x;"), nil)
				} else {
					_, err = svc.compileRemotePreprocessed(context.Background(), req, []byte("int x;"))
				}
				if err != nil {
					t.Fatal(err)
				}
				got := <-capture.requests
				if tc.buildID != "" && got.BuildId != tc.buildID {
					t.Errorf("BuildId=%q, want %q", got.BuildId, tc.buildID)
				}
				if tc.buildID == "" && got.BuildId != "" {
					t.Errorf("BuildId=%q, want empty: lone calls must not mint a build session", got.BuildId)
				}
			}
		})
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	if cfg.CacheMaxSize != 10*1024 {
		t.Errorf("expected 10240 MB (10GB) cache size, got %d", cfg.CacheMaxSize)
	}
	if cfg.CacheTTLHours != 168 {
		t.Errorf("expected 168 hours TTL, got %d", cfg.CacheTTLHours)
	}
	if cfg.CoordinatorAddr != "localhost:9000" {
		t.Errorf("expected localhost:9000, got %s", cfg.CoordinatorAddr)
	}
	if !cfg.FallbackEnabled {
		t.Error("fallback should be enabled by default")
	}
	if cfg.Timeout != 5*time.Minute {
		t.Errorf("expected 5 minute timeout, got %v", cfg.Timeout)
	}
}

func TestNew_WithDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	if svc.preprocessor == nil {
		t.Error("preprocessor should not be nil")
	}
	if svc.fallback == nil {
		t.Error("fallback should not be nil")
	}
}

func TestNew_CacheFailure(t *testing.T) {
	cfg := DefaultConfig()
	// Use invalid cache dir (path that can't be created)
	cfg.CacheDir = "/nonexistent/path/that/cannot/exist/hybridgrid-test"

	svc, err := New(cfg)
	// Should not fail, just continue without cache
	if err != nil {
		t.Fatalf("New should not fail even with invalid cache: %v", err)
	}
	defer svc.Close()

	if svc.cache != nil {
		t.Log("Note: cache initialization succeeded unexpectedly, may be running as root")
	}
}

func TestService_Build_LocalFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}

	// Skip if gcc not available
	if _, err := os.Stat("/usr/bin/gcc"); os.IsNotExist(err) {
		if _, err := os.Stat("/usr/local/bin/gcc"); os.IsNotExist(err) {
			t.Skip("gcc not available")
		}
	}

	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(tmpDir, "cache")
	cfg.FallbackEnabled = true
	cfg.Verbose = true

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	// Create a simple C file
	srcFile := filepath.Join(tmpDir, "test.c")
	err = os.WriteFile(srcFile, []byte(`
int main(void) {
    return 0;
}
`), 0644)
	if err != nil {
		t.Fatal(err)
	}

	args := &compiler.ParsedArgs{
		Compiler:      "gcc",
		IsCompileOnly: true,
		InputFiles:    []string{srcFile},
	}

	req := &Request{
		TaskID:     "test-task-1",
		SourceFile: srcFile,
		OutputFile: filepath.Join(tmpDir, "test.o"),
		Args:       args,
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    30 * time.Second,
	}

	ctx := context.Background()
	result, err := svc.Build(ctx, req)
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	// Should use local fallback since no coordinator is connected
	if !result.Fallback {
		t.Error("expected fallback to be true")
	}
	if result.ExitCode != 0 {
		t.Errorf("expected exit code 0, got %d: %s", result.ExitCode, result.Stderr)
	}
	if len(result.ObjectFile) == 0 {
		t.Error("object file should not be empty")
	}
	if result.FallbackReason != "no coordinator connection" {
		t.Errorf("unexpected fallback reason: %s", result.FallbackReason)
	}
}

func TestService_Build_CacheHit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}

	// Skip if gcc not available
	if _, err := os.Stat("/usr/bin/gcc"); os.IsNotExist(err) {
		if _, err := os.Stat("/usr/local/bin/gcc"); os.IsNotExist(err) {
			t.Skip("gcc not available")
		}
	}

	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(tmpDir, "cache")
	cfg.FallbackEnabled = true
	cfg.Verbose = true

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	// Create a simple C file
	srcFile := filepath.Join(tmpDir, "test.c")
	err = os.WriteFile(srcFile, []byte(`
int add(int a, int b) {
    return a + b;
}
`), 0644)
	if err != nil {
		t.Fatal(err)
	}

	args := &compiler.ParsedArgs{
		Compiler:      "gcc",
		IsCompileOnly: true,
		InputFiles:    []string{srcFile},
	}

	req := &Request{
		TaskID:     "test-cache-1",
		SourceFile: srcFile,
		OutputFile: filepath.Join(tmpDir, "test.o"),
		Args:       args,
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    30 * time.Second,
	}

	ctx := context.Background()

	// First build - should be cache miss
	result1, err := svc.Build(ctx, req)
	if err != nil {
		t.Fatalf("First build failed: %v", err)
	}
	if result1.CacheHit {
		t.Error("first build should be cache miss")
	}

	// Second build with same source - should be cache hit
	req.TaskID = "test-cache-2"
	result2, err := svc.Build(ctx, req)
	if err != nil {
		t.Fatalf("Second build failed: %v", err)
	}
	if !result2.CacheHit {
		t.Error("second build should be cache hit")
	}

	// Cache hit should be faster
	if result2.Duration > result1.Duration {
		t.Log("Warning: cache hit was slower than cache miss")
	}
}

func TestService_Build_PreprocessError(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}

	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(tmpDir, "cache")
	cfg.FallbackEnabled = true

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	// Create a C file with missing include
	srcFile := filepath.Join(tmpDir, "bad.c")
	err = os.WriteFile(srcFile, []byte(`
#include "nonexistent_header.h"
int main() { return 0; }
`), 0644)
	if err != nil {
		t.Fatal(err)
	}

	args := &compiler.ParsedArgs{
		Compiler:      "gcc",
		IsCompileOnly: true,
		InputFiles:    []string{srcFile},
	}

	req := &Request{
		TaskID:     "test-bad",
		SourceFile: srcFile,
		OutputFile: filepath.Join(tmpDir, "bad.o"),
		Args:       args,
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    30 * time.Second,
	}

	ctx := context.Background()
	_, err = svc.Build(ctx, req)

	// Should fail during preprocessing
	if err == nil {
		t.Fatal("expected error for missing header")
	}
}

func TestService_Close(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	// Close should not fail
	err = svc.Close()
	if err != nil {
		t.Errorf("Close failed: %v", err)
	}

	// Close again should not panic
	err = svc.Close()
	if err != nil {
		t.Errorf("Second close failed: %v", err)
	}
}

func TestIsDistributable(t *testing.T) {
	tests := []struct {
		name     string
		args     *compiler.ParsedArgs
		expected bool
	}{
		{
			name: "compile only",
			args: &compiler.ParsedArgs{
				Compiler:      "gcc",
				IsCompileOnly: true,
				InputFiles:    []string{"test.c"},
			},
			expected: true,
		},
		{
			name: "linking",
			args: &compiler.ParsedArgs{
				Compiler:      "gcc",
				IsCompileOnly: false,
				IsLink:        true,
				InputFiles:    []string{"test.c"},
			},
			expected: false,
		},
		{
			name: "preprocess only",
			args: &compiler.ParsedArgs{
				Compiler:     "gcc",
				IsPreprocess: true,
				InputFiles:   []string{"test.c"},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsDistributable(tt.args)
			if result != tt.expected {
				t.Errorf("IsDistributable() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestGenerateCacheKey(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	args := &compiler.ParsedArgs{
		Compiler: "gcc",
		Flags:    []string{"-O2", "-Wall"},
		Defines:  []string{"DEBUG"},
	}

	req := &Request{
		Args:       args,
		TargetArch: pb.Architecture_ARCH_X86_64,
	}

	key1 := CacheKey(req.Args, req.TargetArch, "", []byte("source code 1"), nil)
	key2 := CacheKey(req.Args, req.TargetArch, "", []byte("source code 2"), nil)
	key3 := CacheKey(req.Args, req.TargetArch, "", []byte("source code 1"), nil)

	// Different source should produce different keys
	if key1 == key2 {
		t.Error("different source should produce different keys")
	}

	// Same source should produce same key
	if key1 != key3 {
		t.Error("same source should produce same key")
	}
}

func TestSetClient(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	if svc.client != nil {
		t.Error("client should be nil initially")
	}

	svc.SetClient(&client.Client{})

	if svc.client == nil {
		t.Error("client should be set")
	}
}

func TestIsRetryableError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"connection error", fmt.Errorf("connection refused"), true},
		{"timeout error", fmt.Errorf("context deadline exceeded"), true},
		{"unavailable", fmt.Errorf("service unavailable"), true},
		{"reset error", fmt.Errorf("connection reset by peer"), true},
		{"EOF error", fmt.Errorf("unexpected EOF"), true},
		{"other error", fmt.Errorf("invalid argument"), false},
		{"compilation error", fmt.Errorf("compilation failed"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isRetryableError(tt.err)
			if got != tt.want {
				t.Errorf("isRetryableError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestBuildRemoteArgs(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	tests := []struct {
		name     string
		args     *compiler.ParsedArgs
		wantArgs []string
	}{
		{
			name: "basic flags",
			args: &compiler.ParsedArgs{
				Compiler: "gcc",
				Flags:    []string{"-O2", "-Wall", "-g"},
				Standard: "c11",
			},
			wantArgs: []string{"-c", "-O2", "-Wall", "-g", "-std=c11"},
		},
		{
			name: "filters -I and -D",
			args: &compiler.ParsedArgs{
				Compiler: "gcc",
				Flags:    []string{"-O2", "-I/usr/include", "-DDEBUG", "-Wall"},
				Standard: "c++17",
			},
			wantArgs: []string{"-c", "-O2", "-Wall", "-std=c++17"},
		},
		{
			name: "no standard",
			args: &compiler.ParsedArgs{
				Compiler: "clang",
				Flags:    []string{"-O3"},
			},
			wantArgs: []string{"-c", "-O3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := svc.buildRemoteArgs(tt.args)
			if len(got) != len(tt.wantArgs) {
				t.Errorf("buildRemoteArgs() len = %d, want %d", len(got), len(tt.wantArgs))
			}
			for i, arg := range got {
				if i < len(tt.wantArgs) && arg != tt.wantArgs[i] {
					t.Errorf("buildRemoteArgs()[%d] = %q, want %q", i, arg, tt.wantArgs[i])
				}
			}
		})
	}
}

func TestBuildRemoteArgsForRaw(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	tests := []struct {
		name     string
		args     *compiler.ParsedArgs
		wantArgs []string
	}{
		{
			name: "keeps -I and -D",
			args: &compiler.ParsedArgs{
				Compiler: "gcc",
				Flags:    []string{"-O2", "-I/usr/include", "-DDEBUG", "-Wall"},
				Standard: "c11",
			},
			wantArgs: []string{"-c", "-O2", "-I/usr/include", "-DDEBUG", "-Wall", "-std=c11"},
		},
		{
			name: "all flags preserved",
			args: &compiler.ParsedArgs{
				Compiler: "clang",
				Flags:    []string{"-O3", "-Iinclude", "-DNDEBUG"},
			},
			wantArgs: []string{"-c", "-O3", "-Iinclude", "-DNDEBUG"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := svc.buildRemoteArgsForRaw(tt.args)
			if len(got) != len(tt.wantArgs) {
				t.Errorf("buildRemoteArgsForRaw() len = %d, want %d", len(got), len(tt.wantArgs))
			}
			for i, arg := range got {
				if i < len(tt.wantArgs) && arg != tt.wantArgs[i] {
					t.Errorf("buildRemoteArgsForRaw()[%d] = %q, want %q", i, arg, tt.wantArgs[i])
				}
			}
		})
	}
}

func TestService_Build_CacheHitRegeneratesDepfile(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc not available")
	}
	tests := []struct {
		name           string
		dependencyArgs func(string) []string
	}{
		{"direct", func(string) []string { return []string{"-MD"} }},
		{"wp md", func(depfile string) []string { return []string{"-Wp,-MD," + depfile} }},
		{"wp mmd", func(depfile string) []string { return []string{"-Wp,-MMD," + depfile} }},
		{"xpreprocessor", func(depfile string) []string {
			return []string{"-Xpreprocessor", "-MD", "-Xpreprocessor", "-MF", "-Xpreprocessor", depfile}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "cached.c")
			object := filepath.Join(dir, "cached.o")
			depfile := filepath.Join(dir, "cached.d")
			if err := os.WriteFile(source, []byte("int cached(void) { return 1; }\n"), 0644); err != nil {
				t.Fatal(err)
			}
			cfg := DefaultConfig()
			cfg.CacheDir = filepath.Join(dir, "cache")
			svc, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			if svc.cache == nil {
				t.Skip("cache unavailable")
			}
			command := append([]string{"gcc", "-c"}, tt.dependencyArgs(depfile)...)
			command = append(command, "-o", object, source)
			args := compiler.Parse(command)
			req := &Request{TaskID: "dep-cache-1", SourceFile: source, OutputFile: object, Args: args, TargetArch: pb.Architecture_ARCH_X86_64, Timeout: 30 * time.Second}
			first, err := svc.Build(context.Background(), req)
			if err != nil {
				t.Fatalf("first build failed: %v", err)
			}
			if first.ExitCode != 0 {
				t.Fatalf("first build exited with %d: %s", first.ExitCode, first.Stderr)
			}
			if err := os.Remove(depfile); err != nil {
				t.Fatalf("first build did not create depfile: %v", err)
			}
			req.TaskID = "dep-cache-2"
			result, err := svc.Build(context.Background(), req)
			if err != nil {
				t.Fatalf("cached build failed: %v", err)
			}
			if !result.CacheHit {
				t.Error("second build should use cache")
			}
			if _, err := os.Stat(depfile); err != nil {
				t.Errorf("cached build did not regenerate depfile: %v", err)
			}
		})
	}
}

func TestBuildRemoteArgs_CMakeDependenciesStayLocal(t *testing.T) {
	parsed := compiler.Parse([]string{"g++", "-I/src/x", "-isystem", "/usr/include/y", "-O2", "-std=c++17", "-MD", "-MT", "obj/file.cc.o", "-MF", "obj/file.cc.o.d", "-c", "file.cc", "-o", "obj/file.cc.o"})
	svc := &Service{}
	want := []string{"-c", "-O2", "-x", "c++-cpp-output", "-std=c++17"}
	got := svc.buildRemoteArgs(parsed)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("remote args = %v, want %v", got, want)
	}
	for _, arg := range svc.buildRemoteArgsForRaw(parsed) {
		if arg == "-MD" || arg == "-MMD" || arg == "-MF" || arg == "-MT" || arg == "-MQ" || arg == "-MP" {
			t.Errorf("raw remote args contain dependency flag %q", arg)
		}
	}
}

func TestBuildRemoteArgs_CPythonRegression(t *testing.T) {
	parsed := compiler.Parse([]string{"gcc", "-c", "-o", "build/python.o", "-IInclude", "-DPy_BUILD_CORE", "-std=c11", "-O3", "-march=x86-64", "-x", "c", "Python/python.c"})
	want := []string{"-c", "-O3", "-march=x86-64", "-x", "cpp-output", "-std=c11"}
	if got := (&Service{}).buildRemoteArgs(parsed); !reflect.DeepEqual(got, want) {
		t.Errorf("remote args = %v, want %v", got, want)
	}
}

func TestGetClientOS(t *testing.T) {
	os := getClientOS()
	if os == "" {
		t.Error("getClientOS should not return empty string")
	}
	if os != "darwin" && os != "linux" && os != "windows" {
		t.Logf("getClientOS returned: %s (expected darwin/linux/windows)", os)
	}
}

func TestGetClientArch(t *testing.T) {
	arch := getClientArch()
	validArchs := []pb.Architecture{
		pb.Architecture_ARCH_X86_64,
		pb.Architecture_ARCH_ARM64,
		pb.Architecture_ARCH_ARMV7,
		pb.Architecture_ARCH_UNSPECIFIED,
	}
	valid := false
	for _, a := range validArchs {
		if arch == a {
			valid = true
			break
		}
	}
	if !valid {
		t.Errorf("getClientArch returned unexpected value: %v", arch)
	}
}

func TestCollectIncludeFiles(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	includeDir := filepath.Join(tmpDir, "include")
	if err := os.MkdirAll(includeDir, 0755); err != nil {
		t.Fatal(err)
	}

	header1 := filepath.Join(includeDir, "test.h")
	if err := os.WriteFile(header1, []byte("#define TEST 1\n"), 0644); err != nil {
		t.Fatal(err)
	}

	header2 := filepath.Join(includeDir, "utils.hpp")
	if err := os.WriteFile(header2, []byte("void util();\n"), 0644); err != nil {
		t.Fatal(err)
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if chdirErr := os.Chdir(wd); chdirErr != nil {
			t.Fatalf("failed to restore working directory: %v", chdirErr)
		}
	}()

	tests := []struct {
		name      string
		args      *compiler.ParsedArgs
		wantFiles int
	}{
		{
			name: "collects local includes",
			args: &compiler.ParsedArgs{
				Flags: []string{"-Iinclude", "-O2"},
			},
			wantFiles: 2,
		},
		{
			name: "skips system includes",
			args: &compiler.ParsedArgs{
				Flags: []string{"-I/usr/include", "-O2"},
			},
			wantFiles: 0,
		},
		{
			name: "no include flags",
			args: &compiler.ParsedArgs{
				Flags: []string{"-O2", "-Wall"},
			},
			wantFiles: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files, err := CollectIncludeFiles(tt.args)
			if err != nil {
				t.Fatalf("CollectIncludeFiles failed: %v", err)
			}
			if len(files) != tt.wantFiles {
				t.Errorf("CollectIncludeFiles() collected %d files, want %d", len(files), tt.wantFiles)
			}
		})
	}
}

func TestCacheKey_SourceAndPreprocessingOrder(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	args := &compiler.ParsedArgs{
		Compiler: "gcc",
		Flags:    []string{"-O2"},
		Defines:  []string{"DEBUG"},
	}

	req := &Request{
		Args:       args,
		TargetArch: pb.Architecture_ARCH_X86_64,
	}

	key1 := CacheKey(req.Args, req.TargetArch, "", []byte("int main() { return 0; }"), nil)
	key2 := CacheKey(req.Args, req.TargetArch, "", []byte("int main() { return 1; }"), nil)

	if key1 == key2 {
		t.Error("different source should produce different cache keys")
	}

	if key1 == "" {
		t.Error("cache key should not be empty")
	}

	first := compiler.Parse([]string{"gcc", "-c", "-D", "FOO", "-U", "FOO", "source.c"})
	second := compiler.Parse([]string{"gcc", "-c", "-U", "FOO", "-D", "FOO", "source.c"})
	req.Args = first
	firstKey := CacheKey(req.Args, req.TargetArch, "", []byte("int result;"), nil)
	req.Args = second
	if firstKey == CacheKey(req.Args, req.TargetArch, "", []byte("int result;"), nil) {
		t.Error("different preprocessing order must produce different cache keys")
	}
}

func TestService_VerboseMode(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir
	cfg.Verbose = true

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	if !svc.verbose {
		t.Error("verbose mode should be enabled")
	}

	cfg.Verbose = false
	svc2, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc2.Close()

	if svc2.verbose {
		t.Error("verbose mode should be disabled")
	}
}

func TestService_MaxRetries(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir
	cfg.MaxRetries = 5
	cfg.RetryDelay = 50 * time.Millisecond

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	if svc.maxRetries != 5 {
		t.Errorf("maxRetries = %d, want 5", svc.maxRetries)
	}

	if svc.retryDelay != 50*time.Millisecond {
		t.Errorf("retryDelay = %v, want 50ms", svc.retryDelay)
	}
}

func TestService_Build_ReadSourceError(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	req := &Request{
		TaskID:     "test",
		SourceFile: filepath.Join(tmpDir, "nonexistent.c"),
		OutputFile: filepath.Join(tmpDir, "test.o"),
		Args: &compiler.ParsedArgs{
			Compiler:      "gcc",
			IsCompileOnly: true,
		},
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    5 * time.Second,
	}

	ctx := context.Background()
	_, err = svc.Build(ctx, req)

	if err == nil {
		t.Error("expected error for nonexistent source file")
	}
}

func TestService_Build_FallbackDisabled(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir
	cfg.FallbackEnabled = false

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	srcFile := filepath.Join(tmpDir, "test.c")
	err = os.WriteFile(srcFile, []byte("int main() { return 0; }"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	req := &Request{
		TaskID:     "test",
		SourceFile: srcFile,
		OutputFile: filepath.Join(tmpDir, "test.o"),
		Args: &compiler.ParsedArgs{
			Compiler:      "gcc",
			IsCompileOnly: true,
			InputFiles:    []string{srcFile},
		},
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    5 * time.Second,
	}

	ctx := context.Background()
	_, err = svc.Build(ctx, req)

	if err == nil {
		t.Error("expected error when fallback is disabled and no coordinator")
	}
}

func TestCompileRemotePreprocessed_RetryableError(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	grpcClient, err := client.New(client.Config{
		Address:  "localhost:1",
		Insecure: true,
		Timeout:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("client.New failed: %v", err)
	}
	defer grpcClient.Close()

	svc.SetClient(grpcClient)
	svc.maxRetries = 1
	svc.retryDelay = time.Millisecond

	req := &Request{
		TaskID:     "remote-preprocessed-error",
		SourceFile: "main.c",
		Args: &compiler.ParsedArgs{
			Compiler: "gcc",
			Flags:    []string{"-O2", "-Iinclude", "-DDEBUG"},
			Standard: "c11",
		},
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    20 * time.Millisecond,
	}

	_, err = svc.compileRemotePreprocessed(context.Background(), req, []byte("int main(void){return 0;}"))
	if err == nil {
		t.Fatal("expected remote preprocessed compilation to fail")
	}
	if !strings.Contains(err.Error(), "remote compilation failed after 1 attempts") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCompileRemoteRaw_RetryableError(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = tmpDir

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	grpcClient, err := client.New(client.Config{
		Address:  "localhost:1",
		Insecure: true,
		Timeout:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("client.New failed: %v", err)
	}
	defer grpcClient.Close()

	svc.SetClient(grpcClient)
	svc.maxRetries = 1
	svc.retryDelay = time.Millisecond

	req := &Request{
		TaskID:     "remote-raw-error",
		SourceFile: "main.c",
		Args: &compiler.ParsedArgs{
			Compiler: "gcc",
			Flags:    []string{"-O2", "-Iinclude", "-DDEBUG"},
			Standard: "c11",
		},
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    20 * time.Millisecond,
	}

	_, err = svc.compileRemoteRaw(context.Background(), req, []byte("int main(void){return 0;}"), map[string][]byte{"header.h": []byte("#define X 1")})
	if err == nil {
		t.Fatal("expected remote raw compilation to fail")
	}
	if !strings.Contains(err.Error(), "remote compilation failed after 1 attempts") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestService_Build_RemoteFailureFallsBack(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}

	if _, err := os.Stat("/usr/bin/gcc"); os.IsNotExist(err) {
		if _, err := os.Stat("/usr/local/bin/gcc"); os.IsNotExist(err) {
			t.Skip("gcc not available")
		}
	}

	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(tmpDir, "cache")
	cfg.FallbackEnabled = true

	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer svc.Close()

	grpcClient, err := client.New(client.Config{
		Address:  "localhost:1",
		Insecure: true,
		Timeout:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("client.New failed: %v", err)
	}
	defer grpcClient.Close()
	svc.SetClient(grpcClient)
	svc.maxRetries = 1
	svc.retryDelay = time.Millisecond

	srcFile := filepath.Join(tmpDir, "remote-fallback.c")
	err = os.WriteFile(srcFile, []byte("int main(void) { return 0; }"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	req := &Request{
		TaskID:     "remote-fallback",
		SourceFile: srcFile,
		OutputFile: filepath.Join(tmpDir, "remote-fallback.o"),
		Args: &compiler.ParsedArgs{
			Compiler:      "gcc",
			IsCompileOnly: true,
			InputFiles:    []string{srcFile},
		},
		TargetArch: pb.Architecture_ARCH_X86_64,
		Timeout:    30 * time.Second,
	}

	result, err := svc.Build(context.Background(), req)
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	if !result.Fallback {
		t.Fatal("expected fallback result")
	}
	if !strings.Contains(result.FallbackReason, "remote error") {
		t.Fatalf("unexpected fallback reason: %q", result.FallbackReason)
	}
	if result.ExitCode != 0 {
		t.Fatalf("unexpected exit code %d: %s", result.ExitCode, result.Stderr)
	}
}

func TestRemoteCompileRequests_CarryBuildID(t *testing.T) {
	svc := &Service{}
	req := &Request{
		TaskID:     "task-1",
		BuildID:    "build-abc",
		SourceFile: "src/main.c",
		Args:       &compiler.ParsedArgs{Compiler: "gcc", Flags: []string{"-O2"}},
		TargetArch: pb.Architecture_ARCH_ARM64,
		Timeout:    time.Minute,
	}

	tests := []struct {
		name string
		got  *pb.CompileRequest
	}{
		{"preprocessed", svc.newPreprocessedRequest(req, []byte("int x;"))},
		{"raw", svc.newRawRequest(req, []byte("int x;"), nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got.GetBuildId() != "build-abc" {
				t.Errorf("BuildId = %q, want %q", tt.got.GetBuildId(), "build-abc")
			}
			if tt.got.GetTaskId() != "task-1" {
				t.Errorf("TaskId = %q, want %q", tt.got.GetTaskId(), "task-1")
			}
			if tt.got.GetSourceFilename() != "main.c" {
				t.Errorf("SourceFilename = %q, want %q", tt.got.GetSourceFilename(), "main.c")
			}
		})
	}
}

func TestCacheKey_DistinguishesInputs(t *testing.T) {
	args := &compiler.ParsedArgs{Compiler: "gcc", Flags: []string{"-O2"}, Defines: []string{"A=1"}}
	src := []byte("int f(void){return 1;}")
	const gcc13 = "gnu 13.2.0 x86_64-linux-gnu"
	key := func(a *compiler.ParsedArgs, arch pb.Architecture, id string, unit []byte, inc map[string][]byte) string {
		return CacheKey(a, arch, id, unit, inc)
	}

	base := key(args, pb.Architecture_ARCH_X86_64, gcc13, src, nil)
	if base == "" {
		t.Fatal("empty cache key")
	}
	if again := key(args, pb.Architecture_ARCH_X86_64, gcc13, src, nil); again != base {
		t.Fatalf("key not deterministic: %q != %q", base, again)
	}

	// Any of these hitting the base key would silently deliver a wrong object.
	flags := &compiler.ParsedArgs{Compiler: "gcc", Flags: []string{"-O0"}, Defines: []string{"A=1"}}
	for name, k := range map[string]string{
		"target arch":      key(args, pb.Architecture_ARCH_ARM64, gcc13, src, nil),
		"translation unit": key(args, pb.Architecture_ARCH_X86_64, gcc13, []byte("int f(void){return 2;}"), nil),
		"flags":            key(flags, pb.Architecture_ARCH_X86_64, gcc13, src, nil),
		"compiler version": key(args, pb.Architecture_ARCH_X86_64, "gnu 14.1.0 x86_64-linux-gnu", src, nil),
		"include files":    key(args, pb.Architecture_ARCH_X86_64, gcc13, src, map[string][]byte{"inc/v.h": []byte("#define V 1")}),
	} {
		if k == base {
			t.Errorf("cache key must differ by %s", name)
		}
	}

	// Raw cross-arch compiles key the project headers by path and content.
	incA := map[string][]byte{"inc/v.h": []byte("#define V 1"), "inc/w.h": []byte("int w;")}
	incB := map[string][]byte{"inc/w.h": []byte("int w;"), "inc/v.h": []byte("#define V 2")}
	incMoved := map[string][]byte{"inc/x.h": []byte("#define V 1"), "inc/w.h": []byte("int w;")}
	a := key(args, pb.Architecture_ARCH_ARM64, "", src, incA)
	if a == key(args, pb.Architecture_ARCH_ARM64, "", src, incB) {
		t.Error("cache key must differ when an include file's content changes")
	}
	if a == key(args, pb.Architecture_ARCH_ARM64, "", src, incMoved) {
		t.Error("cache key must differ when an include file is renamed")
	}
}

// TestBuild_RawCrossArchSkipsPreprocess: a cross-arch request must ship raw
// source (the worker preprocesses with its own arch-correct headers), never
// a locally preprocessed .i.
func TestBuild_RawCrossArchSkipsPreprocess(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	capture := &captureCompileServer{requests: make(chan *pb.CompileRequest, 2)}
	grpcServer := grpc.NewServer()
	pb.RegisterBuildServiceServer(grpcServer, capture)
	go func() { _ = grpcServer.Serve(listener) }()
	defer grpcServer.Stop()
	grpcClient, err := client.New(client.Config{Address: listener.Addr().String(), Insecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer grpcClient.Close()

	source := filepath.Join(t.TempDir(), "hello.c")
	if err := os.WriteFile(source, []byte("int main(void){ return 0; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := &Service{client: grpcClient, maxRetries: 1}
	req := &Request{
		TaskID:       "task",
		SourceFile:   source,
		Args:         &compiler.ParsedArgs{Compiler: "gcc"},
		TargetArch:   pb.Architecture_ARCH_ARM64,
		RawCrossArch: true,
		Timeout:      time.Second,
	}
	if _, err := svc.Build(context.Background(), req); err != nil {
		t.Fatalf("Build: %v", err)
	}
	got := <-capture.requests
	if len(got.RawSource) == 0 {
		t.Fatal("expected RawSource for a cross-arch request")
	}
	if len(got.PreprocessedSource) != 0 {
		t.Fatalf("cross-arch request carried %d bytes of preprocessed source", len(got.PreprocessedSource))
	}
	if got.TargetArch != pb.Architecture_ARCH_ARM64 {
		t.Fatalf("TargetArch = %v, want ARM64", got.TargetArch)
	}
}
