// Package giveback lets a worker hand a build back to the coordinator, to
// be re-run elsewhere, and say why: the build stalled, or the machine's
// owner needs it.
//
// The error is Unavailable, which the coordinator's build failover already
// treats as the worker's failure, so an older coordinator re-runs the build
// too. The reason travels twice: as an ErrorInfo detail, and as a
// "[REASON]" tag in the message, because a direct build's client relays
// only the code and message of the worker's error.
package giveback

import (
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// Domain scopes the reasons to this project.
	Domain = "hybridgrid.dev"
	// ReasonStalled: the build made no progress (no output, no CPU) for too
	// long.
	ReasonStalled = "BUILD_STALLED"
	// ReasonOwnerBusy: the machine's owner needs it back.
	ReasonOwnerBusy = "OWNER_BUSY"
)

// New returns the error a worker answers with when it gives a build back.
func New(reason, msg string) error {
	st := status.New(codes.Unavailable, "["+reason+"] "+msg)
	withInfo, err := st.WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: Domain})
	if err != nil {
		return st.Err()
	}
	return withInfo.Err()
}

// ReasonOf returns why err gave a build back, or "" when it did not.
func ReasonOf(err error) string {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.Unavailable {
		return ""
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.Domain == Domain {
			if r := info.Reason; r == ReasonStalled || r == ReasonOwnerBusy {
				return r
			}
		}
	}
	for _, r := range []string{ReasonStalled, ReasonOwnerBusy} {
		if strings.Contains(st.Message(), "["+r+"]") {
			return r
		}
	}
	return ""
}
