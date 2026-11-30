package scheduler

import (
	"fmt"
	"sync/atomic"

	"gonum.org/v1/gonum/mat"

	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/metrics"
)

// EWMA: per-worker log ms-per-byte estimates, sample counts and the
// dispatch counter that ends its warm start.

type ewmaStateData struct {
	Dispatches int                `json:"dispatches"`
	Estimates  map[string]float64 `json:"estimates"`
	Counts     map[string]int     `json:"counts"`
}

// SaveState implements StatefulScheduler.
func (s *EWMAScheduler) SaveState() (LearnerState, error) {
	s.mu.Lock()
	data := ewmaStateData{Dispatches: s.dispatches, Estimates: copyMap(s.est), Counts: copyMap(s.n)}
	s.mu.Unlock()
	return newState("ewma", "", data)
}

// LoadState implements StatefulScheduler.
func (s *EWMAScheduler) LoadState(st LearnerState) error {
	var data ewmaStateData
	if err := decodeState(st, "ewma", "", &data); err != nil {
		return err
	}
	for id, v := range data.Estimates {
		if !finite(v) {
			return fmt.Errorf("%w: estimate for %q is not finite", ErrStateIncompatible, id)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatches = data.Dispatches
	s.est = orEmpty(data.Estimates)
	s.n = orEmpty(data.Counts)
	return nil
}

// ε-greedy: per-worker running mean reward and sample count.

type epsilonArmState struct {
	Q float64 `json:"q"`
	N int64   `json:"n"`
}

// SaveState implements StatefulScheduler.
func (s *EpsilonGreedyScheduler) SaveState() (LearnerState, error) {
	s.mu.Lock()
	data := make(map[string]epsilonArmState, len(s.values))
	for id, a := range s.values {
		data[id] = epsilonArmState{Q: a.q, N: a.n}
	}
	s.mu.Unlock()
	return newState("epsilon-greedy", "", data)
}

// LoadState implements StatefulScheduler.
func (s *EpsilonGreedyScheduler) LoadState(st LearnerState) error {
	var data map[string]epsilonArmState
	if err := decodeState(st, "epsilon-greedy", "", &data); err != nil {
		return err
	}
	values := make(map[string]*armState, len(data))
	for id, a := range data {
		if !finite(a.Q) {
			return fmt.Errorf("%w: value for %q is not finite", ErrStateIncompatible, id)
		}
		values[id] = &armState{q: a.Q, n: a.N}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values = values
	return nil
}

// HEFT: per-worker EWMA of compile times and observation counts.

type heftWorkerState struct {
	MeanMs float64 `json:"mean_ms"`
	Count  int64   `json:"count"`
}

// SaveState implements StatefulScheduler.
func (s *HEFTScheduler) SaveState() (LearnerState, error) {
	s.mu.Lock()
	data := make(map[string]heftWorkerState, len(s.wbar))
	for id, e := range s.wbar {
		if e.IsInitialized() {
			data[id] = heftWorkerState{MeanMs: e.Value(), Count: s.count[id]}
		}
	}
	s.mu.Unlock()
	return newState("heft", "", data)
}

// LoadState implements StatefulScheduler.
func (s *HEFTScheduler) LoadState(st LearnerState) error {
	var data map[string]heftWorkerState
	if err := decodeState(st, "heft", "", &data); err != nil {
		return err
	}
	wbar := make(map[string]*metrics.EWMA, len(data))
	count := make(map[string]int64, len(data))
	for id, w := range data {
		if !finite(w.MeanMs) {
			return fmt.Errorf("%w: mean for %q is not finite", ErrStateIncompatible, id)
		}
		e := metrics.NewEWMA(s.alpha)
		e.Restore(w.MeanMs)
		wbar[id], count[id] = e, w.Count
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wbar, s.count = wbar, count
	return nil
}

// icecc-fastest: each node's sliding window of (work, time) samples.

type iceccSample struct {
	Work   float64 `json:"work"`
	TimeMs float64 `json:"time_ms"`
}

type iceccStateData struct {
	Recorded int64                    `json:"recorded"`
	Windows  map[string][]iceccSample `json:"windows"`
}

// SaveState implements StatefulScheduler.
func (s *IceccFastestScheduler) SaveState() (LearnerState, error) {
	s.mu.Lock()
	data := iceccStateData{Recorded: s.recorded, Windows: make(map[string][]iceccSample, len(s.stats))}
	for id, n := range s.stats {
		w := make([]iceccSample, len(n.window))
		for i, j := range n.window {
			w[i] = iceccSample{Work: j.work, TimeMs: j.timeMs}
		}
		data.Windows[id] = w
	}
	s.mu.Unlock()
	return newState("icecc-fastest", "", data)
}

// LoadState implements StatefulScheduler.
func (s *IceccFastestScheduler) LoadState(st LearnerState) error {
	var data iceccStateData
	if err := decodeState(st, "icecc-fastest", "", &data); err != nil {
		return err
	}
	stats := make(map[string]*iceccNodeStats, len(data.Windows))
	for id, window := range data.Windows {
		n := &iceccNodeStats{}
		// Replay through add so the running sums and the window bound
		// are rebuilt exactly as live updates would.
		for _, j := range window {
			if !finite(j.Work) || !finite(j.TimeMs) {
				return fmt.Errorf("%w: sample for %q is not finite", ErrStateIncompatible, id)
			}
			n.add(iceccJobStat{work: j.Work, timeMs: j.TimeMs})
		}
		stats[id] = n
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats, s.recorded = stats, data.Recorded
	return nil
}

func copyMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func orEmpty[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}

// Every learning scheduler persists what it learned.
var (
	_ StatefulScheduler = (*LinUCBScheduler)(nil)
	_ StatefulScheduler = (*EWMAScheduler)(nil)
	_ StatefulScheduler = (*EpsilonGreedyScheduler)(nil)
	_ StatefulScheduler = (*HEFTScheduler)(nil)
	_ StatefulScheduler = (*IceccFastestScheduler)(nil)
)

// ResetState implements StatefulScheduler.
func (s *LinUCBScheduler) ResetState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.arms = make(map[string]*linUCBArm)
	s.pendingX = make(map[string]*mat.VecDense)
	s.pendingStep = make(map[string]int64)
	s.warmOutcomes = nil
	s.rewardOffset, s.centerFrozen = 0, false
	atomic.StoreInt64(&s.totalDispatches, 0)
}

// ResetState implements StatefulScheduler.
func (s *EWMAScheduler) ResetState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatches = 0
	s.est = make(map[string]float64)
	s.n = make(map[string]int)
	s.pending = make(map[string]ewmaObservation)
}

// ResetState implements StatefulScheduler.
func (s *EpsilonGreedyScheduler) ResetState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values = make(map[string]*armState)
}

// ResetState implements StatefulScheduler.
func (s *HEFTScheduler) ResetState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wbar = make(map[string]*metrics.EWMA)
	s.count = make(map[string]int64)
}

// ResetState implements StatefulScheduler.
func (s *IceccFastestScheduler) ResetState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats = make(map[string]*iceccNodeStats)
	s.recorded = 0
}
