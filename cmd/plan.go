package cmd

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/babarot/cf-infra/internal/infra"
	"github.com/babarot/cf-infra/internal/ui"
)

func newPlanCmd(env Env) *cobra.Command {
	var detailedExit bool
	var output string
	cmd := &cobra.Command{
		Use:   "plan [path...]",
		Short: "Show changes between the manifests and Cloudflare",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if err := infra.ValidateOutput(output, infra.OutputJSON, infra.OutputMarkdown); err != nil {
				return err
			}
			paths := pathsOrDefault(args)
			eng, err := env.engine()
			if err != nil {
				return err
			}
			machine := output == infra.OutputJSON || output == infra.OutputMarkdown
			if machine {
				quiet(eng)
			}
			res, err := eng.Plan(ctx, paths)
			if interrupted(ctx, err) {
				return interruptedExit(ctx, env.Printer)
			}
			if err != nil {
				return err
			}
			failed := len(res.Failed()) > 0
			switch output {
			case infra.OutputJSON:
				if err := eng.PlanDocument(res).Write(env.Printer.Out()); err != nil {
					return err
				}
			case infra.OutputMarkdown:
				if err := eng.PlanDocument(res).WriteMarkdown(env.Printer.Out()); err != nil {
					return err
				}
			}
			if !machine && len(res.Changed()) > 0 {
				env.Printer.Separator()
				env.Printer.Message("To apply, run: " + ui.Bold.Render(strings.Join(append([]string{"cf-infra apply"}, args...), " ")))
			}
			switch {
			case failed:
				return &ExitError{Code: 1}
			case detailedExit && len(res.Changed()) > 0:
				return &ExitError{Code: 2}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&detailedExit, "detailed-exitcode", false, "Exit 2 if changes are detected, 1 on error, 0 otherwise")
	cmd.Flags().StringVarP(&output, "output", "o", infra.OutputText, "Output format: text, json, or markdown")
	return cmd
}
