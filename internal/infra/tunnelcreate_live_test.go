//go:build live

package infra

// TestLiveTunnelCreate runs plan and apply against a real account for a
// Tunnel no account holds, with its ingress and a DNS record that names it:
//
//	CFINFRA_LIVE_TUNNEL_TOKEN_FILE=/path/to/token CFINFRA_LIVE_TUNNEL_ZONE=example.com \
//	  go test -tags live -run TestLiveTunnelCreate ./internal/infra
//
// It writes to the account's Tunnels and the zone's records, so it runs
// only when asked for each time. The token needs Cloudflare Tunnel Write
// and Account Settings Read, and Zone Read and DNS Write on the zone. It
// creates one Tunnel that never connects, named cf-infra-live-<random>,
// and one proxied CNAME of the same name in the zone, which must not
// exist, and deletes both at the end. The output of plan and apply is
// checked not to hold the secrets the creation returns; the test itself
// never reads them.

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
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/tunnel"
	"github.com/babarot/cf-infra/internal/ui"
)

func TestLiveTunnelCreate(t *testing.T) {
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
	zones, err := resolve.Zones(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	z, err := resolve.FindZone(zones, zone, "")
	if err != nil {
		t.Fatal(err)
	}
	rnd := make([]byte, 4)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	name := liveHostPrefix + hex.EncodeToString(rnd)
	host := name + "." + zone
	records, err := dns.Fetch(ctx, c, z.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Name == host {
			t.Fatalf("%s already has a record", host)
		}
	}
	// Delete the record and every Tunnel of this run's name, including one
	// whose creation had an unknown outcome. The record goes first: a
	// Tunnel with a record pointing to it may not be deletable.
	t.Cleanup(func() {
		records, err := dns.Fetch(ctx, c, z.ID)
		if err != nil {
			t.Errorf("cleanup: %v", err)
		}
		for _, r := range records {
			if r.Name == host {
				if _, err := c.Write(ctx, http.MethodDelete, "zones/"+z.ID+"/dns_records/"+r.ID, nil, cf.Idempotent); err != nil {
					t.Errorf("cleanup %s: %v", host, err)
				}
			}
		}
		list, err := resolve.Tunnels(ctx, c, acc.ID)
		if err != nil {
			t.Errorf("cleanup: %v", err)
			return
		}
		for _, x := range list {
			if x.Name == name {
				if _, err := c.Write(ctx, http.MethodDelete, "accounts/"+acc.ID+"/cfd_tunnel/"+x.ID, nil, cf.Idempotent); err != nil {
					t.Errorf("cleanup %s: %v", x.Name, err)
				}
			}
		}
	})

	ui.Disable()
	dir := t.TempDir()
	tunnelYAML := tunnelDoc(name, "    - { hostname: "+host+", service: http://localhost:3000 }\n    - { service: http_status:404 }\n")
	zoneYAML := "apiVersion: cf-infra/v1alpha1\nkind: Zone\nmetadata:\n  name: " + zone + "\nspec:\n  records:\n    - { name: " + name + ", type: CNAME, tunnel: " + name + ", proxied: true }\n"
	if err := os.WriteFile(filepath.Join(dir, "tunnel.yaml"), []byte(tunnelYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "zone.yaml"), []byte(zoneYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	engine := func() *Engine { return &Engine{Client: newClient(), Printer: ui.New(&out, &out)} }
	plan := func(label string) *PlanResult {
		t.Helper()
		out.Reset()
		res, err := engine().Plan(ctx, []string{dir})
		if err != nil {
			t.Fatalf("%s: plan: %v\n%s", label, err, out.String())
		}
		if len(res.Failed()) > 0 {
			t.Fatalf("%s: targets left out:\n%s", label, out.String())
		}
		t.Logf("%s: plan\n%s", label, out.String())
		return res
	}

	res := plan("create")
	if len(res.Changed()) != 2 || !strings.Contains(out.String(), "tunnel "+name+" (created by this apply)") {
		t.Fatalf("want the Tunnel created and the record naming it:\n%s", out.String())
	}
	if strings.Contains(out.String(), manifest.PendingTunnel("")) {
		t.Errorf("the plan shows the stand-in content:\n%s", out.String())
	}
	out.Reset()
	results, err := engine().Apply(ctx, res)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out.String())
	}
	t.Logf("apply\n%s", out.String())
	// The output never holds a secret: the token and the credentials are
	// long base64 or JSON values, and the only values printed are names,
	// counts and timings. A token starts with "eyJ".
	doc := documents(t, engine().ApplyDocument(res, results))
	for _, text := range []string{out.String(), doc} {
		if strings.Contains(text, "eyJ") || strings.Contains(text, "TunnelSecret") || strings.Contains(text, manifest.PendingTunnel("")) {
			t.Errorf("the apply output holds a secret or the stand-in:\n%s", text)
		}
	}

	list, err := resolve.Tunnels(ctx, c, acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	tun, err := resolve.FindTunnel(list, name)
	if err != nil || tun.ConfigSrc != tunnel.ConfigSource {
		t.Fatalf("the Tunnel was not created with config_src cloudflare: %+v %v", tun, err)
	}
	records, err = dns.Fetch(ctx, c, z.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range records {
		found = found || (r.Name == host && r.Type == "CNAME" && r.Content == manifest.TunnelTarget(tun.ID) && r.Proxied)
	}
	if !found {
		t.Errorf("the record does not point to the new Tunnel")
	}
	if res := plan("after create"); len(res.Changed()) != 0 {
		t.Errorf("the plan after apply is not empty:\n%s", out.String())
	}
}
