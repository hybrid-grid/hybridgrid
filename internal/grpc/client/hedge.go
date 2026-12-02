package client

import (
	"context"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// LocalHedge compiles the request on this machine. A direct compile starts
// it when the coordinator's assignment allows hedging and the worker has
// not answered in time; the first good result wins and the other run is
// cancelled. It should return quickly with an error when it cannot run
// (no free hedge slot), and stop when ctx is done.
type LocalHedge func(ctx context.Context) (*pb.CompileResponse, error)

type localHedgeKey struct{}

// WithLocalHedge lets compiles under ctx hedge with h.
func WithLocalHedge(ctx context.Context, h LocalHedge) context.Context {
	return context.WithValue(ctx, localHedgeKey{}, h)
}

func localHedgeFrom(ctx context.Context) LocalHedge {
	h, _ := ctx.Value(localHedgeKey{}).(LocalHedge)
	return h
}

// hedgedMessage is how a hedged compile ends its attempt: CANCELLED, so the
// coordinator neither fails it over nor retries it, and counts the worker's
// lateness against it.
const hedgedMessage = "hedged: compiled locally first"

type compileOutcome struct {
	resp *pb.CompileResponse
	err  error
}

// raceHedge runs remote and, once after has passed without its answer,
// hedge alongside it. A remote outcome of any kind settles the race: it is
// what the coordinator expects to hear about. A local run settles it only
// with a successful compile (won is then that response, resp and err are
// nil); a local failure leaves the worker to finish. after <= 0 or a nil
// hedge runs remote alone.
func raceHedge(ctx context.Context, after time.Duration, remote func(context.Context) (*pb.CompileResponse, error), hedge LocalHedge) (won, resp *pb.CompileResponse, err error) {
	if after <= 0 || hedge == nil {
		resp, err = remote(ctx)
		return nil, resp, err
	}
	remoteCtx, cancelRemote := context.WithCancel(ctx)
	defer cancelRemote()
	remoteDone := make(chan compileOutcome, 1)
	go func() {
		r, e := remote(remoteCtx)
		remoteDone <- compileOutcome{r, e}
	}()

	timer := time.NewTimer(after)
	defer timer.Stop()
	select {
	case o := <-remoteDone:
		return nil, o.resp, o.err
	case <-ctx.Done():
		o := <-remoteDone
		return nil, o.resp, o.err
	case <-timer.C:
	}

	localCtx, cancelLocal := context.WithCancel(ctx)
	defer cancelLocal()
	localDone := make(chan compileOutcome, 1)
	go func() {
		r, e := hedge(localCtx)
		localDone <- compileOutcome{r, e}
	}()
	for {
		select {
		case o := <-remoteDone:
			return nil, o.resp, o.err
		case o := <-localDone:
			if o.err == nil && o.resp != nil && o.resp.Status == pb.TaskStatus_STATUS_COMPLETED {
				return o.resp, nil, nil
			}
			localDone = nil // the local run cannot help; wait for the worker
		}
	}
}
