package server

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
)

// TaskLogger emits one JSON Lines record per completed task.
//
// Records are intended for offline analysis and machine-learning training:
// the schema is stable and matches the one consumed by the experimentation
// notebooks under docs/thesis/. Writes are serialized through a mutex so
// the logger is safe for concurrent use from gRPC handler goroutines.
//
// The logger swallows write errors on purpose. The Compile() handler is on
// the request hot path; logging must never abort a build.
type TaskLogger struct {
	mu     sync.Mutex
	w      io.Writer
	closer io.Closer
}

// TaskLogRecord captures the per-task feature set used for scheduler
// evaluation and bandit/RL training. Field names use snake_case so pandas
// can ingest the file with pd.read_json(path, lines=True) without renaming.
type TaskLogRecord struct {
	TS               time.Time           `json:"ts"`
	Event            string              `json:"event"`
	DispatchSeq      int64               `json:"dispatch_seq"`
	DispatchTS       time.Time           `json:"dispatch_ts"`
	ReceivedTS       time.Time           `json:"received_ts"`
	WorkerAddress    string              `json:"worker_address"`
	Candidates       []DispatchCandidate `json:"candidates"`
	TaskID           string              `json:"task_id"`
	BuildType        string              `json:"build_type"`
	BuildID          string              `json:"build_id"`
	Scheduler        string              `json:"scheduler"`
	SchedulerParams  string              `json:"scheduler_params,omitempty"`
	WorkerID         string              `json:"worker_id"`
	WorkerArch       string              `json:"worker_arch"`
	WorkerNativeArch string              `json:"worker_native_arch"`
	WorkerCPUCores   int32               `json:"worker_cpu_cores"`
	// WorkerCPUMillis is the cgroup-aware effective CPU limit in
	// milli-cores (0 = no cgroup limit detected, i.e. WorkerCPUCores is
	// the true value). Logged separately from WorkerCPUCores — which
	// keeps reporting the raw host core count even under a Docker
	// --cpus/Kubernetes limits.cpu quota — so offline analysis can
	// verify the cgroup-detection fix actually took effect (see
	// .sisyphus/evidence/cgroup-smoke-260818/) instead
	// of trusting it blindly: a benchmark run where every worker still
	// logs the same WorkerCPUMillis would mean the fix regressed.
	WorkerCPUMillis             int32  `json:"worker_cpu_millis"`
	WorkerMemBytes              int64  `json:"worker_mem_bytes"`
	WorkerActiveTasksAtDispatch int32  `json:"worker_active_tasks_at_dispatch"`
	WorkerMaxParallel           int32  `json:"worker_max_parallel"`
	WorkerDiscoverySource       string `json:"worker_discovery_source"`
	TargetArch                  string `json:"target_arch"`
	ClientOS                    string `json:"client_os"`
	SourceSizeBytes             int    `json:"source_size_bytes"`
	PreprocessedSizeBytes       int    `json:"preprocessed_size_bytes"`
	RawSourceSizeBytes          int    `json:"raw_source_size_bytes"`
	// Transport is how the source reached the worker: "proxy" (through
	// the coordinator), "direct" (client to worker) or "relay" (a direct
	// compile whose client could not reach the worker).
	Transport          string `json:"transport,omitempty"`
	QueueTimeMs        int64  `json:"queue_time_ms"`
	CompileTimeMs      int64  `json:"compile_time_ms"`
	WorkerRPCLatencyMs int64  `json:"worker_rpc_latency_ms"`
	TotalDurationMs    int64  `json:"total_duration_ms"`
	Success            bool   `json:"success"`
	ExitCode           int32  `json:"exit_code"`
	FromCache          bool   `json:"from_cache"`
	// ExpectedCompileMs is the cluster's median compile time for tasks of
	// this size (0 until enough are known), and WorkerSlowFactor how many
	// times slower than its usual speed the worker ran (0 before it has a
	// baseline); see internal/coordinator/slowness.
	ExpectedCompileMs int64   `json:"expected_compile_ms,omitempty"`
	WorkerSlowFactor  float64 `json:"worker_slow_factor,omitempty"`
	WorkerSlow        bool    `json:"worker_slow,omitempty"`
	// WorkerForeignCPUPercent is the CPU share the worker's owner used, as
	// last reported (internal/worker/ownerguard).
	WorkerForeignCPUPercent float64 `json:"worker_foreign_cpu_percent,omitempty"`

	LinUCBCandidates []scheduler.CandidateDiag `json:"linucb_candidates,omitempty"`
	RewardOffset     float64                   `json:"reward_offset,omitempty"`

	// Learner introspection (populated only by LearningScheduler
	// implementations; zero/false otherwise).
	QValueAtDispatch float64 `json:"q_value_at_dispatch"`
	WasExploration   bool    `json:"was_exploration"`
}

// DispatchCandidate is a worker's state in the cluster just before selection.
type DispatchCandidate struct {
	Address     string `json:"address"`
	Active      int32  `json:"active"`
	MaxParallel int32  `json:"max_parallel"`
	CPUMillis   int32  `json:"cpu_millis"`
	Healthy     bool   `json:"healthy"`
}

// InjectedEvent is written in the same stream as completed tasks.
type InjectedEvent struct {
	TS            time.Time `json:"ts"`
	Event         string    `json:"event"`
	Kind          string    `json:"kind"`
	Target        string    `json:"target"`
	DispatchCount int64     `json:"dispatch_count"`
	Detail        string    `json:"detail"`
}

// NewTaskLogger opens a JSON Lines log file. An empty path or "stdout"
// directs output to os.Stdout.
func NewTaskLogger(path string) (*TaskLogger, error) {
	if path == "" || path == "stdout" {
		return &TaskLogger{w: os.Stdout}, nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &TaskLogger{w: f, closer: f}, nil
}

// Log writes a single record. Safe for concurrent use. A nil receiver is a
// no-op so callers may use the zero value to disable logging.
func (l *TaskLogger) Log(r *TaskLogRecord) {
	if l == nil || l.w == nil || r == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = json.NewEncoder(l.w).Encode(r)
}

// LogInjectedEvent serializes an experiment event with task records.
func (l *TaskLogger) LogInjectedEvent(kind, target string, dispatchCount int64, detail string) error {
	if l == nil || l.w == nil {
		return fmt.Errorf("failed to log injected event: task logger unavailable")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return json.NewEncoder(l.w).Encode(InjectedEvent{
		TS: time.Now().UTC(), Event: "injected_event", Kind: kind,
		Target: target, DispatchCount: dispatchCount, Detail: detail,
	})
}

// Close releases the underlying file when one was opened. Idempotent.
func (l *TaskLogger) Close() error {
	if l == nil || l.closer == nil {
		return nil
	}
	return l.closer.Close()
}
