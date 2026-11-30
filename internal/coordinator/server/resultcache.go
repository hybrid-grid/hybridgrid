package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/blobcache"
)

// resultCacheVersion is part of every key; bump it when what a key
// covers changes, so old entries are never replayed.
const resultCacheVersion = "v1"

// SetResultCache enables the content-addressed result cache for rustc
// and tsc tasks: a task whose inputs were already compiled, by any
// client, is answered from the stored response without a worker.
func (s *Server) SetResultCache(store *blobcache.Cache) {
	s.results = store
}

// resultCacheGet returns the stored response for key, marked as served
// from cache, if it can answer this request (see cachedUsable).
func (s *Server) resultCacheGet(ctx context.Context, key string) *pb.BuildResponse {
	if s.results == nil || key == "" {
		return nil
	}
	f, _, err := s.results.Open(key)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	resp := &pb.BuildResponse{}
	if err := proto.Unmarshal(data, resp); err != nil {
		log.Warn().Err(err).Str("key", key).Msg("Corrupt result cache entry ignored")
		return nil
	}
	if !s.cachedUsable(ctx, resp) {
		return nil
	}
	resp.FromCache = true
	return resp
}

// resultCachePut stores a successful response under key.
func (s *Server) resultCachePut(key string, resp *pb.BuildResponse) {
	if s.results == nil || key == "" || resp.GetStatus() != pb.TaskStatus_STATUS_COMPLETED {
		return
	}
	data, err := proto.Marshal(resp)
	if err != nil {
		return
	}
	if err := s.results.Put(key, bytes.NewReader(data)); err != nil {
		log.Warn().Err(err).Str("key", key).Msg("Failed to store result in cache")
	}
}

// rustResultKey covers everything a rustc invocation's output depends
// on: the exact compiler, its arguments (which hold the client's
// absolute paths, also embedded in the output), the working and output
// directories, the environment the crate can read, and the content of
// every input file.
func (s *Server) rustResultKey(ctx context.Context, req *pb.BuildRequest) (string, error) {
	cfg := req.GetRustConfig()
	digest, err := s.sourceDigest(ctx, req)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	field(h, "rust", resultCacheVersion, cfg.GetRustcVersion(), cfg.GetCwd(), cfg.GetOutDir())
	field(h, cfg.GetRustcArgs()...)
	field(h, sortedEnv(cfg.GetEnv())...)
	field(h, digest)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// tscResultKey covers a tsc -p task. It is only cacheable with a
// dependency layer: the layer carries the project's pinned TypeScript,
// while without one each worker would use whatever tsc it has.
func (s *Server) tscResultKey(ctx context.Context, req *pb.BuildRequest) (string, error) {
	if req.GetDepsHash() == "" {
		return "", nil
	}
	digest, err := s.sourceDigest(ctx, req)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	field(h, "tsc", resultCacheVersion, req.GetNodeConfig().GetTscProject(), req.GetDepsHash(), digest)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// field writes length-prefixed strings, so no two field lists hash alike.
func field(h hash.Hash, values ...string) {
	for _, v := range values {
		fmt.Fprintf(h, "%d:%s;", len(v), v)
	}
	h.Write([]byte{'\n'})
}

func sortedEnv(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// maxDigestArchiveBytes bounds how much archiveDigest will decompress
// and hash for one archive. A source archive is at most 100 MiB on the
// wire (validation.MaxSourceArchiveBytes) and a gRPC message at most
// maxGRPCMessageSize, so 1 GiB leaves ample room for compressible
// sources while stopping a decompression bomb from pinning the
// coordinator's CPU.
const maxDigestArchiveBytes = 2 * maxGRPCMessageSize

// ErrArchiveTooLarge is returned when an archive expands past its limit.
var ErrArchiveTooLarge = errors.New("archive exceeds the decompressed size limit")

// capReader fails with ErrArchiveTooLarge, instead of returning a clean
// EOF, once more than left bytes have been read through it.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, ErrArchiveTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return n, ErrArchiveTooLarge
	}
	return n, err
}

// archiveDigest hashes a source archive (plain or gzip tar) by content:
// each entry's name, type, permissions, link target and content hash,
// in name order. Modification times and owners are left out, so the same
// sources archived from another checkout or machine digest alike. The
// decompressed archive may not exceed maxDigestArchiveBytes.
func archiveDigest(data []byte) (string, error) {
	return archiveDigestLimit(data, maxDigestArchiveBytes)
}

func archiveDigestLimit(data []byte, limit int64) (string, error) {
	var r io.Reader = bytes.NewReader(data)
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return "", fmt.Errorf("failed to read archive: %w", err)
		}
		defer gz.Close()
		r = &capReader{r: gz, left: limit}
	}
	type entry struct{ name, line string }
	var entries []entry
	tr := tar.NewReader(r)
	// Sparse entries expand inside the tar reader, past the capReader, so
	// the declared sizes are budgeted separately.
	budget := limit
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("failed to read archive: %w", err)
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		switch hdr.Typeflag {
		case tar.TypeReg:
			if hdr.Size > budget {
				return "", ErrArchiveTooLarge
			}
			budget -= hdr.Size
			h := sha256.New()
			if _, err := io.CopyN(h, tr, hdr.Size); err != nil {
				return "", fmt.Errorf("failed to read archive: %w", err)
			}
			entries = append(entries, entry{name, fmt.Sprintf("f %o %x", hdr.Mode&0o777, h.Sum(nil))})
		case tar.TypeSymlink:
			entries = append(entries, entry{name, "l " + hdr.Linkname})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	h := sha256.New()
	for _, e := range entries {
		field(h, e.name, e.line)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
