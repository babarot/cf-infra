package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/babarot/cf-infra/internal/infra"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/ui"
)

func newValidateCmd(env Env) *cobra.Command {
	return &cobra.Command{
		Use:   "validate [path...]",
		Short: "Validate manifests without calling the Cloudflare API",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			p := env.Printer
			set, err := infra.Validate(p, pathsOrDefault(args))
			if err != nil {
				return err
			}
			_, warns := manifest.Validate(set)
			for _, w := range warns {
				p.Warning("warning", w.Source.String()+": "+w.Message)
			}
			n := len(set.Zones)
			p.Message(fmt.Sprintf("%s %d %s valid", ui.Icon(ui.IconSuccess), n, map[bool]string{true: "manifest is", false: "manifests are"}[n == 1]))
			return nil
		},
	}
}
