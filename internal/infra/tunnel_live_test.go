//go:build live

package infra

// TestLiveTunnel runs plan and apply for a Tunnel's ingress against a real
// account:
//
//	CFINFRA_LIVE_TUNNEL_TOKEN_FILE=/path/to/token CFINFRA_LIVE_TUNNEL_ZONE=example.com \
//	  go test -tags live -run TestLiveTunnel ./internal/infra
//
// It writes to the account's Tunnels, so it runs only when asked for each
// time. The token needs Cloudflare Tunnel Write and Account Settings
// Read. It creates one Tunnel that never connects, named
// cf-infra-live-<random>, and deletes it at the end; the Tunnel's secret is
// never read. The ingress routes hostnames under the zone
// (cf-infra-live-a and cf-infra-live-b), which must have no DNS records.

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
	"github.com/babarot/cf-infra/internal/tunnel"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/write"
)

func TestLiveTunnel(t *testing.T) {
	tokenFile, zone := os.Getenv("CFINFRA_LIVE_TUNNEL_TOKEN_FILE"), os.Getenv("CFINFRA_LIVE_TUNNEL_ZONE")
	if tokenFile == "" || zone == "" {
		t.Skip("CFINFRA_LIVE_TUNNEL_TOKEN_FILE and CFINFRA_LIVE_TUNNEL_ZONE are not set")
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
	base := "accounts/" + acc.ID + "/cfd_tunnel"
	// Delete every Tunnel of this run's name, including one whose creation
	// had an unknown outcome.
	t.Cleanup(func() {
		list, err := resolve.Tunnels(ctx, c, acc.ID)
		if err != nil {
			t.Errorf("cleanup: %v", err)
			return
		}
		for _, x := range list {
			if x.Name == name {
				if _, err := c.Write(ctx, http.MethodDelete, base+"/"+x.ID, nil, cf.Idempotent); err != nil {
					t.Errorf("cleanup %s: %v", x.Name, err)
				}
			}
		}
	})
	created, err := c.Write(ctx, http.MethodPost, base, map[string]any{"name": name, "config_src": "cloudflare"}, cf.NonIdempotent)
	if err != nil {
		t.Fatal(err)
	}
	var tun struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &tun); err != nil || tun.ID == "" {
		t.Fatalf("the created Tunnel has no ID: %v", err)
	}

	ui.Disable()
	dir := t.TempDir()
	var out strings.Builder
	engine := func() *Engine { return &Engine{Client: newClient(), Printer: ui.New(&out, &out)} }
	step := func(label, ingress string, wantChanged int) *PlanResult {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "tunnel.yaml"), []byte(tunnelDoc(name, ingress)), 0o644); err != nil {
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
	hostA, hostB := liveHostPrefix+"a."+zone, liveHostPrefix+"b."+zone
	catchAll := "    - { service: http_status:404 }\n"

	// A new Tunnel has no configuration; the first apply writes one.
	in := "    - { hostname: " + hostA + ", service: http://localhost:3000 }\n" + catchAll
	apply("create", step("create", in, 1))
	step("after create", in, 0)

	// A rule keeps an originRequest cf-infra does not model when its
	// service changes and a rule is added.
	cfg, err := tunnel.Fetch(ctx, c, acc.ID, tun.ID)
	if err != nil {
		t.Fatal(err)
	}
	rules, _ := cfg["ingress"].([]any)
	first, _ := rules[0].(map[string]any)
	first["originRequest"] = map[string]any{"noTLSVerify": true}
	if _, err := c.Write(ctx, http.MethodPut, base+"/"+tun.ID+"/configurations", map[string]any{"config": cfg}, cf.Idempotent); err != nil {
		t.Fatal(err)
	}
	in = "    - { hostname: " + hostA + ", service: http://localhost:3001 }\n" +
		"    - { hostname: " + hostB + ", service: http://localhost:8080 }\n" + catchAll
	apply("update", step("update", in, 1))
	step("after update", in, 0)
	cfg, err = tunnel.Fetch(ctx, c, acc.ID, tun.ID)
	if err != nil {
		t.Fatal(err)
	}
	rules, _ = cfg["ingress"].([]any)
	first, _ = rules[0].(map[string]any)
	if orq, _ := first["originRequest"].(map[string]any); orq["noTLSVerify"] != true {
		t.Errorf("originRequest was not kept: %v", first)
	}

	// The same rules in another order are a change.
	in = "    - { hostname: " + hostB + ", service: http://localhost:8080 }\n" +
		"    - { hostname: " + hostA + ", service: http://localhost:3001 }\n" + catchAll
	apply("reorder", step("reorder", in, 1))
	step("after reorder", in, 0)

	// A change made after plan stops apply without a write.
	in = "    - { hostname: " + hostB + ", service: http://localhost:8081 }\n" + catchAll
	res := step("changed after plan", in, 1)
	cfg, err = tunnel.Fetch(ctx, c, acc.ID, tun.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg["ingress"] = []any{map[string]any{"service": "http_status:503"}}
	if _, err := c.Write(ctx, http.MethodPut, base+"/"+tun.ID+"/configurations", map[string]any{"config": cfg}, cf.Idempotent); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	results, err := engine().Apply(ctx, res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(out.String(), "changed after plan") {
		t.Fatalf("want the Tunnel failed without a write: %v\n%s", err, out.String())
	}
}
