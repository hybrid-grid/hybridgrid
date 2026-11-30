package telemetry

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// Data groups the dashboard can inspect and reset.
const (
	// DataHistory is the build/task history, console output, running
	// totals, recent events and worker usage charts.
	DataHistory = "history"
	// DataLearner is what a learning scheduler has learned.
	DataLearner = "learner"
	// DataArtifacts are the build outputs published to the coordinator.
	DataArtifacts = "artifacts"
	// DataCaches are the coordinator's result caches (rustc/tsc results,
	// Gradle remote cache, dependency layers, Flutter/Unity results).
	DataCaches = "caches"
)

// DataGroups lists the groups in display order.
var DataGroups = []string{DataHistory, DataLearner, DataArtifacts, DataCaches}

// DataGroupInfo describes one group the coordinator keeps.
type DataGroupInfo struct {
	ID        string
	Available bool
	Stats     map[string]int64
	Note      string
}

// DataAdmin is the coordinator's side of data management. The task history
// itself lives in this package's Store and is handled here.
type DataAdmin interface {
	// DataInfo describes every group the coordinator holds data for.
	DataInfo() []DataGroupInfo
	// ResetData deletes one group's coordinator-side data.
	ResetData(group string) error
	// Database reports the coordinator database file, empty when disabled.
	Database() (path string, bytes int64)
}

// SetDataAdmin connects the coordinator's data management.
func (s *Service) SetDataAdmin(a DataAdmin) { s.admin = a }

// GetDataInfo implements the TelemetryService RPC.
func (s *Service) GetDataInfo(_ context.Context, req *pb.GetDataInfoRequest) (*pb.GetDataInfoResponse, error) {
	if err := s.authorize(req.GetAuthToken()); err != nil {
		return nil, err
	}
	byID := map[string]*pb.DataGroup{}
	for _, id := range DataGroups {
		byID[id] = &pb.DataGroup{Id: id, Stats: map[string]int64{}}
	}
	resp := &pb.GetDataInfoResponse{}
	if s.admin != nil {
		for _, g := range s.admin.DataInfo() {
			if dst, ok := byID[g.ID]; ok {
				dst.Available, dst.Note = g.Available, g.Note
				for k, v := range g.Stats {
					dst.Stats[k] = v
				}
			}
		}
		resp.DatabasePath, resp.DatabaseBytes = s.admin.Database()
	}
	// The task history is this service's own.
	h := byID[DataHistory]
	builds, tasks := s.store.Counts()
	h.Available = true
	h.Stats["builds"], h.Stats["tasks"] = int64(builds), int64(tasks)
	h.Stats["usage_samples"] = int64(s.usageSamples())
	for _, id := range DataGroups {
		resp.Groups = append(resp.Groups, byID[id])
	}
	return resp, nil
}

// ResetData implements the TelemetryService RPC: every named group is
// deleted, in memory and in the coordinator database.
func (s *Service) ResetData(_ context.Context, req *pb.ResetDataRequest) (*pb.ResetDataResponse, error) {
	if err := s.authorize(req.GetAuthToken()); err != nil {
		return nil, err
	}
	groups := slices.Compact(slices.Sorted(slices.Values(req.GetGroups())))
	if len(groups) == 0 {
		return nil, status.Error(codes.InvalidArgument, "no data group named")
	}
	for _, g := range groups {
		if !slices.Contains(DataGroups, g) {
			return nil, status.Errorf(codes.InvalidArgument, "unknown data group %q (have %v)", g, DataGroups)
		}
	}
	resp := &pb.ResetDataResponse{}
	for _, g := range groups {
		if g == DataHistory {
			if err := s.store.Clear(); err != nil {
				return resp, status.Errorf(codes.Internal, "failed to reset %s: %v", g, err)
			}
			s.clearUsage()
		}
		if s.admin != nil {
			if err := s.admin.ResetData(g); err != nil {
				return resp, status.Errorf(codes.Internal, "failed to reset %s: %v", g, err)
			}
		}
		resp.Groups = append(resp.Groups, g)
	}
	// Open dashboards refetch what they show.
	payload, _ := json.Marshal(map[string][]string{"groups": resp.Groups})
	s.broadcast(&pb.TelemetryEvent{Type: "data_reset", Timestamp: time.Now().Unix(), PayloadJson: string(payload)})
	return resp, nil
}

func (s *Service) clearUsage() {
	s.usageMu.Lock()
	s.usage = nil
	s.usageMu.Unlock()
}

func (s *Service) usageSamples() int {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	n := 0
	for _, h := range s.usage {
		n += len(h)
	}
	return n
}
