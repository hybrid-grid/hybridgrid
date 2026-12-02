package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/cas"
	"github.com/h3nr1-d14z/hybridgrid/internal/worker/executor"
)

// Direct project builds: the client sends a manifest of the project, then
// only the files this worker's content store lacks, in chunks; the worker
// assembles the project from its store, builds it and streams the outputs
// back in chunks. See "Direct project builds" in build.proto.

// chunkSize is the payload of one streamed message, far below any gRPC
// message limit, so no file or output size is bounded by one.
const chunkSize = 1 << 20

// depsKeyPrefix marks the dependency layer in need lists and chunks.
const depsKeyPrefix = "deps:"

// maxManifestFiles bounds one manifest; the gRPC message limit bounds it
// too, this only fails a runaway one clearly.
const maxManifestFiles = 2_000_000

// openProjectStore locks and opens the content store of direct project
// builds and clears build directories an earlier run left behind. It
// returns nil without a configured directory.
func openProjectStore(cfg Config) (*projectStore, error) {
	if cfg.ProjectStoreDir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(cfg.ProjectStoreDir, 0o750); err != nil {
		return nil, err
	}
	lock, err := lockStore(filepath.Join(cfg.ProjectStoreDir, "lock"))
	if err != nil {
		return nil, fmt.Errorf("in use by another worker on this machine (give each worker its own --project-store-dir): %w", err)
	}
	store, err := cas.Open(filepath.Join(cfg.ProjectStoreDir, "blobs"), cfg.ProjectStoreMaxBytes)
	if err != nil {
		lock.Close()
		return nil, err
	}
	builds := filepath.Join(cfg.ProjectStoreDir, "builds")
	_ = os.RemoveAll(builds)
	if err := os.MkdirAll(builds, 0o750); err != nil {
		lock.Close()
		return nil, err
	}
	return &projectStore{store: store, builds: builds, lock: lock}, nil
}

// projectStore is an opened, locked project store.
type projectStore struct {
	store  *cas.Store
	builds string
	// lock holds the store's lock for as long as the worker runs.
	lock *os.File
}

// enableProjectStore opens the project store; without one, direct project
// builds are disabled and clients send whole archives through the
// coordinator.
func (s *Server) enableProjectStore() {
	ps, err := openProjectStore(s.config)
	if err != nil {
		log.Warn().Err(err).Str("dir", s.config.ProjectStoreDir).Msg("Project store disabled; project builds go through the coordinator")
		return
	}
	if ps == nil {
		return
	}
	s.projects, s.buildsDir, s.storeLock = ps.store, ps.builds, ps.lock
}

// ProjectStoreStats reports the content store's size (zero when disabled).
func (s *Server) ProjectStoreStats() cas.Stats {
	if s.projects == nil {
		return cas.Stats{}
	}
	return s.projects.Stats()
}

