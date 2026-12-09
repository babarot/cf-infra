// Command cf-infra-demo runs cf-infra against a fake Cloudflare API, for the
// demo recordings in docs/tapes. It is never released.
//
// Run as "cf-infra-demo serve", it serves the fake on 127.0.0.1, filled with
// one of the scenarios in scenario.go, and keeps it until it is stopped.
// Run under the name cf-infra (a link, as setup.sh makes), it is cf-infra
// itself, with its client pointed at that fake: the released binary has no
// way to change the API it calls (ADR-004), so the recordings use this one.
// Everything but the API is cf-infra's own code: plans, prompts, spinners
// and colors are real.
package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/babarot/cf-infra/cmd"
	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/ui"
)

// addr is where the fake is served and where cf-infra looks for it.
const addr = "127.0.0.1:8787"

var (
	version  = "dev"
	revision = "HEAD"
)

func main() {
	if filepath.Base(os.Args[0]) == "cf-infra" {
		os.Exit(runCFInfra())
	}
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: cf-infra-demo serve [-scenario name] [-delay seconds]")
		os.Exit(2)
	}
	if err := serve(os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "cf-infra-demo:", err)
		os.Exit(1)
	}
}

// runCFInfra runs cf-infra, as cmd/cf-infra does, against the fake.
func runCFInfra() int {
	ctx, _, stop := cmd.NotifyInterrupt(context.Background())
	defer stop()
	p := ui.NewStd()
	client := cf.New(cf.Options{Token: "demo", BaseURL: "http://" + addr + "/", MaxRetries: 0})
	root := cmd.NewRootCmd(version, revision, cmd.Env{Printer: p, Client: client})
	if err := root.ExecuteContext(ctx); err != nil {
		if code, ok := cmd.ExitCode(err); ok {
			return code
		}
		p.Error(err)
		return 1
	}
	return 0
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	name := fs.String("scenario", "intro", "the scenario to fill the fake with")
	delay := fs.Float64("delay", 0.3, "seconds each request waits, from half to one and a half times it, so that progress can be watched")
	if err := fs.Parse(args); err != nil {
		return err
	}
	fill, ok := scenarios[*name]
	if !ok {
		return fmt.Errorf("no scenario named %q", *name)
	}
	f := cffake.NewDetached()
	fill(f)
	h := f.Handler()
	return http.ListenAndServe(addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *delay > 0 {
			time.Sleep(time.Duration(*delay * (0.5 + rand.Float64()) * float64(time.Second)))
		}
		h.ServeHTTP(w, r)
	}))
}
