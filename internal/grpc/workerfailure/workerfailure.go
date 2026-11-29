// Package workerfailure lets the coordinator tell a client that a compile
// failed because of the worker fleet (every worker tried was unreachable or
// broken), not because of the source code, and lets the client recognise it.
//
// The signal is a gRPC Unavailable status carrying an ErrorInfo detail, so it
// needs no proto change and degrades gracefully: a client that does not know
// about it just sees an ordinary Unavailable error, which already makes it
// fall back to local compilation.
package workerfailure

import (
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// Domain scopes Reason to this project.
	Domain = "hybridgrid.dev"
	// Reason marks a request that could not be compiled on any worker for
	// infrastructure reasons.
	Reason = "WORKER_FAILURE"
)

// New returns the Unavailable error for a compile that failed on the worker
// side. msg describes the last failure.
func New(msg string) error {
	st := status.New(codes.Unavailable, msg)
	withInfo, err := st.WithDetails(&errdetails.ErrorInfo{Reason: Reason, Domain: Domain})
	if err != nil {
		return st.Err()
	}
	return withInfo.Err()
}

// Is reports whether err is (or wraps) a worker-failure error created by New.
func Is(err error) bool {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.Unavailable {
		return false
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.Reason == Reason && info.Domain == Domain {
			return true
		}
	}
	return false
}
