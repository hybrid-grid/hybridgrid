package workerfailure

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestNewAndIs(t *testing.T) {
	err := New("all workers failed")
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("code = %v, want Unavailable", status.Code(err))
	}
	if !Is(err) {
		t.Fatal("Is(New(...)) = false")
	}
	if !Is(fmt.Errorf("wrapped: %w", err)) {
		t.Error("Is does not see through wrapping")
	}
}

func TestIs_RejectsOtherErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"plain", errors.New("boom")},
		{"plain unavailable", status.Error(codes.Unavailable, "coordinator down")},
		{"other code", status.Error(codes.Internal, "x")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if Is(tt.err) {
				t.Errorf("Is(%v) = true, want false", tt.err)
			}
		})
	}
}
