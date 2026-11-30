// Package projectsync describes a project (or any set of input files) by
// content, so it can be sent to a worker as a manifest plus only the
// files the worker lacks, instead of as one archive per build.
//
// A Project lists its files by the name they would have in a source
// archive, their content hash, size and permission bits. Its Digest is
// the same content digest the coordinator computes from the equivalent
// archive (see archiveDigest in internal/coordinator/server), so result
// cache keys do not depend on how the sources travelled.
package projectsync

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// File is one file of a project.
type File struct {
	Path   string // slash-separated name in the project
	Local  string // where the file is on this machine
	Size   int64
	Mode   uint32 // permission bits
	SHA256 string // hex
}

// Deps is a dependency layer (node_modules) shipped once per machine,
// named by hash; Archive produces it when a worker lacks it.
type Deps struct {
	Hash    string
	Archive func() ([]byte, error)
}

// Project is a set of files sent to a worker for one build.
type Project struct {
	Files []File // sorted by Path
	Deps  *Deps
	// Gzip compresses the archive built for the legacy path.
	Gzip bool

	bySHA map[string]int // content hash -> index in Files
}

// ExcludeFunc reports whether the file or directory at relPath
// (slash-separated, relative to the project root) is left out. Returning
// true for a directory skips its whole subtree.
type ExcludeFunc func(relPath string, isDir bool) bool

// ErrTooLarge is returned when a legacy archive would exceed its limit.
var ErrTooLarge = errors.New("project too large for an archive")

