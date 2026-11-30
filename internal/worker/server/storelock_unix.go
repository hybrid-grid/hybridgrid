//go:build !windows

package server

import (
	"os"

	"golang.org/x/sys/unix"
)

// lockStore takes an exclusive lock on the project store, so two workers
// on one machine never share it: each keeps its own index and clears its
// build directories at start. The lock is released when the process exits.
func lockStore(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- inside the configured store directory
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
