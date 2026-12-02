//go:build windows

package build

// acquireHedgeSlot never grants a slot on Windows yet: local hedging is
// off there until it has a cross-process lock (LockFileEx).
func acquireHedgeSlot(string, int) (release func(), ok bool) {
	return nil, false
}
