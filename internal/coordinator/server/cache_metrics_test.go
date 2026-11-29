package server

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
)

// cacheCounters reads the hit and miss counter values back through a
// registry, the way a /metrics scrape would see them.
func cacheCounters(t *testing.T, reg *prometheus.Registry) (hits, misses float64) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, mf := range families {
		for _, m := range mf.GetMetric() {
			switch mf.GetName() {
			case "hybridgrid_cache_hits_total":
				hits = m.GetCounter().GetValue()
			case "hybridgrid_cache_misses_total":
				misses = m.GetCounter().GetValue()
			}
		}
	}
	return hits, misses
}

func TestServer_SyncCacheMetrics(t *testing.T) {
	srv := New(Config{HeartbeatTTL: time.Minute})
	defer srv.Stop()

	m := metrics.New()
	reg := prometheus.NewRegistry()
	m.Register(reg)

	steps := []struct {
		name         string
		addHits      int64
		addMisses    int64
		wantH, wantM float64
	}{
		{"nothing recorded", 0, 0, 0, 0},
		{"client-reported hits", 5, 0, 5, 0},
		{"misses from compiles", 0, 7, 5, 7},
		{"idle scrape does not double count", 0, 0, 5, 7},
		{"both move", 2, 3, 7, 10},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			atomic.AddInt64(&srv.cacheHits, st.addHits)
			atomic.AddInt64(&srv.cacheMisses, st.addMisses)
			srv.syncCacheMetricsTo(m)
			gotH, gotM := cacheCounters(t, reg)
			if gotH != st.wantH || gotM != st.wantM {
				t.Fatalf("counters = hits %v misses %v, want hits %v misses %v", gotH, gotM, st.wantH, st.wantM)
			}
		})
	}
}
