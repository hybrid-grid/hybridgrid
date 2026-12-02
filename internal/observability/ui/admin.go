package ui

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// resetConfirmation must accompany a reset request: the dashboard asks the
// user to type it, so a stray click or replayed request deletes nothing.
const resetConfirmation = "RESET"

// DataGroup is one group of stored data on the Settings page.
type DataGroup struct {
	ID        string           `json:"id"`
	Available bool             `json:"available"`
	Stats     map[string]int64 `json:"stats"`
	Note      string           `json:"note,omitempty"`
}

// DataInfo is GET /api/v1/admin/data.
type DataInfo struct {
	DatabasePath  string      `json:"database_path"`
	DatabaseBytes int64       `json:"database_bytes"`
	Groups        []DataGroup `json:"groups"`
}

func (s *Server) handleDataInfo(w http.ResponseWriter, r *http.Request) {
	resp, err := s.client.GetDataInfo(r.Context(), &pb.GetDataInfoRequest{AuthToken: s.config.AuthToken})
	if err != nil {
		respondGRPCError(w, err)
		return
	}
	out := DataInfo{DatabasePath: resp.GetDatabasePath(), DatabaseBytes: resp.GetDatabaseBytes(), Groups: []DataGroup{}}
	for _, g := range resp.GetGroups() {
		stats := g.GetStats()
		if stats == nil {
			stats = map[string]int64{}
		}
		out.Groups = append(out.Groups, DataGroup{ID: g.GetId(), Available: g.GetAvailable(), Stats: stats, Note: g.GetNote()})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

type resetRequest struct {
	Groups  []string `json:"groups"`
	Confirm string   `json:"confirm"`
}

func (s *Server) handleDataReset(w http.ResponseWriter, r *http.Request) {
	var req resetRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.Confirm != resetConfirmation {
		http.Error(w, `confirm must be "RESET"`, http.StatusBadRequest)
		return
	}
	resp, err := s.client.ResetData(r.Context(), &pb.ResetDataRequest{AuthToken: s.config.AuthToken, Groups: req.Groups})
	if err != nil {
		respondGRPCError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string][]string{"groups": resp.GetGroups()})
}

func (s *Server) handleRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	resp, err := s.client.GetRuntimeSettings(r.Context(), &pb.GetRuntimeSettingsRequest{AuthToken: s.config.AuthToken})
	writeRuntimeSettings(w, resp, err)
}

func (s *Server) handleSetRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
		return
	}
	var input struct {
		Scheduler   string          `json:"scheduler"`
		UsagePolicy json.RawMessage `json:"usage_policy"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF || len(input.UsagePolicy) == 0 {
		http.Error(w, "invalid runtime settings JSON", http.StatusBadRequest)
		return
	}
	req := &pb.SetRuntimeSettingsRequest{AuthToken: s.config.AuthToken, Scheduler: input.Scheduler}
	if string(input.UsagePolicy) != "null" {
		req.UsagePolicy = &pb.WorkerUsagePolicy{}
		if err := protojson.Unmarshal(input.UsagePolicy, req.UsagePolicy); err != nil {
			http.Error(w, "invalid worker CPU policy", http.StatusBadRequest)
			return
		}
	}
	resp, err := s.client.SetRuntimeSettings(r.Context(), req)
	writeRuntimeSettings(w, resp, err)
}

func writeRuntimeSettings(w http.ResponseWriter, response *pb.RuntimeSettings, err error) {
	if err != nil {
		respondGRPCError(w, err)
		return
	}
	body, err := (protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}).Marshal(response)
	if err != nil {
		http.Error(w, "failed to encode runtime settings", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}
