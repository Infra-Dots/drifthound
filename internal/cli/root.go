package cli

import "github.com/spf13/cobra"

// version is injected by goreleaser via -ldflags; "dev" for local builds.
var version = "dev"

func New() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "drifthound",
		Short:        "Detect AWS resources that aren't tracked by Terraform code",
		SilenceUsage: true,
		Version:      version,
	}
	cmd.AddCommand(newScanCommand())
	cmd.AddCommand(newServeCommand())
	return cmd
}
