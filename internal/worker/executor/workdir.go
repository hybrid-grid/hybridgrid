package executor

import (
	"fmt"
	"os"
)

// prepareWorkDir returns the directory a build runs in and its cleanup:
// the project the server already assembled (req.SourceDir, which the
// server removes), or a fresh temp directory holding the extracted
// source archive.
func prepareWorkDir(req *Request, kind string) (string, func(), error) {
	if req.SourceDir != "" {
		return req.SourceDir, func() {}, nil
	}
	dir, err := os.MkdirTemp("", fmt.Sprintf("hg-%s-%s-", kind, req.TaskID))
	if err != nil {
		return "", nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if err := extractSourceArchive(dir, req.SourceArchive); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("failed to extract source archive: %w", err)
	}
	return dir, cleanup, nil
}
