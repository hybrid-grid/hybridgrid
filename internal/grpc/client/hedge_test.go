package client

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

func completed(obj string) *pb.CompileResponse {
	return &pb.CompileResponse{Status: pb.TaskStatus_STATUS_COMPLETED, ObjectFile: []byte(obj)}
}

// slowRemote answers after d unless cancelled first, and records whether
// it was cancelled.
func slowRemote(d time.Duration, cancelled *atomic.Bool) func(context.Context) (*pb.CompileResponse, error) {
	return func(ctx context.Context) (*pb.CompileResponse, error) {
		select {
		case <-time.After(d):
			return completed("remote"), nil
		case <-ctx.Done():
			cancelled.Store(true)
			return nil, ctx.Err()
		}
	}
}

func localReturning(resp *pb.CompileResponse, err error, calls *atomic.Int32) LocalHedge {
	return func(context.Context) (*pb.CompileResponse, error) {
		calls.Add(1)
		return resp, err
	}
}

func TestRaceHedge(t *testing.T) {
	const after = 20 * time.Millisecond
	tests := []struct {
		name            string
		after           time.Duration
		remoteTakes     time.Duration
		local           *pb.CompileResponse
		localErr        error
		noHedge         bool
		wantWon         bool
		wantObj         string
		wantLocalCalls  int32
		wantRemoteKills bool
	}{
		{name: "no hedging configured", after: 0, remoteTakes: 50 * time.Millisecond, local: completed("local"), wantObj: "remote"},
		{name: "no hedge function", after: after, remoteTakes: 50 * time.Millisecond, noHedge: true, wantObj: "remote"},
		{name: "worker answers in time", after: after, remoteTakes: time.Millisecond, local: completed("local"), wantObj: "remote"},
		{name: "late worker loses to the local compile", after: after, remoteTakes: time.Minute, local: completed("local"), wantWon: true, wantObj: "local", wantLocalCalls: 1, wantRemoteKills: true},
		{name: "no free slot: wait for the worker", after: after, remoteTakes: 100 * time.Millisecond, localErr: errors.New("no slot"), wantObj: "remote", wantLocalCalls: 1},
		{name: "local compile error: wait for the worker", after: after, remoteTakes: 100 * time.Millisecond,
			local: &pb.CompileResponse{Status: pb.TaskStatus_STATUS_FAILED, ExitCode: 1}, wantObj: "remote", wantLocalCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cancelled atomic.Bool
			var calls atomic.Int32
			var hedge LocalHedge
			if !tt.noHedge {
				hedge = localReturning(tt.local, tt.localErr, &calls)
			}
			won, resp, err := raceHedge(context.Background(), tt.after, slowRemote(tt.remoteTakes, &cancelled), hedge)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			got := resp
			if tt.wantWon {
				if won == nil || resp != nil {
					t.Fatalf("won=%v resp=%v, want the local response to win", won, resp)
				}
				got = won
			} else if won != nil {
				t.Fatalf("local won unexpectedly: %v", won)
			}
			if string(got.GetObjectFile()) != tt.wantObj {
				t.Errorf("object = %q, want %q", got.GetObjectFile(), tt.wantObj)
			}
			if calls.Load() != tt.wantLocalCalls {
				t.Errorf("local hedge ran %d times, want %d", calls.Load(), tt.wantLocalCalls)
			}
			if tt.wantRemoteKills {
				deadline := time.Now().Add(time.Second)
				for !cancelled.Load() && time.Now().Before(deadline) {
					time.Sleep(5 * time.Millisecond)
				}
				if !cancelled.Load() {
					t.Error("the losing worker call was not cancelled")
				}
			}
		})
	}
}

// TestRaceHedge_RemoteWinsCancelsLocal: the local run is stopped when the
// worker answers first.
func TestRaceHedge_RemoteWinsCancelsLocal(t *testing.T) {
	var localStopped atomic.Bool
	local := func(ctx context.Context) (*pb.CompileResponse, error) {
		<-ctx.Done()
		localStopped.Store(true)
		return nil, ctx.Err()
	}
	var cancelled atomic.Bool
	won, resp, err := raceHedge(context.Background(), 10*time.Millisecond, slowRemote(60*time.Millisecond, &cancelled), local)
	if err != nil || won != nil || string(resp.GetObjectFile()) != "remote" {
		t.Fatalf("won=%v resp=%v err=%v, want the worker's result", won, resp, err)
	}
	deadline := time.Now().Add(time.Second)
	for !localStopped.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !localStopped.Load() {
		t.Fatal("the local hedge kept running after the worker answered")
	}
}

func TestLocalHedgeFromContext(t *testing.T) {
	if localHedgeFrom(context.Background()) != nil {
		t.Fatal("hedge found in a bare context")
	}
	h := LocalHedge(func(context.Context) (*pb.CompileResponse, error) { return nil, nil })
	if localHedgeFrom(WithLocalHedge(context.Background(), h)) == nil {
		t.Fatal("hedge not found")
	}
}
