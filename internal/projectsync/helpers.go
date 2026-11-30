package projectsync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/depslayer"
	"github.com/h3nr1-d14z/hybridgrid/internal/security/validation"
)

// Excluding extends exclude to also leave out each of dirs that lies
// inside root: the directory the build's outputs are written to, the
// local compile cache. Otherwise a rebuild would send the previous
// build's outputs as sources, and never match a cached result.
func Excluding(exclude ExcludeFunc, root string, dirs ...string) ExcludeFunc {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return exclude
	}
	var skip []string
	for _, d := range dirs {
		if strings.TrimSpace(d) == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(absRoot, abs)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		skip = append(skip, filepath.ToSlash(rel))
	}
	return func(rel string, isDir bool) bool {
		for _, s := range skip {
			if rel == s || strings.HasPrefix(rel, s+"/") {
				return true
			}
		}
		return exclude != nil && exclude(rel, isDir)
	}
}

// BuildViaArchive runs build with proj packed into req.SourceArchive and
// returns its result as a direct build would: the path through the
// coordinator, and test doubles. A dependency layer goes by hash, and is
// attached only when the receiver reports it missing.
func BuildViaArchive(ctx context.Context, req *pb.BuildRequest, proj *Project, build func(context.Context, *pb.BuildRequest) (*pb.BuildResponse, error)) (*Result, error) {
	archive, err := proj.Archive(validation.MaxSourceArchiveBytes)
	if err != nil {
		return nil, err
	}
	req.SourceArchive = archive
	req.SourceHash = proj.Digest()
	if proj.Deps != nil {
		req.DepsHash = proj.Deps.Hash
	}
	resp, err := build(ctx, req)
	if err != nil && proj.Deps != nil && isMissingDeps(err) {
		if req.DepsArchive, err = proj.Deps.Archive(); err != nil {
			return nil, fmt.Errorf("failed to archive dependency layer: %w", err)
		}
		resp, err = build(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	return ResultFromResponse(resp)
}

func isMissingDeps(err error) bool {
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.FailedPrecondition && st.Message() == depslayer.MissingMessage
}

// ResultFromResponse moves a response's inline artifacts to a file, so
// callers handle every build's outputs the same way.
func ResultFromResponse(resp *pb.BuildResponse) (*Result, error) {
	res := &Result{Response: resp}
	if resp == nil || len(resp.GetArtifacts()) == 0 {
		return res, nil
	}
	f, err := os.CreateTemp("", "hg-outputs-*")
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(resp.GetArtifacts()); err != nil {
		f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return nil, err
	}
	resp.Artifacts = nil
	res.OutputsPath = f.Name()
	return res, nil
}
