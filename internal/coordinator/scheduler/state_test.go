package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
)

// learnerUnderTest builds a fresh learner on reg, as a restarted
// coordinator would.
type learnerUnderTest struct {
	name string
	make func(reg registry.Registry) StatefulScheduler
}

func learnersUnderTest() []learnerUnderTest {
	return []learnerUnderTest{
		{"linucb", func(reg registry.Registry) StatefulScheduler {
			return NewLinUCBScheduler(LinUCBConfig{Registry: reg})
		}},
		{"hybrid-linucb", func(reg registry.Registry) StatefulScheduler {
			return NewLinUCBScheduler(LinUCBConfig{Registry: reg, WarmStartTasks: 10, LoadPenalty: 0.3, RewardCenter: "warm"})
		}},
		{"hybrid-linucb-d", func(reg registry.Registry) StatefulScheduler {
			return NewLinUCBScheduler(LinUCBConfig{Registry: reg, WarmStartTasks: 10, Discount: 0.98, DiscountMode: DiscountModeGlobal})
		}},
		{"ewma", func(reg registry.Registry) StatefulScheduler {
			return NewEWMAScheduler(EWMAConfig{Registry: reg, WarmStartTasks: 5})
		}},
		{"epsilon-greedy", func(reg registry.Registry) StatefulScheduler {
			s := NewEpsilonGreedyScheduler(EpsilonGreedyConfig{Registry: reg, Epsilon: 0.1})
			// Deterministic draws, so the original and the restored learner
			// can be compared decision by decision.
			s.randFloat = func() float64 { return 0.5 }
			s.randInt = func(n int) int { return 0 }
			return s
		}},
		{"heft", func(reg registry.Registry) StatefulScheduler {
			return NewHEFTScheduler(HEFTConfig{Registry: reg})
		}},
		{"icecc-fastest", func(reg registry.Registry) StatefulScheduler {
			return NewIceccFastestScheduler(IceccConfig{Registry: reg})
		}},
	}
}

// compileMs is the simulated compile time of size bytes on worker id: the
// workers differ in speed, so there is something to learn.
func compileMs(id string, size int) float64 {
	speed := map[string]float64{"worker-a": 1, "worker-b": 2.5, "worker-c": 6}[id]
	return speed * (20 + float64(size)/1000)
}

// step makes one decision and feeds its outcome back, returning the choice.
func step(t *testing.T, s StatefulScheduler, reg *registry.InMemoryRegistry, task int) string {
	t.Helper()
	size := 2000 + (task*7919)%60000
	ctx := TaskContext{TaskID: fmt.Sprintf("task-%d", task), SourceSizeBytes: size, SourceFilename: "x.cpp"}
	w, _, err := SelectWith(s, pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "", ctx)
	if err != nil {
		t.Fatal(err)
	}
	ms := compileMs(w.ID, size)
	// HEFT reads the registry's average compile time, kept by DecrementTasks.
	if err := reg.IncrementTasks(w.ID); err != nil {
		t.Fatal(err)
	}
	reg.DecrementTasks(w.ID, true, time.Duration(ms)*time.Millisecond)
	if learner, ok := s.(LearningScheduler); ok {
		learner.RecordOutcome(w.ID, -math.Log1p(ms)/math.Log1p(120000), true, ctx)
	}
	return w.ID
}

// roundTrip saves s, passes the state through JSON as the coordinator
// database does, and loads it into fresh.
func roundTrip(t *testing.T, s, fresh StatefulScheduler) {
	t.Helper()
	st, err := s.SaveState()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var decoded LearnerState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := fresh.LoadState(decoded); err != nil {
		t.Fatal(err)
	}
}

func TestLearnerState_RestoredLearnerDecidesAsBefore(t *testing.T) {
	for _, l := range learnersUnderTest() {
		t.Run(l.name, func(t *testing.T) {
			reg := newRegistryWithWorkers(t, 3)
			original := l.make(reg)
			for i := 0; i < 60; i++ {
				step(t, original, reg, i)
			}

			restored := l.make(reg) // the coordinator restarted
			roundTrip(t, original, restored)

			// Both continue with identical inputs; every decision must match.
			for i := 60; i < 90; i++ {
				a, b := step(t, original, reg, i), step(t, restored, reg, i)
				if a != b {
					t.Fatalf("decision %d: original chose %s, restored chose %s", i, a, b)
				}
			}
		})
	}
}

