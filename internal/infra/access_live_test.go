//go:build live

package infra

// TestLiveAccess runs plan and apply for Access against a real account:
//
//	CFINFRA_LIVE_ACCESS_TOKEN_FILE=/path/to/token CFINFRA_LIVE_ACCESS_ZONE=example.com \
//	  go test -tags live -run TestLiveAccess ./internal/infra
//
// It writes to the account's Access, so it runs only when asked for each
// time. The token needs Access: Apps and Policies Write, Access:
// Service Tokens Read and Account Settings Read. The zone must be active,
// and the two hostnames the test uses (cf-infra-live-a and cf-infra-live-b
// under it) must have no DNS records, so that nothing is exposed. Each run
// names its objects cf-infra-live-<random>-*, and deletes only objects of
// that name, including any whose creation had an unknown outcome.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/write"
)

const liveHostPrefix = "cf-infra-live-"

func TestLiveAccess(t *testing.T) {
	tokenFile, zone := os.Getenv("CFINFRA_LIVE_ACCESS_TOKEN_FILE"), os.Getenv("CFINFRA_LIVE_ACCESS_ZONE")
	if tokenFile == "" || zone == "" {
		t.Skip("CFINFRA_LIVE_ACCESS_TOKEN_FILE and CFINFRA_LIVE_ACCESS_ZONE are not set")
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
	livePrefix := liveHostPrefix + hex.EncodeToString(rnd) + "-"
	cleanup := func() {
		for _, kind := range []string{"apps", "policies"} {
			items, err := c.List(ctx, "accounts/"+acc.ID+"/access/"+kind, nil)
			if err != nil {
				t.Errorf("cleanup: %v", err)
				return
			}
			for _, it := range items {
				var o struct{ ID, Name string }
				_ = json.Unmarshal(it, &o)
				if strings.HasPrefix(o.Name, livePrefix) {
					if _, err := c.Write(ctx, http.MethodDelete, "accounts/"+acc.ID+"/access/"+kind+"/"+o.ID, nil, cf.Idempotent); err != nil {
						t.Errorf("cleanup %s: %v", o.Name, err)
					}
				}
			}
		}
	}
	t.Cleanup(cleanup)

	ui.Disable()
	dir := t.TempDir()
	var out strings.Builder
	engine := func() *Engine { return &Engine{Client: newClient(), Printer: ui.New(&out, &out)} }
	step := func(name, manifest string, wantChanged int) *PlanResult {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "access.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		res, err := engine().Plan(ctx, []string{dir})
		if err != nil {
			t.Fatalf("%s: plan: %v\n%s", name, err, out.String())
		}
		if len(res.Changed()) != wantChanged || len(res.Failed()) > 0 {
			t.Fatalf("%s: want %d changed targets:\n%s", name, wantChanged, out.String())
		}
		t.Logf("%s: plan\n%s", name, out.String())
		return res
	}
	apply := func(name string, res *PlanResult) {
		t.Helper()
		out.Reset()
		if _, err := engine().Apply(ctx, res); err != nil {
			t.Fatalf("%s: apply: %v\n%s", name, err, out.String())
		}
	}
	hostA, hostB := liveHostPrefix+"a."+zone, liveHostPrefix+"b."+zone
	pol := func(include string) string {
		return policyDoc(livePrefix+"policy", "  decision: allow\n  include:\n"+include)
	}
	app := func(spec string) string { return appDoc(livePrefix+"app", spec) }

	// Create, then the next plan is empty.
	m := pol("    - email: live-a@example.com\n") + app("  domain: "+hostA+"\n  session_duration: 1h\n  policies: ["+livePrefix+"policy]\n")
	apply("create", step("create", m, 2))
	step("after create", m, 0)

	// Update fields of both, then the next plan is empty.
	m = pol("    - email: live-a@example.com\n    - email_domain: example.org\n") +
		app("  domain: "+hostA+"\n  session_duration: 2h\n  app_launcher_visible: false\n  policies: ["+livePrefix+"policy]\n")
	apply("update", step("update", m, 2))
	step("after update", m, 0)

	// Change the domain; the API rebuilds the destinations.
	m = strings.Replace(m, hostA, hostB, 1)
	apply("domain", step("domain", m, 1))
	step("after domain", m, 0)

	// A change made after plan stops apply without a write.
	m = strings.Replace(m, "session_duration: 2h", "session_duration: 3h", 1)
	res := step("changed after plan", m, 1)
	a := res.Changed()[0].Access
	path := "accounts/" + acc.ID + "/access/apps/" + a.ID
	body, err := c.Get(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	obj["auto_redirect_to_identity"] = obj["auto_redirect_to_identity"] != true
	if pols, ok := obj["policies"].([]any); ok {
		for i, x := range pols {
			m, _ := x.(map[string]any)
			pols[i] = map[string]any{"id": m["id"], "precedence": m["precedence"]}
		}
	}
	if _, err := c.Write(ctx, http.MethodPut, path, obj, cf.Idempotent); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	results, err := engine().Apply(ctx, res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(out.String(), "changed after plan") {
		t.Fatalf("want the app failed without a write: %v\n%s", err, out.String())
	}
}
