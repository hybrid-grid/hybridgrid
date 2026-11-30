//go:build linux

package cas

import (
	"os"

	"golang.org/x/sys/unix"
)

// cloneFile makes dest a copy-on-write clone of src (btrfs, XFS with
// reflink); other file systems fail and the caller copies instead.
func cloneFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- dest is inside a build directory the worker created
	if err != nil {
		return err
	}
	if err := unix.IoctlFileClone(int(out.Fd()), int(in.Fd())); err != nil {
		out.Close()
		_ = os.Remove(dest)
		return err
	}
	return out.Close()
}
