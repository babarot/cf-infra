package infra

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/write"
)

func tunnelDoc(name, ingress string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: Tunnel\nmetadata: { name: " + name + " }\nspec:\n  ingress:\n" + ingress + "---\n"
}

func rule(host, service string) map[string]any {
	r := map[string]any{"service": service}
	if host != "" {
		r["hostname"] = host
	}
	return r
}

// TestTunnelIngress checks that apply replaces only the ingress, keeps what
// cf-infra does not model, and that the next plan is empty.
func TestTunnelIngress(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	tun := fake.AddTunnel(account, "home")
	orq := map[string]any{"noTLSVerify": true}
	fake.SetTunnelConfig(tun.ID, map[string]any{
		"ingress": []any{
			map[string]any{"hostname": "grafana.example.com", "service": "http://localhost:3000", "originRequest": orq},
			map[string]any{"hostname": "old.example.com", "service": "http://localhost:9"},
			rule("", "http_status:404"),
		},
		"originRequest": map[string]any{"connectTimeout": float64(10)},
		"warp-routing":  map[string]any{"enabled": false},
	})
	w.accessManifest(tunnelDoc("home",
		"    - { hostname: grafana.example.com, service: http://localhost:3000 }\n"+
			"    - { hostname: wiki.example.com, service: http://localhost:8080 }\n"+
			"    - { service: http_status:404 }\n"))
	res := w.plan()
	w.mustContain("~ Tunnel home", "1 to create", "1 to destroy",
		"+ wiki.example.com", "- old.example.com", "grafana.example.com")
	w.applyOK(res)
	got := fake.TunnelConfig(tun.ID)
	want := []any{
		map[string]any{"hostname": "grafana.example.com", "service": "http://localhost:3000", "originRequest": orq},
		rule("wiki.example.com", "http://localhost:8080"),
		rule("", "http_status:404"),
	}
	if !reflect.DeepEqual(got["ingress"], want) {
		t.Errorf("ingress = %v", got["ingress"])
	}
	if got["originRequest"] == nil || got["warp-routing"] == nil {
		t.Errorf("fields cf-infra does not manage were dropped: %v", got)
	}
	w.planIsEmpty()
}

// TestTunnelChanges covers a changed service, a new order and a Tunnel that
// has no configuration yet.
func TestTunnelChanges(t *testing.T) {
	ingress := "    - { hostname: a.example.com, service: http://localhost:2 }\n" +
		"    - { hostname: b.example.com, service: http://localhost:1 }\n" +
		"    - { service: http_status:404 }\n"
	for _, tc := range []struct {
		name   string
		remote []any
		want   []string
	}{
		{"service", []any{rule("a.example.com", "http://localhost:1"), rule("b.example.com", "http://localhost:1"), rule("", "http_status:404")},
			[]string{"+ a.example.com", "- a.example.com"}},
		{"order", []any{rule("b.example.com", "http://localhost:1"), rule("a.example.com", "http://localhost:2"), rule("", "http_status:404")},
			[]string{"reordered"}},
		{"no configuration", nil, []string{"3 to create"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			tun := fake.AddTunnel(account, "home")
			if tc.remote != nil {
				fake.SetTunnelConfig(tun.ID, map[string]any{"ingress": tc.remote})
			}
			w.accessManifest(tunnelDoc("home", ingress))
			res := w.plan()
			w.mustContain(tc.want...)
			if len(res.Changed()) != 1 {
				t.Fatalf("want a change:\n%s", w.out.String())
			}
			w.applyOK(res)
			w.planIsEmpty()
		})
	}
}

// TestTunnelPlanErrors checks the Tunnels cf-infra cannot manage, beside
// one it creates.
func TestTunnelPlanErrors(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddTunnelWithSource(account, "laptop", "local")
	fake.AddTunnel(account, "home")
	w.accessManifest(tunnelDoc("laptop", "    - { service: http_status:404 }\n") +
		tunnelDoc("missing", "    - { service: http_status:404 }\n") +
		tunnelDoc("home", "    - { service: http_status:404 }\n"))
	res := w.plan()
	w.mustContain("config_src: local", "+ Tunnel missing", "will be created")
	if len(res.Failed()) != 1 || len(res.Changed()) != 2 {
		t.Errorf("want laptop left out, home planned and missing created:\n%s", w.out.String())
	}
}

// TestTunnelChangedAfterPlan checks that apply sends nothing when the
// configuration changed after plan.
func TestTunnelChangedAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	tun := fake.AddTunnel(account, "home")
	fake.SetTunnelConfig(tun.ID, map[string]any{"ingress": []any{rule("", "http_status:404")}})
	w.accessManifest(tunnelDoc("home", "    - { hostname: a.example.com, service: http://localhost:1 }\n    - { service: http_status:404 }\n"))
	res := w.plan()
	fake.SetTunnelConfig(tun.ID, map[string]any{"ingress": []any{rule("", "http_status:503")}})
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(w.out.String(), "changed after plan") {
		t.Fatalf("want a failure without a write: %v\n%s", err, w.out.String())
	}
	if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "configurations") {
		t.Errorf("the configuration was sent: %s", writes)
	}
}