// FromDir lists the regular files under root that exclude keeps, named by
// their path relative to root, as the source archives always have been.
// Symlinks and other special files are skipped.
func FromDir(root string, exclude ExcludeFunc) (*Project, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve project path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("project not found: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("project must be a directory")
	}

	var files []File
	err = filepath.WalkDir(abs, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == abs {
			return nil
		}
		rel, err := filepath.Rel(abs, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if exclude != nil && exclude(rel, entry.IsDir()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files = append(files, File{Path: rel, Local: path, Size: info.Size(), Mode: uint32(info.Mode().Perm())})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list project: %w", err)
	}
	p := &Project{Files: files}
	if err := p.hash(cacheName("dir:" + abs)); err != nil {
		return nil, err
	}
	return p, nil
}

// FromPaths lists the given files, each under its name (slash-separated).
// Files that are not regular files are skipped.
func FromPaths(names map[string]string) (*Project, error) {
	files := make([]File, 0, len(names))
	for name, local := range names {
		info, err := os.Stat(local)
		if err != nil {
			return nil, fmt.Errorf("input %s: %w", local, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, File{Path: name, Local: local, Size: info.Size(), Mode: uint32(info.Mode().Perm())})
	}
	p := &Project{Files: files}
	if err := p.hash(cacheName("paths")); err != nil {
		return nil, err
	}
	return p, nil
}

// hash fills in every file's SHA256, in parallel, reusing the hashes of
// files unchanged since an earlier build.
func (p *Project) hash(cache string) error {
	sort.Slice(p.Files, func(i, j int) bool { return p.Files[i].Path < p.Files[j].Path })
	hc := loadHashCache(cache)

	var todo []int
	for i := range p.Files {
		if sum, ok := hc.lookup(&p.Files[i]); ok {
			p.Files[i].SHA256 = sum
		} else {
			todo = append(todo, i)
		}
	}

	jobs := make(chan int)
	errs := make(chan error, 1)
	var wg sync.WaitGroup
	for w := 0; w < runtime.GOMAXPROCS(0); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				f := &p.Files[i]
				sum, size, err := hashFile(f.Local)
				if err != nil {
					select {
					case errs <- fmt.Errorf("failed to hash %s: %w", f.Path, err):
					default:
					}
					continue
				}
				f.SHA256, f.Size = sum, size
			}
		}()
	}
	for _, i := range todo {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	select {
	case err := <-errs:
		return err
	default:
	}

	for _, i := range todo {
		hc.store(&p.Files[i])
	}
	hc.save()
	p.index()
	return nil
}

func (p *Project) index() {
	p.bySHA = make(map[string]int, len(p.Files))
	for i, f := range p.Files {
		p.bySHA[f.SHA256] = i
	}
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path) // #nosec G304 -- a file of the user's own project, listed by this client
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Bytes is the total size of the project's files.
func (p *Project) Bytes() int64 {
	var n int64
	for _, f := range p.Files {
		n += f.Size
	}
	return n
}

// Digest is the project's content digest: every file's name, permission
// bits and content hash, in name order. It equals the coordinator's
// archiveDigest of an archive of the same files.
func (p *Project) Digest() string {
	return Digest(p.Manifest().GetFiles())
}

// Digest computes the content digest of a manifest's files.
func Digest(files []*pb.ProjectFile) string {
	sorted := append([]*pb.ProjectFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].GetPath() < sorted[j].GetPath() })
	h := sha256.New()
	for _, f := range sorted {
		field(h, f.GetPath(), fmt.Sprintf("f %o %s", f.GetMode()&0o777, f.GetSha256()))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// field writes length-prefixed strings, as the coordinator's cache keys do.
func field(w io.Writer, values ...string) {
	for _, v := range values {
		fmt.Fprintf(w, "%d:%s;", len(v), v)
	}
	_, _ = w.Write([]byte{'\n'})
}

// Manifest is the project as sent to a worker.
func (p *Project) Manifest() *pb.ProjectManifest {
	m := &pb.ProjectManifest{Files: make([]*pb.ProjectFile, 0, len(p.Files))}
	for _, f := range p.Files {
		m.Files = append(m.Files, &pb.ProjectFile{Path: f.Path, Sha256: f.SHA256, Size: f.Size, Mode: f.Mode})
	}
	return m
}

// Archive packs the project into a tar (gzip when p.Gzip) for the legacy
// path, which carries the whole project in one message. It fails with
// ErrTooLarge when the archive would exceed limit bytes (<= 0: no limit).
func (p *Project) Archive(limit int64) ([]byte, error) {
	if total := p.Bytes(); !p.Gzip && limit > 0 && total > limit {
		return nil, fmt.Errorf("%w: %d MiB of files, the limit is %d MiB", ErrTooLarge, total>>20, limit>>20)
	}
	var buf bytes.Buffer
	var w io.Writer = &buf
	var gz *gzip.Writer
	if p.Gzip {
		gz, _ = gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		w = gz
	}
	tw := tar.NewWriter(w)
	for _, f := range p.Files {
		if err := addFile(tw, f); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if gz != nil {
		if err := gz.Close(); err != nil {
			return nil, err
		}
	}
	if limit > 0 && int64(buf.Len()) > limit {
		return nil, fmt.Errorf("%w: a %d MiB archive, the limit is %d MiB", ErrTooLarge, buf.Len()>>20, limit>>20)
	}
	return buf.Bytes(), nil
}

func addFile(tw *tar.Writer, f File) error {
	file, err := os.Open(f.Local) // #nosec G304 -- a file of the user's own project
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	hdr.Name = f.Path
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.CopyN(tw, file, hdr.Size)
	return err
}

// Open opens the file with the given content hash, for sending it.
func (p *Project) Open(sha string) (*os.File, int64, error) {
	if p.bySHA == nil {
		p.index()
	}
	i, ok := p.bySHA[sha]
	if !ok {
		return nil, 0, fmt.Errorf("no file with content %s", sha)
	}
	f := p.Files[i]
	file, err := os.Open(f.Local) // #nosec G304 -- a file of the user's own project
	return file, f.Size, err
}

// Result is a project build's outcome: the response (without inline
// artifacts) and the outputs archive, spooled to a file on this machine.
type Result struct {
	Response *pb.BuildResponse
	// OutputsPath is the outputs archive (tar, or gzip/zstd tar as the
	// executor wrote it); empty when the build produced none.
	OutputsPath string
}

// ReadOutputs returns the outputs archive, at most limit bytes.
func (r *Result) ReadOutputs(limit int64) ([]byte, error) {
	if r == nil || r.OutputsPath == "" {
		return nil, nil
	}
	f, err := os.Open(r.OutputsPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("outputs exceed %d MiB", limit>>20)
	}
	return data, nil
}

// Remove deletes the spooled outputs.
func (r *Result) Remove() {
	if r != nil && r.OutputsPath != "" {
		_ = os.Remove(r.OutputsPath)
	}
}
