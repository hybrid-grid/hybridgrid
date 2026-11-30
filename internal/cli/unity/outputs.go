package unity

import (
	"github.com/spf13/cobra"

	"github.com/h3nr1-d14z/hybridgrid/internal/cli/unpack"
	"github.com/h3nr1-d14z/hybridgrid/internal/projectsync"
)

// saveOutputs writes the player files of a completed build into dir,
// keeping their paths (a player is a directory tree, not one file).
func saveOutputs(cmd *cobra.Command, dir string, res *projectsync.Result) error {
	if dir == "" || res == nil {
		return nil
	}
	files, err := unpack.File(res.OutputsPath, dir)
	if err != nil {
		return err
	}
	cmd.Printf("Saved %d file(s) to %s\n", len(files), dir)
	return nil
}
