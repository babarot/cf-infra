package cmd

import (
	"github.com/spf13/cobra"

	"github.com/babarot/cf-infra/internal/importer"
)

func newImportCmd(env Env) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "import [target...]",
		Short: "Write manifests from what Cloudflare holds",
		Long: `Write manifests from what Cloudflare holds, so that plan shows no changes.

A target is zone/<name>, access, tunnel/<name>, r2, d1 or workers. With
none, every zone, the Access of every account, every Tunnel whose ingress
Cloudflare holds, and the R2 buckets, D1 databases and Workers of every
account are written. Files go under --dir: zones/<zone>.yaml, access.yaml,
tunnels/<name>.yaml, r2.yaml, d1.yaml and workers.yaml. Import writes new files only, and writes nothing
if one of them exists. It only reads from Cloudflare.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			var targets []importer.Target
			for _, a := range args {
				t, err := importer.ParseTarget(a)
				if err != nil {
					return err
				}
				targets = append(targets, t)
			}
			eng, err := env.engine()
			if err != nil {
				return err
			}
			res, err := eng.Import(ctx, dir, targets)
			if interrupted(ctx, err) {
				return interruptedExit(ctx, env.Printer)
			}
			if err != nil {
				return err
			}
			if len(res.Errors) > 0 {
				return &ExitError{Code: 1}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&dir, "dir", "d", ".", "Directory to write the manifests into")
	return cmd
}