// RunBuild runs one direct project build; see the comment above.
func (s *Server) RunBuild(stream pb.BuildService_RunBuildServer) error {
	if s.projects == nil {
		return status.Error(codes.Unimplemented, "direct project builds are disabled on this worker")
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	open := first.GetOpen()
	if open == nil || open.GetRequest() == nil {
		return status.Error(codes.InvalidArgument, "first message must open the build with a request")
	}
	req := open.GetRequest()
	req.SourceArchive, req.DepsArchive = nil, nil
	if req.GetTaskId() == "" {
		return status.Error(codes.InvalidArgument, "task_id required")
	}
	if err := s.checkTaskLease(req.GetTaskId(), open.GetLease()); err != nil {
		log.Warn().Err(err).Str("task_id", req.GetTaskId()).Msg("Project build rejected: no valid lease")
		return status.Error(codes.PermissionDenied, "no valid lease for this worker")
	}
	if err := s.checkBuildCapacity(); err != nil {
		return err
	}
	files, err := s.checkManifest(open.GetManifest())
	if err != nil {
		return err
	}

	dir, err := os.MkdirTemp(s.buildsDir, "build-")
	if err != nil {
		return status.Errorf(codes.Internal, "failed to create build directory: %v", err)
	}
	defer os.RemoveAll(dir)

	sync := newProjectSync(s.projects, dir, files)
	defer sync.release()
	if err := sync.materializeHeld(); err != nil {
		return status.Errorf(codes.Internal, "failed to assemble project: %v", err)
	}
	need := sync.missing()
	if hash := req.GetDepsHash(); hash != "" && s.deps != nil && !s.deps.Has(hash) {
		need = append(need, depsKeyPrefix+hash)
	}
	if err := stream.Send(&pb.ProjectBuildDownload{Msg: &pb.ProjectBuildDownload_Need{Need: &pb.BlobRequest{Keys: need}}}); err != nil {
		return err
	}
	if err := s.receiveBlobs(stream, sync, need, req.GetDepsHash()); err != nil {
		return err
	}
	log.Debug().Str("task_id", req.GetTaskId()).Int("files", len(files)).Int("sent", len(need)).
		Msg("Project assembled from the content store")

	outPath, err := s.projects.TempFile()
	if err != nil {
		return status.Errorf(codes.Internal, "failed to create outputs file: %v", err)
	}
	defer os.Remove(outPath) // no-op once moved into the store
	resp, err := s.build(stream.Context(), req, buildInput{sourceDir: dir, outputsFile: outPath})
	if err != nil {
		return err
	}
	ref, err := s.keepOutputs(outPath, resp)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to keep outputs: %v", err)
	}
	resp.Artifacts = nil
	resp.OutputsRef = ref
	if resp.WorkerId == "" {
		resp.WorkerId = s.workerID()
	}
	if err := stream.Send(&pb.ProjectBuildDownload{Msg: &pb.ProjectBuildDownload_Result{Result: resp}}); err != nil {
		return err
	}
	if ref == nil {
		return nil
	}
	return s.sendOutputs(ref.GetSha256(), func(data []byte) error {
		return stream.Send(&pb.ProjectBuildDownload{Msg: &pb.ProjectBuildDownload_Outputs{Outputs: data}})
	})
}

// checkManifest validates a manifest: local paths, no duplicates, valid
// hashes, within MaxProjectBytes.
func (s *Server) checkManifest(m *pb.ProjectManifest) ([]*pb.ProjectFile, error) {
	files := m.GetFiles()
	if len(files) > maxManifestFiles {
		return nil, status.Errorf(codes.ResourceExhausted, "project has %d files, the limit is %d", len(files), maxManifestFiles)
	}
	seen := make(map[string]bool, len(files))
	var total int64
	for _, f := range files {
		name := filepath.FromSlash(f.GetPath())
		if !filepath.IsLocal(name) || seen[name] {
			return nil, status.Errorf(codes.InvalidArgument, "invalid or duplicate path %q in manifest", f.GetPath())
		}
		seen[name] = true
		if !cas.ValidKey(f.GetSha256()) || f.GetSize() < 0 {
			return nil, status.Errorf(codes.InvalidArgument, "invalid entry for %q in manifest", f.GetPath())
		}
		total += f.GetSize()
	}
	if max := s.config.MaxProjectBytes; max > 0 && total > max {
		return nil, status.Errorf(codes.ResourceExhausted, "project is %d MiB, this worker accepts at most %d MiB", total>>20, max>>20)
	}
	return files, nil
}

