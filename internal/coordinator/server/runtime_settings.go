package server

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/scheduler"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
)

const runtimeSettingsKey = "active"

type schedulerSelection struct {
	sched   scheduler.Scheduler
	name    string
	params  string
	updates *int64
	learner *learnerPersistence
}

type runtimeSelection struct {
	scheduler schedulerSelection
	policy    *pb.WorkerUsagePolicy
}

type runtimeSettings struct {
	current      atomic.Pointer[runtimeSelection]
	mu           sync.Mutex
	closed       bool
	db           LearnerStore
	learnerStore LearnerStore
	schedulers   map[string]schedulerSelection
}

func (s *Server) startupScheduler() schedulerSelection {
	name := s.config.SchedulerType
	if name == "" {
		name = "leastloaded"
	}
	if name == "external" {
		if _, ok := s.scheduler.(*scheduler.PluginScheduler); !ok {
			name = "leastloaded"
		}
	}
	return schedulerSelection{s.scheduler, name, s.schedulerParams, &s.learnerUpdates, s.learner}
}

func (s *Server) activeScheduler() schedulerSelection {
	if current := s.runtime.current.Load(); current != nil {
		return current.scheduler
	}
	return s.startupScheduler()
}

func (s *Server) schedulerChoices() []string {
	names := []string{"leastloaded", "simple", "p2c", "epsilon-greedy", "linucb", "hybrid-linucb", "hybrid-linucb-d", "heft", "icecc-fastest", "sed", "ewma"}
	if s.config.SizeThreshold > 0 {
		names = append(names, "p90", "sed-p90")
	}
	if s.config.SchedulerPluginAddr != "" {
		names = append(names, "external")
	}
	return names
}

func (s *Server) usagePolicy() *pb.WorkerUsagePolicy {
	if current := s.runtime.current.Load(); current != nil && current.policy != nil {
		return proto.CloneOf(current.policy)
	}
	return nil
}

// RuntimeSettings returns one consistent snapshot of the selected settings.
func (s *Server) RuntimeSettings() *pb.RuntimeSettings {
	out := &pb.RuntimeSettings{Schedulers: s.schedulerChoices(), Persistent: s.runtime.db != nil}
	if current := s.runtime.current.Load(); current != nil {
		out.Scheduler = current.scheduler.name
		if current.policy != nil {
			out.UsagePolicy = proto.CloneOf(current.policy)
		}
	} else {
		out.Scheduler = s.startupScheduler().name
	}
	return out
}

func validateUsagePolicy(policy *pb.WorkerUsagePolicy) error {
	limit, resume := policy.GetLimitPercent(), policy.GetResumePercent()
	if math.IsNaN(limit) || limit < 0 || limit > 100 {
		return status.Error(codes.InvalidArgument, "CPU limit must be between 0 and 100")
	}
	if math.IsNaN(resume) || resume < 0 || (resume != 0 && resume >= limit) {
		return status.Error(codes.InvalidArgument, "resume threshold must be zero (automatic) or below the CPU limit")
	}
	return nil
}

// SetRuntimeSettings publishes the scheduler and worker policy together,
// after validation and durable storage when a database is configured.
func (s *Server) SetRuntimeSettings(name string, policy *pb.WorkerUsagePolicy) (*pb.RuntimeSettings, error) {
	settings := &s.runtime
	settings.mu.Lock()
	defer settings.mu.Unlock()
	if settings.closed {
		return nil, status.Error(codes.Unavailable, "coordinator is stopping")
	}
	if !slices.Contains(s.schedulerChoices(), name) {
		return nil, status.Errorf(codes.InvalidArgument, "scheduler %q is unavailable", name)
	}
	if err := validateUsagePolicy(policy); err != nil {
		return nil, err
	}
	if policy != nil {
		policy = proto.CloneOf(policy)
	}
	selection := s.startupScheduler()
	add := false
	if name != selection.name {
		var exists bool
		selection, exists = settings.schedulers[name]
		add = !exists
		if add {
			cfg := s.config
			cfg.SchedulerType = name
			sched := newScheduler(cfg, s.schedulerView, s.circuitManager)
			if name == "external" {
				if _, ok := sched.(*scheduler.PluginScheduler); !ok {
					return nil, status.Error(codes.Unavailable, "external scheduler is unavailable")
				}
			}
			selection = schedulerSelection{sched: sched, name: name, params: describeScheduler(cfg, sched), updates: new(int64)}
			if stateful, ok := sched.(scheduler.StatefulScheduler); ok && settings.learnerStore != nil {
				p, err := prepareLearnerPersistence(stateful, settings.learnerStore, name, selection.updates)
				if err != nil {
					return nil, status.Errorf(codes.Internal, "failed to load scheduler state: %v", err)
				}
				selection.learner = p
			}
		}
	}
	if settings.db != nil {
		data, err := proto.Marshal(&pb.RuntimeSettings{Scheduler: name, UsagePolicy: policy})
		if err != nil {
			return nil, status.Errorf(codes.Internal, "failed to encode runtime settings: %v", err)
		}
		if err := settings.db.Put(store.BucketSettings, runtimeSettingsKey, data); err != nil {
			if plugin, ok := selection.sched.(*scheduler.PluginScheduler); ok && add {
				plugin.Close()
			}
			return nil, status.Errorf(codes.Internal, "failed to save runtime settings: %v", err)
		}
	}
	if add {
		if settings.schedulers == nil {
			settings.schedulers = make(map[string]schedulerSelection)
		}
		settings.schedulers[name] = selection
		if p := selection.learner; p != nil {
			go p.loop(p.updates)
		}
	}
	settings.current.Store(&runtimeSelection{scheduler: selection, policy: policy})
	if s.telemetry != nil {
		s.telemetry.SetScheduler(selection.name, selection.params)
	}
	s.signalDispatchCapacity()
	return s.RuntimeSettings(), nil
}

// EnableRuntimeSettings restores dashboard settings before the server starts.
func (s *Server) EnableRuntimeSettings(db LearnerStore) error {
	s.runtime.db = db
	data, err := db.Get(store.BucketSettings, runtimeSettingsKey)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to read runtime settings: %w", err)
	}
	var saved pb.RuntimeSettings
	if err := proto.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("failed to decode runtime settings: %w", err)
	}
	name := saved.GetScheduler()
	if !slices.Contains(s.schedulerChoices(), name) {
		name = s.startupScheduler().name
	}
	_, err = s.SetRuntimeSettings(name, saved.GetUsagePolicy())
	if name == "external" && status.Code(err) == codes.Unavailable {
		log.Warn().Err(err).Msg("Saved external scheduler is unavailable; restoring CPU policy with the startup scheduler")
		_, err = s.SetRuntimeSettings(s.startupScheduler().name, saved.GetUsagePolicy())
	}
	return err
}

func (s *Server) closeRuntimeSettings() {
	s.runtime.mu.Lock()
	defer s.runtime.mu.Unlock()
	if s.runtime.closed {
		return
	}
	s.runtime.closed = true
	for _, selection := range s.runtime.schedulers {
		if selection.learner != nil {
			selection.learner.close()
		}
		if plugin, ok := selection.sched.(*scheduler.PluginScheduler); ok {
			plugin.Close()
		}
	}
}
