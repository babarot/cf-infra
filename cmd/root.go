// Package cmd defines the cf-infra commands.
package cmd

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/infra"
	"github.com/babarot/cf-infra/internal/ui"
)

// TokenEnv is the only place cf-infra reads its API token from (ADR-004).
const TokenEnv = "CLOUDFLARE_API_TOKEN"

// Env lets tests replace what the commands read from the process.
type Env struct {
	Printer *ui.Printer
	Getenv  func(string) string
	// Client, when set, is used instead of one made from the token.
	Client *cf.Client
	// Confirm asks the apply question; nil uses the terminal.
	Confirm func(title string) (bool, error)
}

// NewRootCmd returns the root command.
func NewRootCmd(version, revision string, env Env) *cobra.Command {
	if env.Printer == nil {
		env.Printer = ui.NewStd()
	}
	if env.Getenv == nil {
		env.Getenv = os.Getenv
	}
	root := &cobra.Command{
		Use:           "cf-infra",
		Short:         "Declarative Cloudflare infrastructure management",
		Version:       fmt.Sprintf("%s (%s)", version, revision),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newValidateCmd(env), newPlanCmd(env), newApplyCmd(env), newImportCmd(env))
	return root
}

func (env Env) engine() (*infra.Engine, error) {
	c := env.Client
	if c == nil {
		token := env.Getenv(TokenEnv)
		if token == "" {
			return nil, fmt.Errorf("%s is not set", TokenEnv)
		}
		c = cf.New(cf.Options{Token: token, MaxRetries: -1})
	}
	return &infra.Engine{Client: c, Printer: env.Printer}, nil
}

// quiet keeps an engine's text off standard output, which then holds the
// document only; progress and errors still go to standard error.
func quiet(eng *infra.Engine) {
	eng.Printer = ui.New(io.Discard, eng.Printer.Err())
}

func pathsOrDefault(args []string) []string {
	if len(args) == 0 {
		return []string{"."}
	}
	return args
}
