package scheduler

import (
	"fmt"
	"sync/atomic"

	"gonum.org/v1/gonum/mat"
)

type linUCBStateData struct {
	TotalDispatches int64                     `json:"total_dispatches"`
	RewardOffset    float64                   `json:"reward_offset"`
	CenterFrozen    bool                      `json:"center_frozen"`
	Arms            map[string]linUCBArmState `json:"arms"`
	WarmOutcomes    []warmOutcomeState        `json:"warm_outcomes,omitempty"`
}

// linUCBArmState keeps both A and its inverse: Ainv is maintained by
// Sherman–Morrison updates, and restoring it as is (rather than inverting
// A again) makes a restored arm score exactly as before the restart.
type linUCBArmState struct {
	A        []float64 `json:"a"`
	Ainv     []float64 `json:"a_inv"`
	B        []float64 `json:"b"`
	Count    int64     `json:"count"`
	LastStep int64     `json:"last_step"`
}

type warmOutcomeState struct {
	Worker  string    `json:"worker"`
	X       []float64 `json:"x"`
	Step    int64     `json:"step"`
	HasStep bool      `json:"has_step"`
	Reward  float64   `json:"reward"`
}

// compat is what a LinUCB state depends on: the feature layout (dimension
// and set), reward centering and the discount scheme. Alpha, the warm-start
// length and the load penalty only shape decisions and may change freely.
func (s *LinUCBScheduler) compat() string {
	features := s.featureSet
	if features == "" {
		features = "full"
	}
	center := s.rewardCenter
	if center == "" {
		center = "none"
	}
	mode := "none"
	if s.discount > 0 {
		mode = string(s.discountMode)
	}
	return fmt.Sprintf("dim=%d features=%s/r%d reward_center=%s discount=%s", s.dim, features, featureRevision, center, mode)
}

// SaveState implements StatefulScheduler.
func (s *LinUCBScheduler) SaveState() (LearnerState, error) {
	s.mu.Lock()
	data := linUCBStateData{
		TotalDispatches: atomic.LoadInt64(&s.totalDispatches),
		RewardOffset:    s.rewardOffset,
		CenterFrozen:    s.centerFrozen,
		Arms:            make(map[string]linUCBArmState, len(s.arms)),
	}
	for id, arm := range s.arms {
		data.Arms[id] = linUCBArmState{
			A: denseData(arm.A), Ainv: denseData(arm.Ainv), B: vecData(arm.b),
			Count: arm.count, LastStep: arm.lastStep,
		}
	}
	for _, w := range s.warmOutcomes {
		data.WarmOutcomes = append(data.WarmOutcomes, warmOutcomeState{
			Worker: w.workerID, X: vecData(w.x), Step: w.step, HasStep: w.hasStep, Reward: w.reward,
		})
	}
	s.mu.Unlock()
	return newState("linucb", s.compat(), data)
}

// LoadState implements StatefulScheduler.
func (s *LinUCBScheduler) LoadState(st LearnerState) error {
	var data linUCBStateData
	if err := decodeState(st, "linucb", s.compat(), &data); err != nil {
		return err
	}
	d := s.dim
	arms := make(map[string]*linUCBArm, len(data.Arms))
	for id, a := range data.Arms {
		if len(a.A) != d*d || len(a.Ainv) != d*d || len(a.B) != d || !allFinite(a.A) || !allFinite(a.Ainv) || !allFinite(a.B) {
			return fmt.Errorf("%w: arm %q is malformed", ErrStateIncompatible, id)
		}
		arms[id] = &linUCBArm{
			A:        mat.NewDense(d, d, append([]float64(nil), a.A...)),
			Ainv:     mat.NewDense(d, d, append([]float64(nil), a.Ainv...)),
			b:        mat.NewVecDense(d, append([]float64(nil), a.B...)),
			theta:    mat.NewVecDense(d, nil),
			dirty:    true,
			count:    a.Count,
			lastStep: a.LastStep,
		}
	}
	var warm []warmOutcome
	for _, w := range data.WarmOutcomes {
		if len(w.X) != d || !allFinite(w.X) {
			return fmt.Errorf("%w: warm-start outcome is malformed", ErrStateIncompatible)
		}
		warm = append(warm, warmOutcome{
			workerID: w.Worker, x: mat.NewVecDense(d, append([]float64(nil), w.X...)),
			step: w.Step, hasStep: w.HasStep, reward: w.Reward,
		})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.arms = arms
	s.warmOutcomes = warm
	s.rewardOffset, s.centerFrozen = data.RewardOffset, data.CenterFrozen
	atomic.StoreInt64(&s.totalDispatches, data.TotalDispatches)
	return nil
}

func denseData(m *mat.Dense) []float64 {
	r, c := m.Dims()
	out := make([]float64, 0, r*c)
	for i := 0; i < r; i++ {
		for j := 0; j < c; j++ {
			out = append(out, m.At(i, j))
		}
	}
	return out
}

func vecData(v *mat.VecDense) []float64 {
	out := make([]float64, v.Len())
	for i := range out {
		out[i] = v.AtVec(i)
	}
	return out
}

func allFinite(vs []float64) bool {
	for _, v := range vs {
		if !finite(v) {
			return false
		}
	}
	return true
}
