package main

import (
	"context"
	"time"

	"github.com/rs/zerolog/log"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/ownerguard"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/usage"
)

// defaultUsageInterval is how often a worker reports CPU/memory use: often
// enough for a live chart, cheap enough to ignore (one small unary RPC).
const defaultUsageInterval = 2 * time.Second

// runUsageReporter samples this machine's CPU and memory every interval,
// feeds the owner's share of the CPU to guard, and reports it all to the
// coordinator until stop closes. With interval <= 0 nothing is reported,
// but a guard is still fed every defaultUsageInterval. Failures are logged
// at debug level only: the heartbeat loop already warns when the
// coordinator is unreachable, and this would repeat it every 2 seconds.
func runUsageReporter(cli *client.Client, workerID, token string, interval time.Duration, guard *ownerguard.Guard, stop <-chan struct{}) {
	report := interval > 0
	if !report {
		if guard == nil {
			return
		}
		interval = defaultUsageInterval
	}
	var sampler usage.Sampler
	sample := func() {
		ctx, cancel := context.WithTimeout(context.Background(), interval)
		defer cancel()
		s, err := sampler.Sample(ctx)
		if err != nil {
			log.Debug().Err(err).Msg("Usage sample failed")
			return
		}
		if s.ForeignCPUValid {
			guard.Observe(s.ForeignCPUPercent)
		}
		if !report {
			return
		}
		if _, err := cli.ReportUsage(ctx, &pb.WorkerUsageReport{
			WorkerId:          workerID,
			AuthToken:         token,
			CpuPercent:        s.CPUPercent,
			MemoryUsedBytes:   s.MemoryUsedBytes,
			MemoryTotalBytes:  s.MemoryTotalBytes,
			Load1:             s.Load1,
			SampledAtMs:       s.At.UnixMilli(),
			ForeignCpuPercent: s.ForeignCPUPercent,
			OwnerBusy:         guard.Busy(),
		}); err != nil {
			log.Debug().Err(err).Msg("Usage report failed")
		}
	}

	sample()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			sample()
		case <-stop:
			return
		}
	}
}

func usagePolicyHandler(guard *ownerguard.Guard, local ownerguard.Config) func(*pb.WorkerUsagePolicy) {
	return func(policy *pb.WorkerUsagePolicy) {
		cfg := local
		if policy != nil {
			cfg.Limit = policy.GetLimitPercent()
			cfg.Resume = policy.GetResumePercent()
			cfg.YieldAfter = time.Duration(policy.GetYieldAfterSeconds()) * time.Second
		}
		guard.Configure(cfg)
	}
}