// receiveBlobs stores the blobs the worker asked for, in the order the
// client sends them, and writes each into the build directory.
func (s *Server) receiveBlobs(stream pb.BuildService_RunBuildServer, sync *projectSync, need []string, depsHash string) error {
	remaining := make(map[string]bool, len(need))
	for _, k := range need {
		remaining[k] = true
	}
	var (
		key  string
		blob blobSink
	)
	defer func() {
		if blob != nil {
			blob.abort()
		}
	}()
	for len(remaining) > 0 {
		msg, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return status.Errorf(codes.InvalidArgument, "client ended the upload with %d blob(s) missing", len(remaining))
			}
			return err
		}
		chunk := msg.GetChunk()
		if chunk == nil {
			return status.Error(codes.InvalidArgument, "expected a blob chunk")
		}
		if blob == nil {
			key = chunk.GetKey()
			if !remaining[key] {
				return status.Errorf(codes.InvalidArgument, "unexpected blob %q", key)
			}
			if blob, err = s.newBlobSink(sync, key, depsHash); err != nil {
				return err
			}
		} else if chunk.GetKey() != key {
			return status.Errorf(codes.InvalidArgument, "blob %q interleaved with %q", chunk.GetKey(), key)
		}
		if _, err := blob.Write(chunk.GetData()); err != nil {
			return status.Errorf(codes.InvalidArgument, "blob %s: %v", key, err)
		}
		if chunk.GetLast() {
			b := blob
			blob = nil
			if err := b.commit(); err != nil {
				return status.Errorf(codes.InvalidArgument, "blob %s: %v", key, err)
			}
			delete(remaining, key)
		}
	}
	return nil
}

// blobSink receives one blob: a project file or the dependency layer.
type blobSink interface {
	io.Writer
	commit() error
	abort()
}

func (s *Server) newBlobSink(sync *projectSync, key, depsHash string) (blobSink, error) {
	if strings.HasPrefix(key, depsKeyPrefix) {
		if s.deps == nil || strings.TrimPrefix(key, depsKeyPrefix) != depsHash {
			return nil, status.Errorf(codes.InvalidArgument, "unexpected dependency layer %q", key)
		}
		f, err := os.CreateTemp(s.buildsDir, "deps-")
		if err != nil {
			return nil, status.Errorf(codes.Internal, "failed to receive dependency layer: %v", err)
		}
		return &depsSink{f: f, put: func(r io.Reader) error { return s.deps.Put(depsHash, r) }}, nil
	}
	w, err := s.projects.NewWriter(key, sync.size(key))
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "blob %s: %v", key, err)
	}
	return &fileSink{w: w, key: key, sync: sync}, nil
}

type fileSink struct {
	w    *cas.Writer
	key  string
	sync *projectSync
}

func (f *fileSink) Write(p []byte) (int, error) { return f.w.Write(p) }
func (f *fileSink) abort()                      { f.w.Abort() }
func (f *fileSink) commit() error {
	if err := f.w.Commit(true); err != nil {
		return err
	}
	f.sync.pinned = append(f.sync.pinned, f.key)
	return f.sync.materialize(f.key)
}

type depsSink struct {
	f   *os.File
	put func(io.Reader) error
}

func (d *depsSink) Write(p []byte) (int, error) { return d.f.Write(p) }
func (d *depsSink) abort() {
	_ = d.f.Close()
	_ = os.Remove(d.f.Name())
}
func (d *depsSink) commit() error {
	defer d.abort()
	if _, err := d.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return d.put(d.f)
}

// keepOutputs moves the build's outputs into the content store and names
// them. Outputs come from the outputs file, or from the response for an
// executor that returned them in memory (plugin builders' own archives).
func (s *Server) keepOutputs(outPath string, resp *pb.BuildResponse) (*pb.OutputsRef, error) {
	if len(resp.GetArtifacts()) > 0 {
		if err := os.WriteFile(outPath, resp.GetArtifacts(), 0o600); err != nil {
			return nil, err
		}
	}
	info, err := os.Stat(outPath)
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return nil, nil
	}
	f, err := os.Open(outPath)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		return nil, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if err := s.projects.PutFile(sum, outPath); err != nil {
		return nil, err
	}
	return &pb.OutputsRef{WorkerId: s.workerID(), Sha256: sum, Size: info.Size()}, nil
}

