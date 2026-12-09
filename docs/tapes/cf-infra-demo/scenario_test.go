package main

import (
	"bytes"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/babarot/cf-infra/cmd"
	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/ui"
)

// TestScenarios checks that each scenario still fits the manifests its tape
// uses (docs/tapes/<scenario>): plan shows changes and no error, apply
// makes them, and the plan after shows none. A change to cf-infra or to the
// fake that breaks a recording fails here instead of on camera.
func TestScenarios(t *testing.T) {
	ui.Disable()
	for name, fill := range scenarios {
		t.Run(name, func(t *testing.T) {
			f := cffake.NewDetached()
			fill(f)
			srv := httptest.NewServer(f.Handler())
			defer srv.Close()
			dir := filepath.Join("..", name)
			run := func(args ...string) (int, string) {
				var out bytes.Buffer
				root := cmd.NewRootCmd("test", "HEAD", cmd.Env{
					Printer: ui.New(&out, &out),
					Getenv:  func(string) string { return "" },
					Client:  cf.New(cf.Options{Token: "demo", BaseURL: srv.URL + "/", MaxRetries: 0}),
				})
				root.SetArgs(append(args, dir))
				err := root.Execute()
				code := 0
				if err != nil {
					code = 1
					if c, ok := cmd.ExitCode(err); ok {
						code = c
					}
				}
				return code, out.String()
			}
			if code, out := run("plan", "--detailed-exitcode"); code != 2 {
				t.Fatalf("plan exits %d, want 2 (changes, no error):\n%s", code, out)
			}
			if code, out := run("apply", "--auto-approve"); code != 0 {
				t.Fatalf("apply exits %d:\n%s", code, out)
			}
			if code, out := run("plan", "--detailed-exitcode"); code != 0 {
				t.Fatalf("plan after apply exits %d, want 0:\n%s", code, out)
			}
			if u := f.Unknown(); len(u) > 0 {
				t.Errorf("the fake got requests it does not know: %v", u)
			}
		})
	}
}
