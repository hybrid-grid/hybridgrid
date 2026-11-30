package server

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/artifacts"
	"github.com/h3nr1-d14z/hybridgrid/internal/blobcache"
	"github.com/h3nr1-d14z/hybridgrid/internal/coordinator/store"
	"github.com/h3nr1-d14z/hybridgrid/internal/telemetry"
)

// adminFixture is a coordinator holding data in every group.
type adminFixture struct {
	srv   *Server
	svc   *telemetry.Service
	tele  *telemetry.Store
	db    *store.Store
	cache *blobcache.Cache
}

func newAdminFixture(t *testing.T) *adminFixture {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := ewmaServer(t)
	t.Cleanup(srv.Stop)
	if err := srv.EnableLearnerPersistence(db, "ewma"); err != nil {
		t.Fatal(err)
	}
	if err := srv.EnableHistoryPersistence(db); err != nil {
		t.Fatal(err)
	}
	srv.SetDatabase(db)
	art, err := artifacts.New(artifacts.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetArtifactStore(art)
	results, err := blobcache.New(blobcache.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetResultCache(results)
	gradle, err := blobcache.New(blobcache.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv.RegisterCache("gradle", gradle)

	tele := telemetry.NewStore()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); tele.WaitPersistLoop() })
	if err := tele.EnableDB(ctx, db); err != nil {
		t.Fatal(err)
	}
	svc := telemetry.NewService(tele, srv.NewStatsProvider())
	svc.SetDataAdmin(srv)

	// Data in every group.
	tele.RecordTask(&telemetry.TaskInfo{ID: "t1", BuildID: "b1", Status: "completed", StartedAtMs: 1})
	srv.console.Put("t1", "compiled", "")
	atomic.StoreInt64(&srv.totalTasks, 9)
	teach(t, srv, 12)
	if _, err := art.Put("b1", "app", "client", strings.NewReader("bin"), nil); err != nil {
		t.Fatal(err)
	}
	if err := results.Put("key1", strings.NewReader("result")); err != nil {
		t.Fatal(err)
	}
	if err := gradle.Put("key2", strings.NewReader("gradle")); err != nil {
		t.Fatal(err)
	}
	srv.setFlutterCache("f1", &pb.BuildResponse{Status: pb.TaskStatus_STATUS_COMPLETED})
	return &adminFixture{srv: srv, svc: svc, tele: tele, db: db, cache: results}
}

func (f *adminFixture) info(t *testing.T) map[string]*pb.DataGroup {
	t.Helper()
	resp, err := f.svc.GetDataInfo(context.Background(), &pb.GetDataInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*pb.DataGroup{}
	for _, g := range resp.Groups {
		out[g.Id] = g
	}
	if resp.DatabasePath == "" || resp.DatabaseBytes == 0 {
		t.Fatalf("database not reported: %q %d", resp.DatabasePath, resp.DatabaseBytes)
	}
	return out
}

func (f *adminFixture) reset(t *testing.T, groups ...string) {
	t.Helper()
	resp, err := f.svc.ResetData(context.Background(), &pb.ResetDataRequest{Groups: groups})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Groups) != len(groups) {
		t.Fatalf("reset %v, want %v", resp.Groups, groups)
	}
}

func TestDataInfo_ReportsEveryGroup(t *testing.T) {
	f := newAdminFixture(t)
	g := f.info(t)
	if s := g["history"].Stats; s["builds"] != 1 || s["tasks"] != 1 || s["console_tasks"] != 1 || s["total_tasks"] != 9 {
		t.Fatalf("history = %v", s)
	}
	if !g["learner"].Available || g["learner"].Note != "ewma" || g["learner"].Stats["outcomes"] != 12 {
		t.Fatalf("learner = %+v", g["learner"])
	}
	if s := g["artifacts"].Stats; s["builds"] != 1 || s["files"] != 1 || s["bytes"] != 3 {
		t.Fatalf("artifacts = %v", s)
	}
	if s := g["caches"].Stats; s["results_entries"] != 1 || s["gradle_entries"] != 1 || s["flutter_entries"] != 1 || s["entries"] != 3 {
		t.Fatalf("caches = %v", s)
	}
}

func TestResetData_EachGroupClearsOnlyItself(t *testing.T) {
	t.Run("history", func(t *testing.T) {
		f := newAdminFixture(t)
		f.reset(t, telemetry.DataHistory)
		g := f.info(t)
		if s := g["history"].Stats; s["builds"] != 0 || s["tasks"] != 0 || s["console_tasks"] != 0 || s["total_tasks"] != 0 {
			t.Fatalf("history after reset = %v", s)
		}
		if n, _ := f.db.Count(store.BucketConsole); n != 0 {
			t.Fatal("console output left in the database")
		}
		if g["learner"].Stats["outcomes"] != 12 || g["artifacts"].Stats["files"] != 1 || g["caches"].Stats["entries"] != 3 {
			t.Fatal("resetting history touched another group")
		}
	})
	t.Run("learner", func(t *testing.T) {
		f := newAdminFixture(t)
		f.reset(t, telemetry.DataLearner)
		learned := learnedData(t, f.srv)
		cold := learnedData(t, ewmaServer(t))
		if learned != cold {
			t.Fatalf("learner not reset: %s", learned)
		}
		raw, err := f.db.Get(store.BucketLearner, "ewma")
		if err != nil || !strings.Contains(string(raw), `"counts":{}`) {
			t.Fatalf("saved learner state not reset: %s %v", raw, err)
		}
		if f.info(t)["history"].Stats["tasks"] != 1 {
			t.Fatal("resetting the learner touched the history")
		}
	})
	t.Run("artifacts", func(t *testing.T) {
		f := newAdminFixture(t)
		f.reset(t, telemetry.DataArtifacts)
		if s := f.info(t)["artifacts"].Stats; s["files"] != 0 {
			t.Fatalf("artifacts after reset = %v", s)
		}
	})
	t.Run("caches", func(t *testing.T) {
		f := newAdminFixture(t)
		f.reset(t, telemetry.DataCaches)
		if s := f.info(t)["caches"].Stats; s["entries"] != 0 || s["bytes"] != 0 {
			t.Fatalf("caches after reset = %v", s)
		}
		if f.cache.Has("key1") {
			t.Fatal("result cache entry survived")
		}
	})
	t.Run("everything", func(t *testing.T) {
		f := newAdminFixture(t)
		f.reset(t, telemetry.DataGroups...)
		g := f.info(t)
		if g["history"].Stats["tasks"] != 0 || g["artifacts"].Stats["files"] != 0 || g["caches"].Stats["entries"] != 0 || g["learner"].Stats["outcomes"] != 0 {
			t.Fatalf("after full reset: %+v", g)
		}
	})
}

func TestResetData_RejectsUnknownGroups(t *testing.T) {
	f := newAdminFixture(t)
	for _, groups := range [][]string{nil, {"everything"}, {"history", "cache"}} {
		_, err := f.svc.ResetData(context.Background(), &pb.ResetDataRequest{Groups: groups})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("groups %v: err = %v, want InvalidArgument", groups, err)
		}
	}
	if f.info(t)["history"].Stats["tasks"] != 1 {
		t.Fatal("a rejected request deleted data")
	}
}
