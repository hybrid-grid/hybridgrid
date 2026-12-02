//go:build !windows

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

// fakeFlutterBuild puts a flutter stub on PATH whose `pub get` succeeds and
// whose `build` runs buildScript.
func fakeFlutterBuild(t *testing.T, buildScript string) {
	t.Helper()
	binDir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = \"build\" ]; then\n" + buildScript + "\nfi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "flutter"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func stallRequest(t *testing.T, watch progress.Config) *Request {
	return &Request{
		TaskID:         "flutter-stall",
		BuildType:      pb.BuildType_BUILD_TYPE_FLUTTER,
		TargetPlatform: pb.TargetPlatform_PLATFORM_ANDROID,
		SourceArchive:  writeTarArchive(t, map[string]string{"pubspec.yaml": "name: demo"}),
		FlutterConfig:  &pb.FlutterConfig{BuildMode: "release"},
		Progress:       watch,
	}
}

func TestFlutterExecutor_GivesBackAStalledBuild(t *testing.T) {
	// Record the build's child PID without writing anything to its output.
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	t.Setenv("HG_TEST_CHILD_PID", pidFile)
	fakeFlutterBuild(t, `sleep 60 &
printf '%s\n' "$!" > "$HG_TEST_CHILD_PID"
wait`)
	watch := progress.Config{StallAfter: time.Second, Interval: 50 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	start := time.Now()
	_, err := NewFlutterExecutor().Execute(ctx, stallRequest(t, watch))
	if !errors.Is(err, progress.ErrStalled) || !errors.Is(err, progress.ErrGiveBack) {
		t.Fatalf("Execute error = %v, want a stalled give-back", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("stalled build took %v to be given back", elapsed)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("failed to read child PID: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid child PID %q: %v", data, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child %d survived the build give-back", pid)
}

func TestFlutterExecutor_SlowButTalkativeBuildIsNotStopped(t *testing.T) {
	// Slow but progressing: prints a Gradle task line every 100ms.
	fakeFlutterBuild(t, `for i in 1 2 3 4 5 6 7 8 9 10; do echo "> Task :app:step$i"; sleep 0.1; done
mkdir -p build/app/outputs/flutter-apk
printf 'fake apk' > build/app/outputs/flutter-apk/app-release.apk`)
	watch := progress.Config{StallAfter: time.Second, Interval: 50 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	result, err := NewFlutterExecutor().Execute(ctx, stallRequest(t, watch))
	if err != nil {
		t.Fatalf("Execute error = %v, want the build to finish", err)
	}
	if !result.Success {
		t.Fatalf("build failed: %s", result.Stderr)
	}
}
