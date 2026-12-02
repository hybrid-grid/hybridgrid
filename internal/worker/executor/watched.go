package executor

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

// runCmdWatched runs cmd under a progress watch (internal/worker/progress).
// cmd must have been built on ctx, and stop must cancel ctx: the watch
// calls it when the build stalls or must be given back, and the returned
// error is then that reason (wrapping progress.ErrGiveBack). logFiles are
// files the build writes its log to; their growth counts as progress.
func runCmdWatched(ctx context.Context, stop context.CancelCauseFunc, cmd *exec.Cmd, cfg progress.Config, logFiles ...string) error {
	if !cfg.Enabled() {
		return cmd.Run()
	}
	w := progress.New(cfg)
	if cmd.Stdout != nil {
		cmd.Stdout = w.Output(cmd.Stdout)
	}
	if cmd.Stderr != nil {
		cmd.Stderr = w.Output(cmd.Stderr)
	}
	for _, f := range logFiles {
		w.File(f)
	}
	if cmd.WaitDelay == 0 {
		// A descendant that outlives the stopped build must not hold Wait
		// open through an inherited stdout/stderr pipe.
		cmd.WaitDelay = 5 * time.Second
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	watchCtx, endWatch := context.WithCancel(ctx)
	defer endWatch()
	go w.Run(watchCtx, cmd.Process.Pid, stop)
	err := cmd.Wait()
	if cause := context.Cause(ctx); errors.Is(cause, progress.ErrGiveBack) {
		return cause
	}
	return err
}
