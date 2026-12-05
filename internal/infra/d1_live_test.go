//go:build live

package infra

// TestLiveD1 runs plan and apply for D1 databases against a real account:
//
//	CFINFRA_LIVE_D1_TOKEN_FILE=/path/to/token go test -tags live -run TestLiveD1 ./internal/infra
//
// It creates a database in the account, so it runs only when asked for
// each time. The token needs D1 Write and Account Settings Read, and the
// account needs room for one more database (the Free plan allows 10). It
// creates an empty database, cf-infra-live-<random>, with read replication
// auto, so that the creation is followed by its own write of read
// replication; switches read replication; and deletes the database of
// that name only at the end, including one whose creation had an unknown
// outcome. No table is written.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/d1"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/write"
)

func TestLiveD1(t *testing.T) {
	tokenFile := os.Getenv("CFINFRA_LIVE_D1_TOKEN_FILE")
	if tokenFile == "" {
		t.Skip("CFINFRA_LIVE_D1_TOKEN_FILE is not set")
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(raw))
	newClient := func() *cf.Client { return cf.New(cf.Options{Token: token, MaxRetries: -1}) }
	c := newClient()
	ctx := context.Background()
	accounts, err := resolve.Accounts(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := resolve.FindAccount(accounts, "")
	if err != nil {
		t.Fatal(err)
	}
	rnd := make([]byte, 4)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	name := liveHostPrefix + hex.EncodeToString(rnd)
	base := "accounts/" + acc.ID + "/d1/database/"
	t.Cleanup(func() {
		found, err := d1.Lookup(ctx, c, acc.ID, name)
		if err != nil {
			t.Errorf("cleanup %s: %v", name, err)
			return
		}
		if found == nil {
			return
		}
		// A database is deleted by its ID, after checking it has the
		// test's name.
		if found.Name != name || found.UUID == "" {
			t.Errorf("cleanup %s: the read returned database %s; nothing was deleted", name, found.Name)
			return
		}
		if _, err := c.Write(ctx, http.MethodDelete, base+found.UUID, nil, cf.Idempotent); err != nil {
			t.Errorf("cleanup %s: %v", name, err)
		}
	})

	ui.Disable()
	dir := t.TempDir()
	var out strings.Builder
	engine := func() *Engine { return &Engine{Client: newClient(), Printer: ui.New(&out, &out)} }
	doc := func(spec string) string {
		return "apiVersion: cf-infra/v1alpha1\nkind: D1Database\nmetadata: { name: " + name + " }\nspec:\n" + spec
	}
	step := func(label, manifests string, wantChanged int) *PlanResult {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "d1.yaml"), []byte(manifests), 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		res, err := engine().Plan(ctx, []string{dir})
		if err != nil {
			t.Fatalf("%s: plan: %v\n%s", label, err, out.String())
		}
		if len(res.Changed()) != wantChanged || len(res.Failed()) > 0 {
			t.Fatalf("%s: want %d changed targets:\n%s", label, wantChanged, out.String())
		}
		t.Logf("%s: plan\n%s", label, out.String())
		return res
	}
	apply := func(label string, res *PlanResult) {
		t.Helper()
		out.Reset()
		if _, err := engine().Apply(ctx, res); err != nil {
			t.Fatalf("%s: apply: %v\n%s", label, err, out.String())
		}
	}

	// A new database with a hint, checked against the create response, and
	// read replication auto, sent after the creation.
	m := doc("  primary_location_hint: weur\n  read_replication: { mode: auto }\n")
	apply("create", step("create", m, 1))
	step("after create", m, 0)

	// Read replication off; the hint is no longer compared.
	m = doc("  primary_location_hint: weur\n  read_replication: { mode: disabled }\n")
	apply("disable", step("disable", m, 1))
	step("after disable", m, 0)

	// A change made after plan stops apply without a write.
	m = doc("  read_replication: { mode: auto }\n")
	res := step("changed after plan", m, 1)
	db, err := d1.Lookup(ctx, c, acc.ID, name)
	if err != nil || db == nil {
		t.Fatalf("the database cannot be read: %v", err)
	}
	if _, err := c.Write(ctx, http.MethodPatch, base+db.UUID, map[string]any{"read_replication": map[string]any{"mode": "auto"}}, cf.Idempotent); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	results, err := engine().Apply(ctx, res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(out.String(), "changed after plan") {
		t.Fatalf("want the database failed without a write: %v\n%s", err, out.String())
	}
	step("after the change", m, 0)
}
