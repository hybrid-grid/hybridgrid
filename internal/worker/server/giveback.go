package server

import (
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/giveback"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/progress"
)

// buildWatch is the progress watch for this worker's long project builds.
func (s *Server) buildWatch() progress.Config {
	return progress.Config{StallAfter: s.config.BuildStallTimeout}
}

// givebackReason names why a build was given back, for the coordinator.
func givebackReason(error) string {
	return giveback.ReasonStalled
}
