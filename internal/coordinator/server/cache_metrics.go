package server

import (
	"sync/atomic"

	"github.com/h3nr1-d14z/hybridgrid/internal/observability/metrics"
)

// SyncCacheMetrics brings the Prometheus cache counters
// (hybridgrid_cache_hits_total / hybridgrid_cache_misses_total) up to the
// coordinator's own hit and miss totals, the ones the dashboard reads.
//
// Hits are mostly reported by clients (ReportCacheHit) after a hit in their
// local cache, and misses are counted by every compile entry point, so the
// atomic counters are the single source of truth. Mirroring their deltas at
// scrape time keeps /metrics consistent with the dashboard without touching
// each of those call sites. The counters internal/cache records on a Store
// only ever move inside the short-lived client process, which
// exposes no /metrics endpoint.
func (s *Server) SyncCacheMetrics() {
	s.syncCacheMetricsTo(metrics.Default())
}

func (s *Server) syncCacheMetricsTo(m *metrics.Metrics) {
	s.cacheMetricsMu.Lock()
	defer s.cacheMetricsMu.Unlock()

	hits := atomic.LoadInt64(&s.cacheHits)
	if d := hits - s.syncedCacheHits; d > 0 {
		m.CacheHits.Add(float64(d))
		s.syncedCacheHits = hits
	}
	misses := atomic.LoadInt64(&s.cacheMisses)
	if d := misses - s.syncedCacheMisses; d > 0 {
		m.CacheMisses.Add(float64(d))
		s.syncedCacheMisses = misses
	}
}
