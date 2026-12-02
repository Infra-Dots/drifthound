package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"drifthound/internal/scan"
)

func newScanCommand() *cobra.Command {
	var (
		o       scan.Options
		jsonOut bool
		debug   bool
	)

	cmd := &cobra.Command{
		Use:          "scan",
		Short:        "Scan cloud providers and diff against Terraform state",
		SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			if ctx == nil {
				ctx = context.Background()
			}

			o.Logf = func(format string, args ...any) {
				fmt.Fprintf(os.Stderr, format+"\n", args...)
			}
			if debug {
				o.Debugf = o.Logf
			}

			rep, err := scan.Scan(ctx, o)
			if err != nil {
				return err
			}

			if jsonOut {
				if err := json.NewEncoder(os.Stdout).Encode(rep); err != nil {
					return err
				}
			} else {
				printReport(rep)
			}
			if len(rep.Errors) > 0 {
				return fmt.Errorf("scan finished with %d error(s)", len(rep.Errors))
			}
			return nil
		},
	}

	cmd.Flags().StringSliceVar(&o.Globs, "tfstate", nil, "glob(s) of local terraform state JSON files")
	cmd.Flags().StringSliceVar(&o.S3URIs, "tfstate-s3", nil, "s3://bucket/prefix URI(s) — every state-shaped object under each prefix is downloaded and parsed")
	cmd.Flags().StringVar(&o.TFCOrg, "tfc-org", "", "Terraform Cloud / Enterprise organization (enables the TFC source)")
	cmd.Flags().StringVar(&o.TFCToken, "tfc-token", "", "TFC/TFE API token (falls back to TFC_TOKEN or TFE_TOKEN env)")
	cmd.Flags().StringVar(&o.TFCHost, "tfc-host", "", "TFC/TFE host (default app.terraform.io)")
	cmd.Flags().StringSliceVar(&o.TFCWorkspaces, "tfc-workspace", nil, "exact workspace name to include (repeatable)")
	cmd.Flags().StringSliceVar(&o.TFCPrefixes, "tfc-workspace-prefix", nil, "workspace name prefix to include (repeatable)")
	cmd.Flags().StringVar(&o.IDPOrg, "idp-org", "", "InfraDots organization (enables the InfraDots source)")
	cmd.Flags().StringVar(&o.IDPToken, "idp-token", "", "InfraDots API token (falls back to IDP_TOKEN env)")
	cmd.Flags().StringVar(&o.IDPHost, "idp-host", "", "InfraDots host (default app.infradots.com)")
	cmd.Flags().StringSliceVar(&o.IDPWorkspaces, "idp-workspace", nil, "exact InfraDots workspace name to include (repeatable)")
	cmd.Flags().StringSliceVar(&o.IDPPrefixes, "idp-workspace-prefix", nil, "InfraDots workspace name prefix to include (repeatable)")
	cmd.Flags().StringVar(&o.AWSRegion, "aws-region", "", "bootstrap region for the AWS client (defaults to AWS_REGION / shared config)")
	cmd.Flags().StringSliceVar(&o.Regions, "regions", nil, "AWS regions in scope")
	cmd.Flags().StringSliceVar(&o.Accounts, "accounts", nil, "AWS account IDs in scope")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit JSON instead of a table")
	cmd.Flags().StringSliceVar(&o.Providers, "providers", nil, "cloud providers to enumerate: aws (Resource Explorer), azure (Resource Graph), gcp (Cloud Asset Inventory). Repeatable")
	cmd.Flags().BoolVar(&o.UseExplorer, "use-explorer", false, "enumerate live AWS resources via Resource Explorer (shorthand for --providers aws)")
	cmd.Flags().StringVar(&o.ExplorerView, "explorer-view", "", "Resource Explorer view ARN (auto-detected from the aggregator index if empty)")
	cmd.Flags().BoolVar(&debug, "debug", false, "log every outgoing URL / S3 URI to stderr")
	cmd.Flags().StringSliceVar(&o.ExcludeServices, "exclude-service", nil, "AWS service identifiers to drop from the diff on both sides (e.g. iam, eks). 'resource-explorer-2' is always excluded. Repeatable.")

	return cmd
}

func printReport(r *scan.Report) {
	fmt.Printf("states:       %d\n", r.Summary.States)
	fmt.Printf("drift:        %d\n", r.Summary.Drift)
	fmt.Printf("ghost:        %d\n", r.Summary.Ghost)
	fmt.Printf("unscoped:     %d\n", r.Summary.Unscoped)
	fmt.Printf("unverifiable: %d\n", r.Summary.Unverifiable)
	if len(r.Drift) > 0 {
		fmt.Println("\nDRIFT (in cloud, not in code):")
		for _, x := range r.Drift {
			fmt.Printf("  %s\t%s\t%s\n", x.Account, x.Region, x.Key())
		}
	}
	if len(r.Unscoped) > 0 {
		fmt.Println("\nUNSCOPED (in cloud, outside every state's scope):")
		for _, x := range r.Unscoped {
			fmt.Printf("  %s\t%s\t%s\n", x.Account, x.Region, x.Key())
		}
	}
	if len(r.Ghost) > 0 {
		fmt.Println("\nGHOST (in code, not in cloud):")
		for _, x := range r.Ghost {
			fmt.Printf("  %s\t%s\t%s\n", x.Account, x.Region, x.Key())
		}
	}
	for _, e := range r.Errors {
		fmt.Printf("\nERROR [%s/%s]: %s\n", e.Source, e.Code, e.Message)
		if e.Remediation != "" {
			fmt.Printf("  fix: %s\n", e.Remediation)
		}
	}
}
