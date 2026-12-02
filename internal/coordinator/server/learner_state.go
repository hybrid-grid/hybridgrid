package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
)

// learnerSaveInterval is how often learned state is written while the
// scheduler keeps learning. A crash loses at most this much learning; a
// clean shutdown loses nothing (Stop saves).
const learnerSaveInterval = 30 * time.Second

// LearnerStore is where learned scheduler state is kept (store.Store).
type LearnerStore interface {
	Get(bucket, key string) ([]byte, error)
	Put(bucket, key string, value []byte) error
}

// learnerPersistence saves the scheduler's learned state.
type learnerPersistence struct {
	sched scheduler.StatefulScheduler
	store LearnerStore
	key   string
	// saved is the learnerUpdates count at the last save.
	saved atomic.Int64
	// updates is the server's outcome counter, saved with the state;
	// restoredOutcomes is the count loaded at start.
	updates          *int64
	restoredOutcomes int64
	stop             chan struct{}
	done             chan struct{}
	once             sync.Once
}

// EnableLearnerPersistence restores what the scheduler learned before the
// coordinator last stopped, from st under key (the scheduler name), then
// keeps it saved: every learnerSaveInterval while it changes, and on Stop.
// A scheduler that does not learn is left alone. A saved state that does
// not fit the scheduler (another algorithm or feature layout) is ignored
// with a warning: the scheduler then starts cold, as before.
func (s *Server) EnableLearnerPersistence(st LearnerStore, key string) error {
	s.runtime.learnerStore = st
	sched, ok := s.scheduler.(scheduler.StatefulScheduler)
	if !ok {
		return nil
	}
	p, err := prepareLearnerPersistence(sched, st, key, &s.learnerUpdates)
	if err != nil {
		return err
	}
	s.learner = p
	go p.loop(p.updates)
	return nil
}

func prepareLearnerPersistence(sched scheduler.StatefulScheduler, st LearnerStore, key string, updates *int64) (*learnerPersistence, error) {
	p := &learnerPersistence{sched: sched, store: st, key: key, updates: updates, stop: make(chan struct{}), done: make(chan struct{})}
	if err := p.restore(); err != nil {
		return nil, err
	}
	atomic.StoreInt64(updates, p.restoredOutcomes)
	p.saved.Store(p.restoredOutcomes)
	return p, nil
}

func (p *learnerPersistence) restore() error {
	raw, err := p.store.Get(store.BucketLearner, p.key)
	if errors.Is(err, store.ErrNotFound) {
		log.Info().Str("scheduler", p.key).Msg("No saved learner state; the scheduler starts cold")
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to read learner state: %w", err)
	}
	var state scheduler.LearnerState
	if err := json.Unmarshal(raw, &state); err != nil {
		log.Warn().Err(err).Str("scheduler", p.key).Msg("Saved learner state is unreadable; the scheduler starts cold")
		return nil
	}
	if err := p.sched.LoadState(state); err != nil {
		log.Warn().Err(err).Str("scheduler", p.key).Msg("Saved learner state does not fit this scheduler; it starts cold")
		return nil
	}
	p.restoredOutcomes = state.Outcomes
	log.Info().Str("scheduler", p.key).Time("saved_at", state.SavedAt).Int64("outcomes", state.Outcomes).
		Msg("Restored the scheduler's learned state")
	return nil
}

func (p *learnerPersistence) loop(updates *int64) {
	defer close(p.done)
	t := time.NewTicker(learnerSaveInterval)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			if n := atomic.LoadInt64(updates); n != p.saved.Load() {
				if err := p.save(); err != nil {
					log.Warn().Err(err).Str("scheduler", p.key).Msg("Failed to save learner state")
					continue
				}
				p.saved.Store(n)
			}
		}
	}
}

func (p *learnerPersistence) save() error {
	state, err := p.sched.SaveState()
	if err != nil {
		return err
	}
	state.Outcomes = atomic.LoadInt64(p.updates)
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return p.store.Put(store.BucketLearner, p.key, raw)
}

// close stops the periodic saves and writes the final state.
func (p *learnerPersistence) close() {
	p.once.Do(func() {
		close(p.stop)
		<-p.done
		if err := p.save(); err != nil {
			log.Warn().Err(err).Str("scheduler", p.key).Msg("Failed to save learner state at shutdown")
			return
		}
		log.Info().Str("scheduler", p.key).Msg("Saved the scheduler's learned state")
	})
}
