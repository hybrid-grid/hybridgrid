package lease

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSignVerify(t *testing.T) {
	key := []byte("cluster-token")
	now := time.Unix(1_800_000_000, 0)
	l := Sign(key, "task.1", "worker-a.lan", now.Add(time.Minute))

	if err := Verify(key, l, "task.1", "worker-a.lan", now); err != nil {
		t.Fatalf("valid lease rejected: %v", err)
	}

	tests := []struct {
		name   string
		key    []byte
		lease  string
		task   string
		worker string
		now    time.Time
		want   error
	}{
		{"missing", key, "", "task.1", "worker-a.lan", now, ErrMissing},
		{"other key", []byte("guess"), l, "task.1", "worker-a.lan", now, ErrInvalid},
		{"tampered expiry", key, strings.Replace(l, ".18000000", ".19000000", 1), "task.1", "worker-a.lan", now, ErrInvalid},
		{"garbage", key, "not-a-lease", "task.1", "worker-a.lan", now, ErrInvalid},
		{"other task", key, l, "task.2", "worker-a.lan", now, ErrMismatch},
		{"other worker", key, l, "task.1", "worker-b", now, ErrMismatch},
		{"expired", key, l, "task.1", "worker-a.lan", now.Add(2 * time.Minute), ErrExpired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Verify(tt.key, tt.lease, tt.task, tt.worker, tt.now); !errors.Is(err, tt.want) {
				t.Fatalf("Verify = %v, want %v", err, tt.want)
			}
		})
	}
}