func TestLearnerState_ColdLearnerDiffers(t *testing.T) {
	// The guard for the test above: it is only meaningful if a learner
	// that lost its state would decide differently.
	reg := newRegistryWithWorkers(t, 3)
	trained := NewEWMAScheduler(EWMAConfig{Registry: reg})
	for i := 0; i < 60; i++ {
		step(t, trained, reg, i)
	}
	cold := NewEWMAScheduler(EWMAConfig{Registry: reg})
	differs := false
	for i := 60; i < 90; i++ {
		if step(t, trained, reg, i) != step(t, cold, reg, i) {
			differs = true
		}
	}
	if !differs {
		t.Fatal("a cold learner decides like a trained one; the round-trip test proves nothing")
	}
}

func TestLearnerState_LinUCBScoresExactly(t *testing.T) {
	reg := newRegistryWithWorkers(t, 3)
	original := NewLinUCBScheduler(LinUCBConfig{Registry: reg})
	for i := 0; i < 40; i++ {
		step(t, original, reg, i)
	}
	restored := NewLinUCBScheduler(LinUCBConfig{Registry: reg})
	roundTrip(t, original, restored)

	w, _ := reg.Get("worker-b")
	x := original.featureVector(w, pb.Architecture_ARCH_X86_64, TaskContext{SourceSizeBytes: 12345, SourceFilename: "a.cpp"})
	for _, id := range []string{"worker-a", "worker-b", "worker-c"} {
		m1, b1 := original.score(id, x)
		m2, b2 := restored.score(id, x)
		if m1 != m2 || b1 != b2 {
			t.Fatalf("%s: score %v+%v before, %v+%v after restore", id, m1, b1, m2, b2)
		}
	}
}

func TestLearnerState_Incompatible(t *testing.T) {
	reg := newRegistryWithWorkers(t, 2)
	full := NewLinUCBScheduler(LinUCBConfig{Registry: reg})
	for i := 0; i < 10; i++ {
		step(t, full, reg, i)
	}
	st, err := full.SaveState()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		into  StatefulScheduler
		state func() LearnerState
	}{
		{"other feature set", NewLinUCBScheduler(LinUCBConfig{Registry: reg, FeatureSet: "compact"}), func() LearnerState { return st }},
		{"other discount scheme", NewLinUCBScheduler(LinUCBConfig{Registry: reg, Discount: 0.9, DiscountMode: DiscountModeArm}), func() LearnerState { return st }},
		{"other algorithm", NewEWMAScheduler(EWMAConfig{Registry: reg}), func() LearnerState { return st }},
		{"future format", NewLinUCBScheduler(LinUCBConfig{Registry: reg}), func() LearnerState { s := st; s.Format = 99; return s }},
		{"malformed arm", NewLinUCBScheduler(LinUCBConfig{Registry: reg}), func() LearnerState {
			s := st
			s.Data = json.RawMessage(`{"arms":{"worker-a":{"a":[1,2],"a_inv":[1],"b":[0]}}}`)
			return s
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.into.LoadState(tt.state()); !errors.Is(err, ErrStateIncompatible) {
				t.Fatalf("err = %v, want ErrStateIncompatible", err)
			}
		})
	}

	// Alpha only tunes decisions: a state learned with another alpha loads.
	if err := NewLinUCBScheduler(LinUCBConfig{Registry: reg, Alpha: 2}).LoadState(st); err != nil {
		t.Fatalf("alpha change rejected the state: %v", err)
	}
}

func TestLearnerState_WarmStartIsNotRepeated(t *testing.T) {
	// The dispatch counter is part of the state: a restart must not send
	// the learner back into its warm-start phase.
	reg := newRegistryWithWorkers(t, 3)
	s := NewLinUCBScheduler(LinUCBConfig{Registry: reg, WarmStartTasks: 20})
	for i := 0; i < 30; i++ {
		step(t, s, reg, i)
	}
	restored := NewLinUCBScheduler(LinUCBConfig{Registry: reg, WarmStartTasks: 20})
	roundTrip(t, s, restored)
	_, info, err := restored.SelectWithDispatchInfo(pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "", TaskContext{TaskID: "next", SourceSizeBytes: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if info.WasExploration && info.QValueAtDispatch == 0 {
		t.Fatal("restored learner restarted its warm start")
	}
	if got := restored.totalDispatches; got != 31 {
		t.Fatalf("dispatch counter = %d, want 31 (30 restored + this one)", got)
	}
}

func TestLearnerState_ResetForgetsEverything(t *testing.T) {
	for _, l := range learnersUnderTest() {
		t.Run(l.name, func(t *testing.T) {
			reg := newRegistryWithWorkers(t, 3)
			cold, _ := l.make(reg).SaveState()
			s := l.make(reg)
			for i := 0; i < 40; i++ {
				step(t, s, reg, i)
			}
			s.ResetState()
			after, err := s.SaveState()
			if err != nil {
				t.Fatal(err)
			}
			if string(after.Data) != string(cold.Data) {
				t.Fatalf("after reset:\n%s\nwant the cold state:\n%s", after.Data, cold.Data)
			}
		})
	}
}
