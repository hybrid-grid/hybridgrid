package scheduler

import (
	"errors"
	"testing"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/metrics"
)

func TestRTTFeature_SeparatesNetworkClasses(t *testing.T) {
	lan, wifi, vpn := rttFeature(0.5), rttFeature(5), rttFeature(50)
	if !(0 < lan && lan < wifi && wifi < vpn && vpn < 1) {
		t.Fatalf("0.5/5/50 ms -> %.3f/%.3f/%.3f, want increasing within (0, 1)", lan, wifi, vpn)
	}
	// The old linear /100 scaling put every LAN worker within 0.02 of each
	// other; the log scale must spread 0.3 ms and 2 ms by far more.
	if rttFeature(2)-rttFeature(0.3) < 0.15 {
		t.Fatalf("LAN latencies barely separated: %.3f vs %.3f", rttFeature(0.3), rttFeature(2))
	}
	if rttFeature(10_000) != 1 || rttFeature(-1) != 0 {
		t.Fatal("feature not clamped to [0, 1]")
	}
}

func TestLinUCB_LatencyFeatureFollowsTheSharedTracker(t *testing.T) {
	reg := newRegistryWithWorkers(t, 2)
	lt := metrics.NewLatencyTracker()
	s := NewLinUCBScheduler(LinUCBConfig{Registry: reg, LatencyTracker: lt})
	a, _ := reg.Get("worker-a")
	b, _ := reg.Get("worker-b")
	feature := func(id string) float64 {
		w := a
		if id == "worker-b" {
			w = b
		}
		return s.featureVector(w, pb.Architecture_ARCH_X86_64, TaskContext{}).AtVec(8)
	}
	if feature("worker-a") != feature("worker-b") {
		t.Fatal("unmeasured workers differ")
	}
	lt.Record("worker-a", 0.4)
	lt.Record("worker-b", 30)
	if !(feature("worker-a") < feature("worker-b")) {
		t.Fatalf("feature [8]: a=%.3f b=%.3f; the slower link must be larger", feature("worker-a"), feature("worker-b"))
	}
}

func TestLinUCB_StateFromConstantLatencyFeatureIsNotLoaded(t *testing.T) {
	reg := newRegistryWithWorkers(t, 2)
	s := NewLinUCBScheduler(LinUCBConfig{Registry: reg})
	for i := 0; i < 5; i++ {
		step(t, s, reg, i)
	}
	st, err := s.SaveState()
	if err != nil {
		t.Fatal(err)
	}
	// A state saved before the feature revision carried no revision.
	st.Compat = "dim=12 features=full reward_center=none discount=none"
	if err := NewLinUCBScheduler(LinUCBConfig{Registry: reg}).LoadState(st); !errors.Is(err, ErrStateIncompatible) {
		t.Fatalf("err = %v, want ErrStateIncompatible", err)
	}
}
