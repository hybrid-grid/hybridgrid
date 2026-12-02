// Package heartbeat keeps a worker registered with its coordinator: a small
// periodic liveness ping, a fresh handshake when the coordinator has lost
// the worker or the worker's toolchains changed, and a fallback to
// handshake-as-heartbeat for coordinators that predate the Heartbeat RPC.
package heartbeat

import (
	"context"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// DefaultRefresh is how often a worker re-detects its toolchains unless
// configured otherwise.
const DefaultRefresh = 2 * time.Minute

// Coordinator is the part of the coordinator API the loop uses.
type Coordinator interface {
	Handshake(ctx context.Context, req *pb.HandshakeRequest) (*pb.HandshakeResponse, error)
	Heartbeat(ctx context.Context, workerID string) (*pb.HeartbeatResponse, error)
}

// Worker supplies the capabilities to advertise.
type Worker interface {
	CapabilitiesSnapshot() *pb.WorkerCapabilities
	// RefreshCapabilities re-detects the toolchains and reports whether
	// anything changed.
	RefreshCapabilities() bool
}

// Config configures Run.
type Config struct {
	Coordinator Coordinator
	Worker      Worker
	WorkerID    string
	AuthToken   string
	// Address is the worker's advertised gRPC address.
	Address string
	// Interval is the heartbeat period from the initial handshake; the
	// coordinator may change it in later responses.
	Interval time.Duration
	// RefreshEvery is how often toolchains are re-detected; 0 disables it.
	RefreshEvery time.Duration
	// ApplyUsagePolicy receives the override, or nil to use local settings.
	ApplyUsagePolicy func(*pb.WorkerUsagePolicy)
}

// Run reports to the coordinator until ctx is done.
func Run(ctx context.Context, cfg Config) {
	interval := cfg.Interval
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	setInterval := func(seconds int32) {
		if d := time.Duration(seconds) * time.Second; d > 0 && d != interval {
			interval = d
			ticker.Reset(d)
		}
	}
	handshake := func(reason string) {
		resp, err := cfg.Coordinator.Handshake(ctx, &pb.HandshakeRequest{
			Capabilities:  cfg.Worker.CapabilitiesSnapshot(),
			AuthToken:     cfg.AuthToken,
			WorkerAddress: cfg.Address,
		})
		switch {
		case err != nil:
			log.Warn().Err(err).Str("reason", reason).Msg("Handshake with coordinator failed")
		case !resp.GetAccepted():
			log.Warn().Str("reason", reason).Str("message", resp.GetMessage()).Msg("Coordinator rejected the handshake")
		default:
			log.Debug().Str("reason", reason).Msg("Handshake sent")
			setInterval(resp.GetHeartbeatIntervalSeconds())
			if cfg.ApplyUsagePolicy != nil {
				cfg.ApplyUsagePolicy(resp.GetUsagePolicy())
			}
		}
	}

	changed := make(chan struct{}, 1)
	if cfg.RefreshEvery > 0 {
		go refreshLoop(ctx, cfg.Worker, cfg.RefreshEvery, changed)
	}

	// legacy is set once the coordinator turns out to predate the
	// Heartbeat RPC; the handshake then doubles as the heartbeat.
	legacy := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			log.Info().Msg("Worker toolchains changed; re-registering with the coordinator")
			handshake("capabilities changed")
		case <-ticker.C:
			if legacy {
				handshake("heartbeat")
				continue
			}
			resp, err := cfg.Coordinator.Heartbeat(ctx, cfg.WorkerID)
			switch {
			case status.Code(err) == codes.Unimplemented:
				log.Info().Msg("Coordinator has no Heartbeat RPC; using handshakes as heartbeats")
				legacy = true
				handshake("heartbeat")
			case err != nil:
				log.Warn().Err(err).Msg("Heartbeat failed")
			case resp.GetReregister():
				log.Info().Msg("Coordinator does not know this worker; registering again")
				handshake("coordinator lost the worker")
			default:
				setInterval(resp.GetHeartbeatIntervalSeconds())
				if cfg.ApplyUsagePolicy != nil {
					cfg.ApplyUsagePolicy(resp.GetUsagePolicy())
				}
			}
		}
	}
}

// refreshLoop re-detects the worker's toolchains every period and signals
// changed when they differ. Detection runs external tools (rustc -vV,
// flutter --version), so it stays off the heartbeat loop.
func refreshLoop(ctx context.Context, w Worker, period time.Duration, changed chan<- struct{}) {
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if w.RefreshCapabilities() {
				select {
				case changed <- struct{}{}:
				default:
				}
			}
		}
	}
}
