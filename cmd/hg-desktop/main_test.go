package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestService_RequiresConsentBeforePersistingWorker(t *testing.T) {
	dir := t.TempDir()
	cfg, err := loadSettings(dir, workerRole)
	if err != nil {
		t.Fatal(err)
	}
	app := &desktop{role: workerRole, dir: dir, cfg: cfg}
	form := url.Values{
		"action": {"start"}, "coordinator": {"127.0.0.1:9000"},
		"token": {"fake-cluster-token"},
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/service", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp := httptest.NewRecorder()
	app.changeService(resp, req)
	if !strings.Contains(resp.Body.String(), "resource-sharing checkbox") {
		t.Fatalf("missing consent error: %s", resp.Body.String())
	}
	if app.cfg.Enabled || len(app.children) != 0 {
		t.Fatal("unapproved worker was enabled")
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("settings were written: %v", err)
	}
}

func TestControlCenter_RequiresLocalSessionAndRejectsCrossSiteWrite(t *testing.T) {
	host, key, cookie := "127.0.0.1:8080", "example-key", "hgdesktop_test"
	handler := (&desktop{role: workerRole}).routes(host, key, cookie)
	for _, tt := range []struct {
		name   string
		method string
		path   string
		origin string
		host   string
		cookie bool
		want   int
	}{
		{"missing session", http.MethodGet, "/", "", host, false, http.StatusUnauthorized},
		{"invalid host", http.MethodGet, "/?key=example-key", "", "other.example", false, http.StatusForbidden},
		{"session setup", http.MethodGet, "/?key=example-key", "", host, false, http.StatusSeeOther},
		{"protected page", http.MethodGet, "/", "", host, true, http.StatusOK},
		{"settings require session", http.MethodGet, "/api/settings", "", host, false, http.StatusUnauthorized},
		{"settings with session", http.MethodGet, "/api/settings", "", host, true, http.StatusOK},
		{"cross-site write", http.MethodPost, "/service", "https://external.example", host, true, http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "http://"+tt.host+tt.path, nil)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
				req.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			if tt.cookie {
				req.AddCookie(&http.Cookie{Name: cookie, Value: key})
			}
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tt.want {
				t.Errorf("status = %d, want %d", resp.Code, tt.want)
			}
		})
	}
}

func TestService_RejectsSubmittedRole(t *testing.T) {
	dir := t.TempDir()
	app := &desktop{role: workerRole, dir: dir}
	form := url.Values{"action": {"start"}, "role": {"coordinator"}}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/service", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp := httptest.NewRecorder()
	app.changeService(resp, req)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", resp.Code, http.StatusBadRequest)
	}
	if app.role != workerRole || app.cfg.Enabled || len(app.children) != 0 {
		t.Fatal("request changed the worker app's role or enabled a service")
	}
}
