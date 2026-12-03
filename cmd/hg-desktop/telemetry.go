package main

import (
	"context"
	"net/http"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

type sample struct {
	At               int64   `json:"at_ms"`
	CPU              float64 `json:"cpu_percent"`
	MemoryUsedBytes  uint64  `json:"memory_used_bytes"`
	MemoryTotalBytes uint64  `json:"memory_total_bytes"`
	Load             float64 `json:"load1"`
}

type desktopStatus struct {
	State      string                `json:"state"`
	Message    string                `json:"message"`
	Connected  bool                  `json:"connected"`
	Registered bool                  `json:"registered"`
	Workers    []*pb.TelemetryWorker `json:"workers"`
	Tasks      []*pb.TelemetryTask   `json:"tasks"`
	Samples    []sample              `json:"samples"`
}

func (app *desktop) stateLocked() string {
	switch {
	case !app.cfg.Enabled:
		return "Stopped"
	case len(app.children) == 0:
		return "Waiting to start"
	default:
		return "Running in background"
	}
}

func (app *desktop) status(w http.ResponseWriter, r *http.Request) {
	app.mu.Lock()
	cfg := app.cfg
	ports := app.ports
	out := desktopStatus{State: app.stateLocked(), Message: app.message}
	app.mu.Unlock()
	if cfg.Enabled || (app.role == workerRole && cfg.Token != "") {
		app.readTelemetry(r.Context(), cfg, ports, &out)
	}
	writeJSON(w, out)
}

func (app *desktop) readTelemetry(ctx context.Context, cfg settings, ports ports, out *desktopStatus) {
	address, token := cfg.Coordinator, cfg.Token
	if app.role == coordinatorRole {
		address, token = ports.coordinatorAddress(), cfg.ClusterToken
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return
	}
	defer conn.Close()
	client := pb.NewTelemetryServiceClient(conn)
	workers, err := client.ListWorkers(ctx, &pb.ListTelemetryWorkersRequest{AuthToken: token})
	if err != nil {
		return
	}
	out.Connected = true
	if app.role == coordinatorRole {
		out.Workers = workers.GetWorkers()
		return
	}
	out.Registered = slices.ContainsFunc(workers.GetWorkers(), func(worker *pb.TelemetryWorker) bool {
		return worker.GetId() == cfg.WorkerID && worker.GetHealthy()
	})
	tasks, _ := client.ListTasks(ctx, &pb.ListTelemetryTasksRequest{AuthToken: token, Limit: 500})
	for _, task := range tasks.GetTasks() {
		if task.GetWorkerId() == cfg.WorkerID {
			out.Tasks = append(out.Tasks, task)
			if len(out.Tasks) == 15 {
				break
			}
		}
	}
	usage, _ := client.ListWorkerUsage(ctx, &pb.ListTelemetryWorkerUsageRequest{AuthToken: token})
	for _, worker := range usage.GetWorkers() {
		if worker.GetWorkerId() != cfg.WorkerID {
			continue
		}
		series := worker.GetSamples()
		for _, point := range series {
			out.Samples = append(out.Samples, sample{
				At: point.GetAtMs(), CPU: point.GetCpuPercent(), MemoryUsedBytes: point.GetMemoryUsedBytes(),
				MemoryTotalBytes: point.GetMemoryTotalBytes(), Load: point.GetLoad1(),
			})
		}
	}
}
