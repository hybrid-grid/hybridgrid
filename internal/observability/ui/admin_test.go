package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/h3nr1-d14z/hybridgrid/internal/telemetry"
)

func TestAdminData_ReportsHistory(t *testing.T) {
	store := telemetry.NewStore()
	store.RecordTask(&telemetry.TaskInfo{ID: "t1", BuildID: "b1", Status: "completed"})
	ui, _, _, cleanup := setupServer(t, nil, store)
	defer cleanup()

	rec := httptest.NewRecorder()
	ui.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/data", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var info DataInfo
	if err := json.NewDecoder(rec.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if len(info.Groups) != 4 || info.Groups[0].ID != "history" || info.Groups[0].Stats["builds"] != 1 {
		t.Fatalf("info = %+v", info)
	}
}

func TestAdminReset(t *testing.T) {
	post := func(ui *Server, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		ui.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/reset", strings.NewReader(body)))
		return rec
	}
	store := telemetry.NewStore()
	store.RecordTask(&telemetry.TaskInfo{ID: "t1", BuildID: "b1", Status: "completed"})
	ui, _, _, cleanup := setupServer(t, nil, store)
	defer cleanup()

	for name, body := range map[string]string{
		"no confirmation":    `{"groups":["history"]}`,
		"wrong confirmation": `{"groups":["history"],"confirm":"yes"}`,
		"not JSON":           `history`,
	} {
		if rec := post(ui, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if rec := post(ui, `{"groups":["everything"],"confirm":"RESET"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown group: status %d, want 400", rec.Code)
	}
	if _, tasks := store.Counts(); tasks != 1 {
		t.Fatal("a rejected request deleted data")
	}

	rec := post(ui, `{"groups":["history"],"confirm":"RESET"}`)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"history"`)) {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	if builds, tasks := store.Counts(); builds != 0 || tasks != 0 {
		t.Fatal("history not reset")
	}
	// Open dashboards are told, and the replay ring forgets old frames.
	waitFor(t, 2*time.Second, func() bool { return len(ui.hub.GetRecentEvents()) == 0 })
}
