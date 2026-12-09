package main

import (
	"context"
	"os"
	"runtime/debug"

	"github.com/babarot/cf-infra/cmd"
	"github.com/babarot/cf-infra/internal/ui"
)

var (
	version  = "dev"
	revision = "HEAD"
)

// fromBuildInfo fills the version and the revision from what the Go
// toolchain records, when no -ldflags set them: go install ...@v0.1.0
// records the module version, and a build in a git checkout the commit.
func fromBuildInfo() {
	if version != "dev" {
		return
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		version = v
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			revision = s.Value[:7]
		}
	}
}

func main() {
	fromBuildInfo()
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
