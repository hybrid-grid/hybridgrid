//go:build !windows

package cache

func isSharingViolation(error) bool { return false }
