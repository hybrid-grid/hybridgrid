package server

import (
	"context"
	"sync"
	"time"

	"google.golang.org/grpc/connectivity"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

// Round-trip time probing feeds the network-latency signal of the
// schedulers that weigh it: P2C's latency penalty and LinUCB's feature [8].
//
// The coordinator times a HealthCheck to every healthy worker at a fixed
// interval and smooths the samples per worker (EWMA). HealthCheck does no
// work on the worker, so the time is the network round trip plus gRPC
// overhead, independent of what the worker is compiling; per-task RPC
// times would mix in compile and transfer time, which belong to the
// reward, not to this feature.
//
// It measures coordinator-to-worker latency. Sources travel client to
// worker in direct mode, so on one LAN segment the two are close, but a
// client on another network sees different latencies; that is a known
// limit of this signal.

const (
	defaultRTTProbeInterval = 5 * time.Second
	// rttProbeTimeout bounds one probe; a worker that does not answer in
	// time gets no sample (heartbeats and the circuit breaker deal with
	// unresponsive workers).
	rttProbeTimeout = 2 * time.Second
)

// probeLoop probes every worker at once, then every interval until Stop.
func (s *Server) probeLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	s.probeWorkers()
	for {
		select {
		case <-s.probeStop:
			return
		case <-ticker.C:
			s.probeWorkers()
		}
	}
}

// probeWorkers measures each healthy worker's round trip once, in
// parallel, and forgets workers that left.
func (s *Server) probeWorkers() {
	workers := s.registry.List()
	keep := make(map[string]bool, len(workers))
	var wg sync.WaitGroup
	for _, w := range workers {
		keep[w.ID] = true
		if !w.IsHealthy(s.config.HeartbeatTTL) {
			continue
		}
		wg.Add(1)
		go func(w *registry.WorkerInfo) {
			defer wg.Done()
			if ms, ok := s.probeRTT(w); ok {
				s.latency.Record(w.ID, ms)
			}
		}(w)
	}
	wg.Wait()
	s.latency.Retain(keep)
}

// probeRTT times one HealthCheck to w, in milliseconds. The pool connects
// before handing out a new connection, so connecting is not timed; a
// pooled connection that went idle reconnects inside the call, and that
// call only warms it and reports no sample.
func (s *Server) probeRTT(w *registry.WorkerInfo) (float64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), rttProbeTimeout)
	defer cancel()
	conn, err := s.workerConns.get(ctx, w.Address)
	if err != nil {
		return 0, false
	}
	warm := conn.GetState() == connectivity.Ready
	start := time.Now()
	_, err = pb.NewBuildServiceClient(conn).HealthCheck(ctx, &pb.HealthRequest{})
	rtt := time.Since(start)
	if err != nil || !warm {
		return 0, false
	}
	return float64(rtt.Microseconds()) / 1000, true
}

// stopProbing ends the probe loop.
func (s *Server) stopProbing() {
	if s.probeStop != nil {
		s.probeStopOnce.Do(func() { close(s.probeStop) })
	}
}

// workerRTT is a worker's measured round-trip time, 0 without a sample.
func (s *Server) workerRTT(workerID string) float64 {
	if s.latency == nil || !s.latency.Measured(workerID) {
		return 0
	}
	return s.latency.Get(workerID)
}

// WorkerRTT returns each measured worker's smoothed round-trip time in
// milliseconds, for the dashboard and analysis.
func (s *Server) WorkerRTT() map[string]float64 {
	if s.latency == nil {
		return nil
	}
	return s.latency.All()
}
