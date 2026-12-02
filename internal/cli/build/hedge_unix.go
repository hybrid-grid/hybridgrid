//go:build !windows

package build

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// acquireHedgeSlot takes the first free of n slot locks in dir. The lock
// goes with the process, so a crashed hgbuild never leaks a slot.
func acquireHedgeSlot(dir string, n int) (release func(), ok bool) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false
	}
	for i := 0; i < n; i++ {
		f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("slot-%d", i)), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			continue
		}
		return func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		}, true
	}
	return nil, false
}
