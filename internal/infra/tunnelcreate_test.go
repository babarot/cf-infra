package infra

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/write"
)

// noSecrets fails the test when text holds the connector token or the
// Tunnel secret the fake returns on creation, or the stand-in content of a
// record that names a Tunnel created by the same apply.
func noSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range []string{cffake.FakeTunnelToken, cffake.FakeTunnelSecret, manifest.PendingTunnel("")} {
		if strings.Contains(text, s) {
			t.Errorf("%s shows %q:\n%s", what, s, text)
		}
	}
}

func documents(t *testing.T, doc Document) string {
	t.Helper()
	j, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var md bytes.Buffer
	if err := doc.WriteMarkdown(&md); err != nil {
		t.Fatal(err)
	}
	return string(j) + "\n" + md.String()
}

// TestTunnelCreate checks that a Tunnel no account holds is created with
// its ingress, that a record naming it gets its address in the same apply,
// that the secrets in the creation's response show nowhere, and that the
// plan after apply is empty.
func TestTunnelCreate(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.accessManifest(tunnelDoc("home",
		"    - { hostname: app.example.com, service: http://localhost:3000 }\n"+
			"    - { service: http_status:404 }\n"))
	w.manifest(header("spec:\n  records:\n    - { name: app, type: CNAME, tunnel: home, proxied: true }\n"))
	res := w.plan()
	w.mustContain("+ Tunnel home", "will be created", "config_src: cloudflare", "+ app.example.com",
		"tunnel home (created by this apply)", "cloudflared tunnel token home")
	if c, _, _ := res.Counts(); c != 2 {
		t.Errorf("creates = %d, want the Tunnel and the record:\n%s", c, w.out.String())
	}
	noSecrets(t, "the plan", w.out.String())
	plan := documents(t, w.engine().PlanDocument(res))
	if !strings.Contains(plan, `"tunnel_created"`) || !strings.Contains(plan, `"resource":"tunnel"`) {
		t.Errorf("the plan document does not show the creation:\n%s", plan)
	}
	noSecrets(t, "the plan document", plan)

	w.out.Reset()
	results := w.applyOK(res)
	noSecrets(t, "the apply output", w.out.String())
	noSecrets(t, "the apply document", documents(t, w.engine().ApplyDocument(res, results)))

	tun, ok := fake.TunnelNamed(account, "home")
	if !ok || tun.ConfigSrc != "cloudflare" {
		t.Fatalf("the Tunnel was not created as config_src cloudflare: %+v", tun)
	}
	ingress, _ := fake.TunnelConfig(tun.ID)["ingress"].([]any)
	if len(ingress) != 2 {
		t.Errorf("ingress = %v", ingress)
	}
	state := w.state()
	want := `CNAME app.example.com "` + manifest.TunnelTarget(tun.ID) + `"`
	if !slices.ContainsFunc(state, func(s string) bool { return strings.HasPrefix(s, want) }) {
		t.Errorf("state does not hold %s:\n%s", want, strings.Join(state, "\n"))
	}
	w.planIsEmpty()
}

// TestTunnelCreateWithoutIngress checks that a Tunnel whose manifest
// writes no ingress is created and left without a configuration.
func TestTunnelCreateWithoutIngress(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.accessManifest("apiVersion: cf-infra/v1alpha1\nkind: Tunnel\nmetadata: { name: home }\nspec: {}\n")
	res := w.plan()
	w.mustContain("+ Tunnel home", "will be created")
	if strings.Contains(w.out.String(), "ingress") {
		t.Errorf("the plan shows an ingress:\n%s", w.out.String())
	}
	w.applyOK(res)
	tun, ok := fake.TunnelNamed(account, "home")
	if !ok || fake.TunnelConfig(tun.ID) != nil {
		t.Fatalf("want the Tunnel without a configuration: %v %v", ok, fake.TunnelConfig(tun.ID))
	}
	if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "configurations") {
		t.Errorf("a configuration was sent: %s", writes)
	}
	w.planIsEmpty()
}

// TestTunnelCreateStops checks that nothing is created when a Tunnel of
// the same name appears after plan, and that the zone whose record names
// it is not sent when the creation does not succeed.
func TestTunnelCreateStops(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before func(*cffake.Fake)
		want   string
	}{
		{"made after plan", func(f *cffake.Fake) { f.AddTunnel(account, "home") }, "was made after plan"},
		{"rejected", func(f *cffake.Fake) {
			f.AccessHook = func(method, path string) (int, int, bool) {
				if method == "POST" && strings.HasSuffix(path, "/cfd_tunnel") {
					return 400, 1000, false
				}
				return 0, 0, false
			}
		}, "create: failed"},
		{"unknown", func(f *cffake.Fake) {
			f.AccessHook = func(method, path string) (int, int, bool) {
				if method == "POST" && strings.HasSuffix(path, "/cfd_tunnel") {
					return 500, 1000, true
				}
				return 0, 0, false
			}
		}, "create: unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.accessManifest(tunnelDoc("home", "    - { hostname: app.example.com, service: http://localhost:3000 }\n    - { service: http_status:404 }\n"))
			w.manifest(header("spec:\n  records:\n    - { name: app, type: CNAME, tunnel: home, proxied: true }\n"))
			res := w.plan()
			tc.before(fake)
			before := len(fake.Writes())
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || len(results) != 2 || results[0].Ops[0].Outcome.Result == write.Succeeded || results[1].Blocked == nil {
				t.Fatalf("want the Tunnel stopped and the zone not run: %v\n%s", err, w.out.String())
			}
			w.mustContain(tc.want)
			writes := strings.Join(fake.Writes()[before:], ",")
			if strings.Contains(writes, "configurations") || strings.Contains(writes, "batch") {
				t.Errorf("writes after the Tunnel were sent: %s", writes)
			}
			if tc.name == "made after plan" && strings.Contains(writes, "cfd_tunnel") {
				t.Errorf("a creation was sent: %s", writes)
			}
			noSecrets(t, "the apply output", w.out.String())
		})
	}
}

// TestWithTunnelIDs checks that only the records plan marked get the new
// Tunnel's address, and that a marked record without an ID stops the zone.
func TestWithTunnelIDs(t *testing.T) {
	w := newWorld(t)
	w.fake()
	w.accessManifest(tunnelDoc("home", "    - { service: http_status:404 }\n"))
	w.manifest(header("spec:\n  records:\n" +
		"    - { name: app, type: CNAME, tunnel: home, proxied: true }\n" +
		"    - { name: note, type: TXT, content: \"pending-tunnel:home\" }\n"))
	res := w.plan()
	var z *Target
	for _, t := range res.Targets {
		if t.Kind == manifest.KindZone {
			z = t
		}
	}
	before := predictedState(z.DNS)
	p, err := withTunnelIDs(z.DNS, z.pending, map[string]string{"home": "abc"})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(predictedState(p), "\n")
	if !strings.Contains(got, `CNAME app.example.com "abc.cfargotunnel.com"`) || !strings.Contains(got, `TXT note.example.com "pending-tunnel:home"`) {
		t.Errorf("predicted:\n%s", got)
	}
	for _, f := range p.Batch.Posts {
		if f.Type == "CNAME" && *f.Content != "abc.cfargotunnel.com" {
			t.Errorf("post content = %s", *f.Content)
		}
	}
	if !slices.Equal(predictedState(z.DNS), before) {
		t.Errorf("the plan was changed")
	}
	if _, err := withTunnelIDs(z.DNS, z.pending, nil); err == nil || !strings.Contains(err.Error(), "has no ID") {
		t.Errorf("want an error without the ID: %v", err)
	}
}
