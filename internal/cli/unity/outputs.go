package unity

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
)

// saveOutputs writes the player files of a completed build into dir,
// keeping their paths (a player is a directory tree, not one file).
func saveOutputs(cmd *cobra.Command, dir string, resp *pb.BuildResponse) error {
	if dir == "" || resp == nil {
		return nil
	}
	files, err := extractOutputs(resp.GetArtifacts(), dir)
	if err != nil {
		return err
	}
	cmd.Printf("Saved %d file(s) to %s\n", len(files), dir)
	return nil
}

// extractOutputs unpacks a (gzip) tar of build outputs under dir, refusing
// entries that would land outside it.
func extractOutputs(archive []byte, dir string) ([]string, error) {
	if len(archive) == 0 {
		return nil, nil
	}
	var r io.Reader = bytes.NewReader(archive)
	if bytes.HasPrefix(archive, []byte{0x1f, 0x8b}) {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("failed to open build outputs: %w", err)
		}
		defer gz.Close()
		r = gz
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create output dir: %w", err)
	}
	var written []string
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return written, nil
		}
		if err != nil {
			return written, fmt.Errorf("failed to read build outputs: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		dest := filepath.Join(root, filepath.Clean(filepath.FromSlash(hdr.Name)))
		if !strings.HasPrefix(dest, root+string(os.PathSeparator)) {
			return written, fmt.Errorf("output %q escapes the output directory", hdr.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return written, err
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode&0o777)|0o600)
		if err != nil {
			return written, err
		}
		if _, err := io.Copy(f, tr); err != nil {
			f.Close()
			return written, err
		}
		if err := f.Close(); err != nil {
			return written, err
		}
		written = append(written, dest)
	}
}
