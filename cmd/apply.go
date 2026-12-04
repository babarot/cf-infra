package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/babarot/cf-infra/internal/infra"
	"github.com/babarot/cf-infra/internal/ui"
)

func newApplyCmd(env Env) *cobra.Command {
	var autoApprove bool
	var output string
	cmd := &cobra.Command{
		Use:   "apply [path...]",
		Short: "Apply the manifests to Cloudflare",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			p := env.Printer
			if err := infra.ValidateOutput(output, infra.OutputJSON); err != nil {
				return err
			}
			machine := output == infra.OutputJSON
			if machine && !autoApprove {
				return errors.New("--output json prints no plan to confirm; pass --auto-approve with it")
			}
			confirm := env.Confirm
			if confirm == nil && !autoApprove {
				if !term.IsTerminal(os.Stdin.Fd()) {
					return errors.New("apply asks for confirmation on a terminal; pass --auto-approve to apply without asking")
				}
				confirm = terminalConfirm(p)
			}
			eng, err := env.engine()
			if err != nil {
				return err
			}
			if machine {
				quiet(eng)
			}
			res, err := eng.Plan(ctx, pathsOrDefault(args))
			if interrupted(ctx, err) {
				return interruptedExit(ctx, p)
			}
			if err != nil {
				return err
			}
			if len(res.Changed()) == 0 {
				if machine {
					if err := eng.ApplyDocument(res, nil).Write(p.Out()); err != nil {
						return err
					}
				}
				if len(res.Failed()) > 0 {
					return &ExitError{Code: 1}
				}
				return nil
			}
			if !autoApprove {
				ok, err := confirm(res.ConfirmTitle())
				if errors.Is(err, ErrInterruptedAtPrompt) {
					p.Message(ui.Dim.Render("Interrupted."))
					return &ExitError{Code: 130}
				}
				if interrupted(ctx, err) {
					return interruptedExit(ctx, p)
				}
				if err != nil {
					return err
				}
				if !ok {
					p.Message("Apply canceled.")
					if len(res.Failed()) > 0 {
						return &ExitError{Code: 1}
					}
					return nil
				}
			}
			results, err := eng.Apply(ctx, res)
			// A signal after the last write has nothing left to stop.
			if err != nil && interrupted(ctx, err) {
				return interruptedExit(ctx, p)
			}
			if machine {
				if werr := eng.ApplyDocument(res, results).Write(p.Out()); werr != nil {
					return werr
				}
				if err != nil {
					return &ExitError{Code: 1}
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&autoApprove, "auto-approve", false, "Skip confirmation prompt")
	cmd.Flags().StringVarP(&output, "output", "o", infra.OutputText, "Output format: text or json (json requires --auto-approve)")
	return cmd
}

// terminalConfirm asks on the terminal and reads one key: y or Y applies,
// anything else does not. Ctrl+C interrupts the run.
func terminalConfirm(p *ui.Printer) func(string) (bool, error) {
	return func(title string) (bool, error) {
		fmt.Fprint(os.Stderr, ui.Prompt(title))
		fd := os.Stdin.Fd()
		state, err := term.MakeRaw(fd)
		if err != nil {
			return false, err
		}
		buf := make([]byte, 1)
		_, rerr := os.Stdin.Read(buf)
		_ = term.Restore(fd, state)
		fmt.Fprint(os.Stderr, "\r\033[K")
		if rerr != nil {
			return false, rerr
		}
		if buf[0] == 3 { // Ctrl+C
			p.Message(ui.Answer(title, false))
			return false, ErrInterruptedAtPrompt
		}
		yes := buf[0] == 'y' || buf[0] == 'Y'
		p.Message(ui.Answer(title, yes))
		return yes, nil
	}
}

// ErrInterruptedAtPrompt is returned when Ctrl+C is pressed at the apply prompt.
var ErrInterruptedAtPrompt = errors.New("interrupted at the prompt")
