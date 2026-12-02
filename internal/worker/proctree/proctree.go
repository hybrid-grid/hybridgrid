// Package proctree starts worker subprocesses so that cancelling one ends
// everything it started, not only the process the worker spawned.
//
// exec.CommandContext kills a single PID when its context is done. A
// compiler driver (gcc, clang, cl) does the work in children it spawns
// (cc1plus, as, ld), and flutter and Unity run Gradle, JVMs and IL2CPP
// below them; killing only the driver leaves those running to completion
// on a machine the coordinator has already given up on. CommandContext
// here kills the whole tree instead.
package proctree

import (
	"context"
	"os/exec"
	"time"
)

// waitDelay bounds how long Wait keeps reading output after the context is
// done or the process exited, so a descendant that escaped the kill and
// still holds stdout/stderr open cannot block the worker forever.
const waitDelay = 5 * time.Second

// CommandContext is exec.CommandContext, except that when ctx is done the
// process and every descendant it started are killed.
func CommandContext(ctx context.Context, name string, arg ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, arg...)
	setGroup(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = waitDelay
	return cmd
}
