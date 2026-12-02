package server

import (
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/ownerguard"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

// buildWatch is the progress watch for this worker's long project builds.
func (s *Server) buildWatch() progress.Config {
	cfg := progress.Config{StallAfter: s.config.BuildStallTimeout}
	if g := s.config.OwnerGuard; g != nil {
		cfg.Yield = g.Yield
	}
	return cfg
}

// checkBuildCapacity rejects new builds while the owner needs the machine.
func (s *Server) checkBuildCapacity() error {
	if s.config.OwnerGuard.Busy() {
		return giveback.New(giveback.ReasonOwnerBusy, "the machine's owner needs it")
	}
	return nil
}

// givebackReason names why a build was given back, for the coordinator.
func givebackReason(err error) string {
	if ownerguard.IsOwnerBusy(err) {
		return giveback.ReasonOwnerBusy
	}
	return giveback.ReasonStalled
}
