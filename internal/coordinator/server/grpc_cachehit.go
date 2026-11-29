package server

import (
	"strings"
	"time"
	"unicode/utf8"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/validation"
)

// Bounds on the per-hit detail of a ReportCacheHit request. The request
// comes from the network, so every dimension is capped: entries beyond the
// cap and entries that fail validation are skipped without failing the
// report (the hit counter still moves by req.Hits).
const (
	// maxCacheHitEntries caps the entries recorded per report. Clients
	// chunk larger batches (see client.ReportCacheHits).
	maxCacheHitEntries = 512
	// maxCacheHitSourceLen caps the source file name (a base name).
	maxCacheHitSourceLen = 255
	// maxCacheHitSavedMs caps the claimed time saved per hit at one day, so
	// a bogus value cannot distort the dashboard's saved-time totals.
	maxCacheHitSavedMs = int64(24 * time.Hour / time.Millisecond)
)

// cacheHitBuildType is the build type recorded for client cache hits: the
// client cache only serves C/C++ objects.
const cacheHitBuildType = "cpp"

// recordClientCacheHits turns the per-hit entries of a client report into
// started+completed task events (FromCache, no worker, as recordCacheServed
// does for the coordinator-side caches), so a build served entirely from
// the client's cache still appears as a build.
//
// Accounting: only the events are added here. cacheHits is advanced by the
// caller from req.Hits exactly as before, and totalTasks/successTasks stay
// untouched: they count tasks the coordinator dispatched to workers, and
// their ratio feeds worker success rates; a client hit never reached the
// coordinator's scheduler. The per-task JSONL log is not written either: its
// records describe worker execution (worker, scheduler, queue and compile
// phases), none of which exists for a client hit.
func (s *Server) recordClientCacheHits(req *pb.ReportCacheHitRequest) {
	if s.eventNotifier == nil || len(req.GetEntries()) == 0 {
		return
	}
	buildID := validation.NormalizeBuildID(req.GetBuildId())
	entries := req.GetEntries()
	if len(entries) > maxCacheHitEntries {
		entries = entries[:maxCacheHitEntries]
	}

	now := time.Now().UnixMilli()
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if !validCacheHitTaskID(e.GetTaskId()) {
			continue
		}
		if _, dup := seen[e.GetTaskId()]; dup {
			continue
		}
		seen[e.GetTaskId()] = struct{}{}

		saved := e.GetSavedMs()
		if saved < 0 {
			saved = 0
		}
		if saved > maxCacheHitSavedMs {
			saved = maxCacheHitSavedMs
		}
		source := truncateUTF8(e.GetSourceFilename(), maxCacheHitSourceLen)
		command := truncateUTF8(e.GetCommand(), maxEventCommandLen)

		s.eventNotifier.NotifyTaskStarted(&TaskEvent{
			ID:          e.GetTaskId(),
			BuildType:   cacheHitBuildType,
			BuildID:     buildID,
			Status:      "running",
			StartedAtMs: now,
			SourceFile:  source,
			Command:     command,
		})
		s.eventNotifier.NotifyTaskCompleted(&TaskEvent{
			ID:            e.GetTaskId(),
			BuildType:     cacheHitBuildType,
			BuildID:       buildID,
			Status:        "completed",
			StartedAtMs:   now,
			CompletedAtMs: now,
			DurationMs:    saved,
			CompileTimeMs: saved,
			FromCache:     true,
			SourceFile:    source,
			Command:       command,
		})
	}
}

// validCacheHitTaskID reports whether id passes the compile path's task-ID
// rules (non-empty, bounded, [A-Za-z0-9_-]).
func validCacheHitTaskID(id string) bool {
	if id == "" || len(id) > validation.MaxTaskIDLength {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// truncateUTF8 cuts s to at most limit bytes without splitting a rune and
// drops invalid UTF-8 (protobuf strings are not guaranteed valid here).
func truncateUTF8(s string, limit int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "")
}
