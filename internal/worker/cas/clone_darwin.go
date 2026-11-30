//go:build darwin

package cas

import "golang.org/x/sys/unix"

// cloneFile makes dest a copy-on-write clone of src (APFS).
func cloneFile(src, dest string) error {
	return unix.Clonefile(src, dest, unix.CLONE_NOFOLLOW)
}
