package main

import (
	"context"
	"os"

	"github.com/babarot/cf-infra/cmd"
	"github.com/babarot/cf-infra/internal/ui"
)

var (
	version  = "dev"
	revision = "HEAD"
)

func main() {
	ctx, _, stop := cmd.NotifyInterrupt(context.Background())
	p := ui.NewStd()
	root := cmd.NewRootCmd(version, revision, cmd.Env{Printer: p})
	err := root.ExecuteContext(ctx)
	stop()
	if err != nil {
		if code, ok := cmd.ExitCode(err); ok {
			os.Exit(code)
		}
		p.Error(err)
		os.Exit(1)
	}
}
