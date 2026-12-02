package telemetry

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// RuntimeAdmin exposes live cluster settings to the telemetry RPCs.
type RuntimeAdmin interface {
	RuntimeSettings() *pb.RuntimeSettings
	SetRuntimeSettings(name string, policy *pb.WorkerUsagePolicy) (*pb.RuntimeSettings, error)
}

func (s *Service) SetScheduler(name, params string) { s.store.SetScheduler(name, params) }

func (s *Service) SetRuntimeAdmin(admin RuntimeAdmin) { s.runtimeAdmin = admin }

func (s *Service) GetRuntimeSettings(_ context.Context, req *pb.GetRuntimeSettingsRequest) (*pb.RuntimeSettings, error) {
	if err := s.authorize(req.GetAuthToken()); err != nil {
		return nil, err
	}
	if s.runtimeAdmin == nil {
		return nil, status.Error(codes.Unimplemented, "runtime settings are unavailable")
	}
	return s.runtimeAdmin.RuntimeSettings(), nil
}

func (s *Service) SetRuntimeSettings(_ context.Context, req *pb.SetRuntimeSettingsRequest) (*pb.RuntimeSettings, error) {
	if err := s.authorize(req.GetAuthToken()); err != nil {
		return nil, err
	}
	if s.runtimeAdmin == nil {
		return nil, status.Error(codes.Unimplemented, "runtime settings are unavailable")
	}
	return s.runtimeAdmin.SetRuntimeSettings(req.GetScheduler(), req.GetUsagePolicy())
}
