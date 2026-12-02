package build

import (
	"context"
	"errors"
	"runtime"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/grpc/client"
)

// Hedged compiles: when the coordinator's assignment allows it and the
// worker is late, the client compiles the same preprocessed unit locally
// and keeps whichever result comes first (internal/grpc/client raceHedge).
//
// make -j starts one hgbuild process per compile, so the number of local
// hedges running at once is bounded across processes, with a lock file per
// slot: a hedge that finds every slot taken does not run, and the worker
// is left to finish. A quarter of the cores keeps hedging from competing
// with the build's own local work (linking, preprocessing).

// hedgeWorkerID is the WorkerId of a response the local hedge produced.
const hedgeWorkerID = "local (hedged)"

var errNoHedgeSlot = errors.New("no free local hedge slot")

// hedgeSlots is how many local hedges may run at once on this machine.
func hedgeSlots() int {
	return max(1, runtime.NumCPU()/4)
}

// localHedge returns the hedge for a preprocessed compile, or nil when the
// request cannot be compiled locally.
func (s *Service) localHedge(req *Request, preprocessed []byte) client.LocalHedge {
	if s.hedgeDir == "" || req.RawCrossArch || s.fallback == nil || !s.fallback.IsEnabled() {
		return nil
	}
	return func(ctx context.Context) (*pb.CompileResponse, error) {
		release, ok := acquireHedgeSlot(s.hedgeDir, hedgeSlots())
		if !ok {
			return nil, errNoHedgeSlot
		}
		defer release()
		r, err := s.compileLocal(ctx, req, preprocessed)
		if err != nil {
			return nil, err
		}
		status := pb.TaskStatus_STATUS_FAILED
		if r.ExitCode == 0 && len(r.ObjectCode) > 0 {
			status = pb.TaskStatus_STATUS_COMPLETED
		}
		return &pb.CompileResponse{
			Status:            status,
			ObjectFile:        r.ObjectCode,
			Stdout:            r.Stdout,
			Stderr:            r.Stderr,
			ExitCode:          int32(r.ExitCode),
			CompilationTimeMs: r.CompilationTime.Milliseconds(),
			WorkerId:          hedgeWorkerID,
		}, nil
	}
}
