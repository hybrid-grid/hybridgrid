package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// StateFormat versions the LearnerState envelope.
const StateFormat = 1

// ErrStateIncompatible means a saved state was learned under a different
// algorithm or configuration and cannot be reused.
var ErrStateIncompatible = errors.New("learner state is incompatible with this scheduler")

// LearnerState is what an online-learning scheduler has learned, in a form
// that survives a coordinator restart.
type LearnerState struct {
	Format int `json:"format"`
	// Kind names the algorithm ("linucb", "ewma", ...).
	Kind string `json:"kind"`
	// Compat fingerprints the configuration the state depends on (feature
	// layout, reward centering, discount mode). Settings that only tune
	// decisions, like LinUCB's alpha, are not part of it.
	Compat  string    `json:"compat"`
	SavedAt time.Time `json:"saved_at"`
	// Outcomes is how many task outcomes the state was learned from; the
	// coordinator records it, the scheduler ignores it.
	Outcomes int64           `json:"outcomes,omitempty"`
	Data     json.RawMessage `json:"data"`
}

// StatefulScheduler is a scheduler whose learned state can be saved and
// restored, so a restarted coordinator keeps what it learned instead of
// starting cold.
type StatefulScheduler interface {
	Scheduler
	// SaveState snapshots the learned state. It is safe to call while the
	// scheduler is in use.
	SaveState() (LearnerState, error)
	// LoadState replaces the learned state. It returns ErrStateIncompatible
	// (wrapped) for a state of another kind or configuration and leaves the
	// scheduler unchanged on any error.
	LoadState(LearnerState) error
	// ResetState forgets everything learned: the scheduler decides as on
	// a cold start from now on.
	ResetState()
}

func newState(kind, compat string, data any) (LearnerState, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return LearnerState{}, fmt.Errorf("failed to encode %s state: %w", kind, err)
	}
	return LearnerState{Format: StateFormat, Kind: kind, Compat: compat, SavedAt: time.Now().UTC(), Data: raw}, nil
}

// decodeState checks st was saved by kind under compat and decodes its data.
func decodeState(st LearnerState, kind, compat string, into any) error {
	switch {
	case st.Format != StateFormat:
		return fmt.Errorf("%w: format %d, want %d", ErrStateIncompatible, st.Format, StateFormat)
	case st.Kind != kind:
		return fmt.Errorf("%w: saved by %q, this is %q", ErrStateIncompatible, st.Kind, kind)
	case st.Compat != compat:
		return fmt.Errorf("%w: learned with %q, now %q", ErrStateIncompatible, st.Compat, compat)
	}
	if err := json.Unmarshal(st.Data, into); err != nil {
		return fmt.Errorf("failed to decode %s state: %w", kind, err)
	}
	return nil
}
