package server

import (
	"time"
)

// Hedged direct compiles (Dean & Barroso, "The Tail at Scale", CACM 2013):
// each assignment tells the client how long to wait for the worker before
// it may also compile locally, keeping whichever result comes first. Only
// a small share of compiles run that long, so the extra work is small,
// while a compile stuck on a slow or overloaded worker no longer waits for
// its timeout. The client bounds how many local hedges run at once.
//
// The wait is hedgeFactor × p90 of comparable compiles (same size bucket,
// from the slow-worker tracker) plus hedgeSlack for the upload, queueing
// and download that the worker's compile time leaves out. An assignment to
// a worker already known to be slow (chosen because nobody else could take
// the task) hedges after hedgeSlack alone. Without a trusted reference
// there is no hedging.

const (
	defaultHedgeFactor = 3
	hedgeSlack         = 2 * time.Second
)

// hedgeAfter is the hedging delay for st's next assignment; 0 disables.
func (s *Server) hedgeAfter(st *compileRun) time.Duration {
	if s.config.HedgeFactor <= 0 || s.slowness == nil || st.worker == nil {
		return 0
	}
	if s.slowness.IsSlow(st.worker.ID) {
		return hedgeSlack
	}
	_, p90, ok := s.slowness.Expected(slowClassCompile, st.sizes.total())
	if !ok {
		return 0
	}
	return time.Duration(s.config.HedgeFactor*float64(p90)) + hedgeSlack
}
