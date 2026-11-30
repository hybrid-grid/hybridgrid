// Package unpack unpacks build outputs sent back by a worker into a
// directory on the client.
package unpack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// MaxBytes caps how much one archive may unpack to. The archive comes from
// a worker, so a small gzip stream must not be able to fill the client's
// disk. A Unity player or an app bundle is far below it.
const MaxBytes int64 = 16 << 30

// ErrTooLarge is returned when an archive unpacks to more than MaxBytes.
var ErrTooLarge = errors.New("build outputs exceed the size limit")

// Outputs unpacks a tar archive, gzip-compressed or not, into dir and
// returns the paths it wrote. Only regular files are written. Every write
// goes through an os.Root opened on dir, so no entry can land outside it,
// neither through ".." nor through a symlink already inside dir.
func Outputs(archive []byte, dir string) ([]string, error) {
	return extract(archive, dir, MaxBytes)
}

func extract(archive []byte, dir string, limit int64) ([]string, error) {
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

	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve output dir: %w", err)
	}
	// #nosec G301,G703 -- dir is the output directory the user chose (-o / hgbuild.yaml); the archive's entries are confined to it by os.Root below.
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create output dir: %w", err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("failed to open output dir: %w", err)
	}
	defer root.Close()

	var written []string
	remaining := limit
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
		name := filepath.FromSlash(hdr.Name)
		if !filepath.IsLocal(name) {
			return written, fmt.Errorf("output %q escapes the output directory", hdr.Name)
		}
		if hdr.Size < 0 || hdr.Size > remaining {
			return written, fmt.Errorf("%w (%d bytes)", ErrTooLarge, limit)
		}
		remaining -= hdr.Size
		if err := writeFile(root, name, tr, hdr); err != nil {
			return written, err
		}
		written = append(written, filepath.Join(abs, name))
	}
}

// writeFile copies one entry of exactly hdr.Size bytes to name under root.
func writeFile(root *os.Root, name string, r io.Reader, hdr *tar.Header) error {
	if parent := filepath.Dir(name); parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("failed to create %s: %w", parent, err)
		}
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode&0o777)|0o600)
	if err != nil {
		return fmt.Errorf("failed to write %s: %w", name, err)
	}
	if _, err := io.CopyN(f, r, hdr.Size); err != nil {
		f.Close()
		return fmt.Errorf("failed to write %s: %w", name, err)
	}
	return f.Close()
}
