package server

import (
	"encoding/json"
	"testing"
	"time"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/registry"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
)

func ewmaServer(t *testing.T) *Server {
	t.Helper()
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second, SchedulerType: "ewma"})
	for _, id := range []string{"w1", "w2"} {
		if err := s.registry.Add(&registry.WorkerInfo{
			ID: id, Address: "127.0.0.1:1", MaxParallel: 4,
			Capabilities: &pb.WorkerCapabilities{WorkerId: id, CpuCores: 4, NativeArch: pb.Architecture_ARCH_X86_64, Cpp: &pb.CppCapability{Compilers: []string{"gcc"}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// teach feeds the server's learner outcomes where w1 is fast and w2 slow.
func teach(t *testing.T, s *Server, n int) {
	t.Helper()
	learner := s.scheduler.(scheduler.LearningScheduler)
	for i := 0; i < n; i++ {
		ctx := scheduler.TaskContext{TaskID: "t" + time.Now().Format("150405.000000000") + string(rune('a'+i%26)), SourceSizeBytes: 4000}
		w, _, err := scheduler.SelectWith(learner, pb.BuildType_BUILD_TYPE_CPP, pb.Architecture_ARCH_X86_64, "", ctx)
		if err != nil {
			t.Fatal(err)
		}
		reward := -0.3
		if w.ID == "w2" {
			reward = -0.9
		}
		learner.RecordOutcome(w.ID, reward, true, ctx)
		s.learnerUpdates++
	}
}

func learnedData(t *testing.T, s *Server) string {
	t.Helper()
	st, err := s.scheduler.(scheduler.StatefulScheduler).SaveState()
	if err != nil {
		t.Fatal(err)
	}
	return string(st.Data)
}

func TestLearnerPersistence_SurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := ewmaServer(t)
	if err := first.EnableLearnerPersistence(db, "ewma"); err != nil {
		t.Fatal(err)
	}
	teach(t, first, 30)
	learned := learnedData(t, first)
	first.Stop() // saves the final state
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = store.Open(dir) // the coordinator restarts
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	second := ewmaServer(t)
	if got := learnedData(t, second); got == learned {
		t.Fatal("setup: a fresh learner already equals the trained one")
	}
	if err := second.EnableLearnerPersistence(db, "ewma"); err != nil {
		t.Fatal(err)
	}
	if got := learnedData(t, second); got != learned {
		t.Fatalf("restored state differs:\n got %s\nwant %s", got, learned)
	}
	if n := second.learnerUpdates; n != 30 {
		t.Fatalf("outcome count = %d after restart, want the 30 learned before", n)
	}
	second.Stop()
}

func TestLearnerPersistence_BadStateStartsCold(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, raw := range map[string]string{
		"unreadable":    "{not json",
		"other learner": mustJSON(t, scheduler.LearnerState{Format: scheduler.StateFormat, Kind: "linucb", Data: json.RawMessage(`{}`)}),
	} {
		t.Run(name, func(t *testing.T) {
			if err := db.Put(store.BucketLearner, "ewma", []byte(raw)); err != nil {
				t.Fatal(err)
			}
			s := ewmaServer(t)
			if err := s.EnableLearnerPersistence(db, "ewma"); err != nil {
				t.Fatalf("a bad saved state must not stop the coordinator: %v", err)
			}
			s.Stop()
		})
	}
}

func TestLearnerPersistence_NonLearningSchedulerIgnored(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(Config{Port: 0, HeartbeatTTL: 30 * time.Second, SchedulerType: "leastloaded"})
	if err := s.EnableLearnerPersistence(db, "leastloaded"); err != nil || s.learner != nil {
		t.Fatalf("err=%v learner=%v, want nothing enabled", err, s.learner)
	}
	s.Stop()
	if _, err := db.Get(store.BucketLearner, "leastloaded"); err == nil {
		t.Fatal("state saved for a scheduler that does not learn")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
