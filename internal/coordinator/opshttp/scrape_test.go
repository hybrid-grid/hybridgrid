package opshttp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServer_MetricsRunsBeforeScrape(t *testing.T) {
	tests := []struct {
		name      string
		hook      bool
		wantCalls int
	}{
		{"hook runs once per scrape", true, 2},
		{"no hook is fine", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			s := &Server{}
			if tt.hook {
				s.BeforeScrape = func() { calls++ }
			}
			h := s.Handler()
			for i := 0; i < 2; i++ {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("GET /metrics = %d, want 200", rec.Code)
				}
			}
			if calls != tt.wantCalls {
				t.Fatalf("BeforeScrape calls = %d, want %d", calls, tt.wantCalls)
			}
		})
	}
}
