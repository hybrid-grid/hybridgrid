package unity

import (
	"github.com/spf13/cobra"

	pb "github.com/h3nr1-d14z/hybridgrid/gen/go/hybridgrid/v1"
	"github.com/h3nr1-d14z/hybridgrid/internal/cli/unpack"
)

// saveOutputs writes the player files of a completed build into dir,
// keeping their paths (a player is a directory tree, not one file).
func saveOutputs(cmd *cobra.Command, dir string, resp *pb.BuildResponse) error {
	if dir == "" || resp == nil {
		return nil
	}
	files, err := unpack.Outputs(resp.GetArtifacts(), dir)
	if err != nil {
		return err
	}
	cmd.Printf("Saved %d file(s) to %s\n", len(files), dir)
	return nil
}
