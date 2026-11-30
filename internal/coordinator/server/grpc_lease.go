package server

import (
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/lease"
)

// directResultGrace is how long past the compile timeout a lease stays
// valid (and, for direct compiles, how long the coordinator waits for the
// client's report), covering the client's own connection to the worker.
const directResultGrace = 30 * time.Second

// signLease issues the lease for req's task on worker, valid for one
// attempt. Without an auth token there is no key, and no lease: workers
// requiring one refuse to start without the token (see hg-worker).
func (s *Server) signLease(req *pb.CompileRequest, worker *registry.WorkerInfo) string {
	if s.config.AuthToken == "" {
		return ""
	}
	expires := time.Now().Add(s.compileTimeout(req) + directResultGrace)
	return lease.Sign([]byte(s.config.AuthToken), req.GetTaskId(), worker.ID, expires)
}
