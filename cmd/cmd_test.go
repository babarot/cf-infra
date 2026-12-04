package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/ui"
)

const zoneYAML = `apiVersion: cf-infra/v1alpha1
kind: Zone
metadata:
  name: example.com
spec:
  records:
    - { name: www, type: A, content: 192.0.2.1 }
`

type run struct {
	fake    *cffake.Fake
	dir     string
	out     bytes.Buffer
	answers []bool
}

func setup(t *testing.T) *run {
	t.Helper()
	ui.Disable()
	r := &run{fake: cffake.New(t), dir: t.TempDir()}
	r.fake.AddZone("example.com", "acme")
	if err := os.WriteFile(filepath.Join(r.dir, "zone.yaml"), []byte(zoneYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	return r
}

// exec runs cf-infra with args and returns its exit code.
func (r *run) exec(args ...string) int {
	r.out.Reset()
	env := Env{
		Printer: ui.New(&r.out, &r.out),
		Getenv:  func(string) string { return "" },
		Client:  cf.New(cf.Options{Token: "t", BaseURL: r.fake.URL(), MaxRetries: 0}),
		Confirm: func(string) (bool, error) {
			a := r.answers[0]
			r.answers = r.answers[1:]
			return a, nil
		},
	}
	root := NewRootCmd("test", "HEAD", env)
	root.SetArgs(append(args, r.dir))
	root.SetOut(&r.out)
	root.SetErr(&r.out)
	err := root.ExecuteContext(context.Background())
	if err == nil {
		return 0
	}
	if code, ok := ExitCode(err); ok {
		return code
	}
	r.out.WriteString("Error: " + err.Error())
	return 1
}

func TestExitCodes(t *testing.T) {
	r := setup(t)
	if code := r.exec("plan"); code != 0 {
		t.Errorf("plan with changes exits 0, got %d\n%s", code, r.out.String())
	}
	if code := r.exec("plan", "--detailed-exitcode"); code != 2 {
		t.Errorf("plan --detailed-exitcode with changes exits 2, got %d", code)
	}
	if !strings.Contains(r.out.String(), "To apply, run: cf-infra apply") {
		t.Errorf("plan says how to apply:\n%s", r.out.String())
	}

	r.answers = []bool{false}
	if code := r.exec("apply"); code != 0 || len(r.fake.Writes()) != 0 {
		t.Errorf("a declined apply writes nothing and exits 0, got %d, writes %v", code, r.fake.Writes())
	}
	r.answers = []bool{true}
	if code := r.exec("apply"); code != 0 || !strings.Contains(r.out.String(), "Apply complete! 1 change applied.") {
		t.Errorf("apply exits 0, got %d\n%s", code, r.out.String())
	}
	if code := r.exec("plan", "--detailed-exitcode"); code != 0 {
		t.Errorf("plan --detailed-exitcode without changes exits 0, got %d\n%s", code, r.out.String())
	}
}

func TestExitCodeOnError(t *testing.T) {
	r := setup(t)
	if err := os.WriteFile(filepath.Join(r.dir, "zone.yaml"), []byte(strings.Replace(zoneYAML, "example.com", "missing.example", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"plan", "--detailed-exitcode"}, {"apply", "--auto-approve"}} {
		if code := r.exec(args...); code != 1 {
			t.Errorf("%v with a zone that cannot be found exits 1, got %d\n%s", args, code, r.out.String())
		}
	}
	if code := r.exec("validate"); code != 0 {
		t.Errorf("validate does not call the API, got %d\n%s", code, r.out.String())
	}
}

func TestMissingToken(t *testing.T) {
	root := NewRootCmd("test", "HEAD", Env{Printer: ui.New(&bytes.Buffer{}, &bytes.Buffer{}), Getenv: func(string) string { return "" }})
	root.SetArgs([]string{"plan", t.TempDir()})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), TokenEnv) {
		t.Fatalf("want an error naming %s, got %v", TokenEnv, err)
	}
}
