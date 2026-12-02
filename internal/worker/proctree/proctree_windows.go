//go:build windows

package proctree

import (
	"os/exec"
	"strconv"
)

// setGroup is a no-op on Windows: killTree finds descendants by parent PID.
func setGroup(*exec.Cmd) {}

// killTree ends the command and its descendants with taskkill /T, which
// walks the tree by parent PID. A descendant whose parent already exited is
// out of its reach; a Job Object would cover that case. If taskkill itself
// fails, the command's own process is still killed.
func killTree(cmd *exec.Cmd) error {
	pid := strconv.Itoa(cmd.Process.Pid)
	if err := exec.Command("taskkill", "/T", "/F", "/PID", pid).Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