// sendOutputs streams a blob of the content store in chunks.
func (s *Server) sendOutputs(sum string, send func([]byte) error) error {
	f, _, err := s.projects.Open(sum)
	if err != nil {
		return status.Errorf(codes.NotFound, "outputs %s: %v", sum, err)
	}
	defer f.Close()
	buf := make([]byte, chunkSize)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if serr := send(append([]byte(nil), buf[:n]...)); serr != nil {
				return serr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return status.Errorf(codes.Internal, "failed to read outputs: %v", err)
		}
	}
}

// FetchOutputs streams outputs kept in the content store, for a cache hit
// on the coordinator or for the coordinator keeping them for the
// dashboard.
func (s *Server) FetchOutputs(req *pb.FetchOutputsRequest, stream pb.BuildService_FetchOutputsServer) error {
	if s.projects == nil {
		return status.Error(codes.Unimplemented, "direct project builds are disabled on this worker")
	}
	if err := s.checkTaskLease(req.GetTaskId(), req.GetLease()); err != nil {
		return status.Error(codes.PermissionDenied, "no valid lease for this worker")
	}
	if !cas.ValidKey(req.GetSha256()) {
		return status.Error(codes.InvalidArgument, "invalid outputs hash")
	}
	return s.sendOutputs(req.GetSha256(), func(data []byte) error {
		return stream.Send(&pb.DataChunk{Data: data})
	})
}

// projectSync assembles one build directory from the content store.
type projectSync struct {
	store  *cas.Store
	dir    string
	byKey  map[string][]*pb.ProjectFile
	held   map[string]bool
	pinned []string
}

func newProjectSync(store *cas.Store, dir string, files []*pb.ProjectFile) *projectSync {
	p := &projectSync{store: store, dir: dir, byKey: map[string][]*pb.ProjectFile{}}
	keys := make([]string, 0, len(files))
	for _, f := range files {
		if _, ok := p.byKey[f.GetSha256()]; !ok {
			keys = append(keys, f.GetSha256())
		}
		p.byKey[f.GetSha256()] = append(p.byKey[f.GetSha256()], f)
	}
	p.held = store.Pin(keys)
	for k := range p.held {
		p.pinned = append(p.pinned, k)
	}
	return p
}

func (p *projectSync) release() { p.store.Unpin(p.pinned) }

// size is the declared size of the files with content key.
func (p *projectSync) size(key string) int64 {
	if fs := p.byKey[key]; len(fs) > 0 {
		return fs[0].GetSize()
	}
	return 0
}

func (p *projectSync) materializeHeld() error {
	for k := range p.held {
		if err := p.materialize(k); err != nil {
			return err
		}
	}
	return nil
}

// missing lists the content keys the store lacks, in order.
func (p *projectSync) missing() []string {
	var keys []string
	for k := range p.byKey {
		if !p.held[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// materialize writes every file with content key into the build directory.
func (p *projectSync) materialize(key string) error {
	for _, f := range p.byKey[key] {
		dest := filepath.Join(p.dir, filepath.FromSlash(f.GetPath()))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := p.store.Materialize(key, dest, os.FileMode(f.GetMode())); err != nil {
			return fmt.Errorf("%s: %w", f.GetPath(), err)
		}
	}
	return nil
}

// archiveBuilderOutputs packs a plugin builder's declared outputs, into
// the outputs file of a direct build when there is one.
func archiveBuilderOutputs(outputsFile, workDir string, outputs []string) ([]byte, []*pb.ArtifactInfo, error) {
	if outputsFile == "" {
		return executor.ArchivePaths(workDir, outputs)
	}
	f, err := os.OpenFile(outputsFile, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) // #nosec G304 -- a store temp file the worker created
	if err != nil {
		return nil, nil, err
	}
	infos, err := executor.WriteArchivePaths(f, workDir, outputs)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return nil, infos, err
}