// TestTunnelDependencies checks the edges of ADR-006: a Tunnel waits for
// the application of a hostname it routes, and the zone waits for the
// Tunnel its records name.
func TestTunnelDependencies(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddTunnel(account, "home")
	w.accessManifest(policyDoc("allow", "  decision: allow\n  include: [{ email: a@example.com }]\n") +
		appDoc("grafana", "  domain: grafana.example.com\n  policies: [allow]\n") +
		tunnelDoc("home", "    - { hostname: grafana.example.com, service: http://localhost:3000 }\n    - { service: http_status:404 }\n"))
	w.manifest(header("spec:\n  records:\n    - { name: grafana, type: CNAME, tunnel: home, proxied: true }\n"))
	res := w.plan()
	var kinds []string
	for _, t := range res.Changed() {
		kinds = append(kinds, t.Kind)
	}
	if strings.Join(kinds, ",") != "AccessPolicy,AccessApplication,Tunnel,Zone" {
		t.Fatalf("order = %v\n%s", kinds, w.out.String())
	}
	fake.AccessHook = func(method, path string) (int, int, bool) {
		if strings.HasSuffix(path, "/apps") {
			return 400, 1000, false
		}
		return 0, 0, false
	}
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || len(results) != 4 || results[2].Blocked == nil || results[3].Blocked == nil {
		t.Fatalf("want the Tunnel and the zone not run: %v\n%s", err, w.out.String())
	}
	w.mustContain("Tunnel home  not run: AccessApplication grafana, which it depends on, did not succeed")
	if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "configurations") || strings.Contains(writes, "batch") {
		t.Errorf("dependents were sent: %s", writes)
	}
}

func TestHostMatches(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"grafana.example.com", "grafana.example.com", true},
		{"grafana.example.com", "wiki.example.com", false},
		{"*.example.com", "grafana.example.com", true},
		{"grafana.example.com", "*.example.com", true},
		{"*.example.com", "*.a.example.com", true},
		{"*", "grafana.example.com", true},
		{"grafana.example.com", "grafana.example.com/admin", true},
		{"app-*.example.com", "app-1.example.com", true},
		{"*.example.com", "example.org", false},
	} {
		if got := hostMatches(tc.a, tc.b); got != tc.want {
			t.Errorf("hostMatches(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

// TestTunnelDependencyPatterns checks edges a plain comparison of names
// misses: a wildcard application, and a rule without a hostname that
// routes every hostname to a service.
func TestTunnelDependencyPatterns(t *testing.T) {
	for _, tc := range []struct {
		name, domain, ingress string
		want                  bool
	}{
		{"wildcard application", "'*.example.com'", "    - { hostname: grafana.example.com, service: http://localhost:3000 }\n    - { service: http_status:404 }\n", true},
		{"catch-all to a service", "grafana.example.com", "    - { service: http://localhost:3000 }\n", true},
		{"catch-all status only", "grafana.example.com", "    - { hostname: wiki.example.com, service: http://localhost:1 }\n    - { service: http_status:404 }\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.fake().AddTunnel(account, "home")
			w.accessManifest(policyDoc("allow", "  decision: allow\n  include: [{ email: a@example.com }]\n") +
				appDoc("grafana", "  domain: "+tc.domain+"\n  policies: [allow]\n") +
				tunnelDoc("home", tc.ingress))
			res := w.plan()
			var tun *Target
			for _, x := range res.Targets {
				if x.Kind == "Tunnel" {
					tun = x
				}
			}
			got := false
			for _, d := range tun.deps {
				got = got || d.Kind == "AccessApplication"
			}
			if got != tc.want {
				t.Errorf("Tunnel depends on the application: %v, want %v\n%s", got, tc.want, w.out.String())
			}
		})
	}
}

// TestTunnelZoneEdges checks that a zone waits for a Tunnel whose ingress
// routes every hostname, and for one its records name by address.
func TestTunnelZoneEdges(t *testing.T) {
	for _, tc := range []struct{ name, ingress, record string }{
		{"catch-all to a service", "    - { service: http://localhost:3000 }\n", "    - { name: www, type: CNAME, content: origin.example.net }\n"},
		{"address written out", "    - { hostname: a.example.org, service: http://localhost:1 }\n    - { service: http_status:404 }\n", "    - { name: www, type: CNAME, content: TUNNEL.cfargotunnel.com, proxied: true }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			tun := w.fake().AddTunnel(account, "home")
			w.accessManifest(tunnelDoc("home", tc.ingress))
			w.manifest(header("spec:\n  records:\n" + strings.ReplaceAll(tc.record, "TUNNEL", tun.ID)))
			res := w.plan()
			for _, z := range res.Targets {
				if z.Kind != "Zone" {
					continue
				}
				if len(z.deps) != 1 || z.deps[0].Kind != "Tunnel" {
					t.Errorf("the zone does not depend on the Tunnel:\n%s", w.out.String())
				}
			}
		})
	}
}

// TestTunnelRemovedRuleFields checks that a removed rule's unmodeled fields
// are named, and that dropping originRequest.access is refused.
func TestTunnelRemovedRuleFields(t *testing.T) {
	for _, tc := range []struct {
		name string
		orq  map[string]any
		fail bool
	}{
		{"noTLSVerify", map[string]any{"noTLSVerify": true}, false},
		{"access", map[string]any{"access": map[string]any{"required": true, "teamName": "acme"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			tun := fake.AddTunnel(account, "home")
			fake.SetTunnelConfig(tun.ID, map[string]any{"ingress": []any{
				map[string]any{"hostname": "old.example.com", "service": "http://localhost:1", "originRequest": tc.orq},
				rule("", "http_status:404"),
			}})
			w.accessManifest(tunnelDoc("home", "    - { hostname: new.example.com, service: http://localhost:1 }\n    - { service: http_status:404 }\n"))
			res := w.plan()
			if tc.fail {
				w.mustContain("has originRequest.access")
				if len(res.Failed()) != 1 {
					t.Errorf("want the Tunnel left out:\n%s", w.out.String())
				}
				return
			}
			w.mustContain("the removed rule old.example.com holds originRequest, which no rule keeps")
		})
	}
}
