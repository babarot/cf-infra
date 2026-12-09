package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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
	// stderr, when set, takes standard error apart from out.
	stderr *bytes.Buffer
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
	var errw io.Writer = &r.out
	if r.stderr != nil {
		r.stderr.Reset()
		errw = r.stderr
	}
	env := Env{
		Printer: ui.New(&r.out, errw),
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

// TestValidateCountsEveryKind checks that validate counts the documents
// of every kind, not only zones.
func TestValidateCountsEveryKind(t *testing.T) {
	r := setup(t)
	if err := os.WriteFile(filepath.Join(r.dir, "app.yaml"), []byte("apiVersion: cf-infra/v1alpha1\nkind: Worker\nmetadata: { name: app }\nspec: {}\n---\napiVersion: cf-infra/v1alpha1\nkind: D1Database\nmetadata: { name: app }\nspec: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := r.exec("validate"); code != 0 || !strings.Contains(r.out.String(), "3 manifests are valid") {
		t.Errorf("validate exits 0 and counts 3 documents, got %d\n%s", code, r.out.String())
	}
}

func TestMissingToken(t *testing.T) {
	root := NewRootCmd("test", "HEAD", Env{Printer: ui.New(&bytes.Buffer{}, &bytes.Buffer{}), Getenv: func(string) string { return "" }})
	root.SetArgs([]string{"plan", t.TempDir()})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), TokenEnv) {
		t.Fatalf("want an error naming %s, got %v", TokenEnv, err)
	}
}

// TestOutputFormats checks that json and markdown put only the document on
// standard output.
func TestOutputFormats(t *testing.T) {
	r := setup(t)
	r.stderr = &bytes.Buffer{}
	if code := r.exec("plan", "-o", "json"); code != 0 {
		t.Fatalf("plan -o json exits 0, got %d\n%s%s", code, r.out.String(), r.stderr.String())
	}
	var doc struct {
		FormatVersion int    `json:"format_version"`
		Command       string `json:"command"`
		Summary       struct{ Create int }
		Changes       []struct {
			Target, Resource, Action, Name, Field, Status string
			Details                                       []struct {
				Field, Action string
				After         any
			}
		}
	}
	if err := json.Unmarshal(r.out.Bytes(), &doc); err != nil {
		t.Fatalf("standard output is not JSON: %v\n%s", err, r.out.String())
	}
	if doc.FormatVersion != 1 || doc.Command != "plan" || doc.Summary.Create != 1 || len(doc.Changes) != 1 {
		t.Fatalf("document: %+v", doc)
	}
	c := doc.Changes[0]
	if c.Target != "Zone example.com" || c.Resource != "dns_records" || c.Action != "create" || c.Name != "www" || c.Field != "A" ||
		len(c.Details) != 1 || c.Details[0].After != "192.0.2.1" {
		t.Errorf("change: %+v", c)
	}

	if code := r.exec("plan", "-o", "markdown"); code != 0 || !strings.HasPrefix(r.out.String(), "### Plan: 1 to create, 0 to update, 0 to destroy") ||
		!strings.Contains(r.out.String(), "| + | dns&#95;records | <code>www</code> | <code>A.record</code> |  | <code>192.0.2.1</code> |") {
		t.Errorf("plan -o markdown, exit %d:\n%s", code, r.out.String())
	}
	if code := r.exec("plan", "-o", "yaml"); code != 1 {
		t.Errorf("an unknown format exits 1, got %d", code)
	}
	if code := r.exec("apply", "-o", "json"); code != 1 || len(r.fake.Writes()) != 0 {
		t.Errorf("apply -o json without --auto-approve exits 1 and writes nothing, got %d", code)
	}

	if code := r.exec("apply", "-o", "json", "--auto-approve"); code != 0 {
		t.Fatalf("apply -o json exits 0, got %d\n%s%s", code, r.out.String(), r.stderr.String())
	}
	var applied struct {
		Command string
		Summary struct{ Applied *int }
		Changes []struct{ Status string }
	}
	if err := json.Unmarshal(r.out.Bytes(), &applied); err != nil {
		t.Fatalf("standard output is not JSON: %v\n%s", err, r.out.String())
	}
	if applied.Command != "apply" || applied.Summary.Applied == nil || *applied.Summary.Applied != 1 || applied.Changes[0].Status != "applied" {
		t.Errorf("apply document: %s", r.out.String())
	}
	if code := r.exec("plan", "-o", "json"); code != 0 || !strings.Contains(r.out.String(), `"changes": []`) {
		t.Errorf("a plan without changes lists none, exit %d:\n%s", code, r.out.String())
	}
}
