package server

import (
	"context"
	"sync"
	"testing"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
)

// outcomeRecorder is a learning scheduler (least-loaded selection) that
// remembers every RecordOutcome it receives.
type outcomeRecorder struct {
	*scheduler.LeastLoadedScheduler
	mu       sync.Mutex
	outcomes []recordedOutcome
}

type recordedOutcome struct {
	worker  string
	success bool
}

func (r *outcomeRecorder) SelectWithDispatchInfo(bt pb.BuildType, arch pb.Architecture, os string, _ scheduler.TaskContext) (*registry.WorkerInfo, scheduler.DispatchInfo, error) {
	w, err := r.Select(bt, arch, os)
	return w, scheduler.DispatchInfo{}, err
}

func (r *outcomeRecorder) RecordOutcome(workerID string, _ float64, success bool, _ scheduler.TaskContext) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outcomes = append(r.outcomes, recordedOutcome{workerID, success})
}

func (r *outcomeRecorder) snapshot() []recordedOutcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedOutcome(nil), r.outcomes...)
}

// Each attempt reports exactly one scheduler outcome, like failover does:
// the failed first attempt before the re-dispatch, the retry when the request
// completes — and in the both-fail case the first worker's response is the
// one returned without recording anything extra.
func TestCompile_RetryRecordsOneSchedulerOutcomePerAttempt(t *testing.T) {
	tests := []struct {
		name   string
		second func(t *testing.T) *failoverWorker
		want   []recordedOutcome
	}{
		{
			name:   "second worker succeeds",
			second: func(t *testing.T) *failoverWorker { return startFailoverWorker(t, nil) },
			want:   []recordedOutcome{{"worker-a", false}, {"worker-b", true}},
		},
		{
			name:   "both fail",
			second: func(t *testing.T) *failoverWorker { return failingWorker(t, "b") },
			want:   []recordedOutcome{{"worker-a", false}, {"worker-b", false}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, client, _ := failoverServer(t)
			rec := &outcomeRecorder{LeastLoadedScheduler: scheduler.NewLeastLoadedScheduler(s.schedulerView)}
			s.scheduler = rec

			a := failingWorker(t, "a")
			b := tt.second(t)
			registerWorker(t, s, "worker-a", a.addr, 8)
			registerWorker(t, s, "worker-b", b.addr, 8)
			preferIdle(t, s, "worker-b")

			if _, err := client.Compile(context.Background(), compileRequest("task-reward")); err != nil {
				t.Fatalf("Compile: %v", err)
			}
			got := rec.snapshot()
			if len(got) != len(tt.want) {
				t.Fatalf("outcomes = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("outcome %d = %v, want %v", i, got[i], tt.want[i])
				}
			}
		})
	}
}
