//go:build !windows

package proctree

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startWithGrandchild starts sh, which backgrounds a long sleep (a
// grandchild of the test) and prints its PID before waiting on it.
func startWithGrandchild(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("read grandchild pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", line, err)
	}
	return pid
}

func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// waitGone polls until pid no longer exists (an orphan is reaped by init
// shortly after it dies).
func waitGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

const grandchildScript = "sleep 30 & echo $!; wait"

func TestCommandContext_CancelKillsGrandchildren(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := CommandContext(ctx, "sh", "-c", grandchildScript)
	pid := startWithGrandchild(t, cmd)
	if !alive(pid) {
		t.Fatalf("grandchild %d not running before cancel", pid)
	}

	cancel()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Wait returned nil after cancel, want an error")
		}
	case <-time.After(waitDelay + 5*time.Second):
		t.Fatal("Wait did not return after cancel")
	}

	if !waitGone(pid, 3*time.Second) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("grandchild %d still running after cancel", pid)
	}
}

// TestPlainCommandContext_LeaksGrandchildren documents the behaviour
// CommandContext exists to fix: the standard one kills only the direct
// child.
func TestPlainCommandContext_LeaksGrandchildren(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", grandchildScript)
	cmd.WaitDelay = 100 * time.Millisecond // the leaked sleep holds stdout open
	pid := startWithGrandchild(t, cmd)
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()

	cancel()
	_ = cmd.Wait()
	if waitGone(pid, 500*time.Millisecond) {
		t.Skip("platform killed the grandchild anyway")
	}
}

func TestCommandContext_RunsToCompletion(t *testing.T) {
	out, err := CommandContext(context.Background(), "sh", "-c", "echo ok").Output()
	if err != nil {
		t.Fatalf("Output: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "ok" {
		t.Errorf("output = %q, want %q", got, "ok")
	}
}

func TestCommandContext_ExitCodePreserved(t *testing.T) {
	err := CommandContext(context.Background(), "sh", "-c", "exit 3").Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("err = %v, want *exec.ExitError", err)
	}
	if exitErr.ExitCode() != 3 {
		t.Errorf("exit code = %d, want 3", exitErr.ExitCode())
	}
}

func TestCommandContext_DeadlineKillsTree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	cmd := CommandContext(ctx, "sh", "-c", grandchildScript)
	pid := startWithGrandchild(t, cmd)
	start := time.Now()
	if err := cmd.Wait(); err == nil {
		t.Error("Wait returned nil after deadline, want an error")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("Wait took %v after a 300ms deadline", elapsed)
	}
	if !waitGone(pid, 3*time.Second) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("grandchild %d still running after deadline", pid)
	}
}
