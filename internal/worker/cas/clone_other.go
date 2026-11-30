//go:build !darwin && !linux

package cas

import "errors"

func cloneFile(src, dest string) error {
	return errors.ErrUnsupported
}
