package giveback

import (
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestReasonOf(t *testing.T) {
	stalled := New(ReasonStalled, "no output for 5m")
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "with detail", err: stalled, want: ReasonStalled},
		{name: "owner busy", err: New(ReasonOwnerBusy, "foreign CPU 92%"), want: ReasonOwnerBusy},
		// A direct build's client relays only code and message.
		{name: "relayed message", err: status.Error(codes.Unavailable, status.Convert(stalled).Message()), want: ReasonStalled},
		{name: "plain unavailable", err: status.Error(codes.Unavailable, "connection refused"), want: ""},
		{name: "other code", err: status.Error(codes.Internal, "[BUILD_STALLED] x"), want: ""},
		{name: "not a status", err: errors.New("[BUILD_STALLED]"), want: ""},
		{name: "nil", err: nil, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ReasonOf(tt.err); got != tt.want {
				t.Errorf("ReasonOf = %q, want %q", got, tt.want)
			}
		})
	}
	if status.Code(stalled) != codes.Unavailable {
		t.Fatalf("code = %v, want Unavailable so build failover re-runs it", status.Code(stalled))
	}
}
