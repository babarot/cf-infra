package infra

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

const account = "acc-acme"

func (w *world) accessManifest(body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, "access.yaml"), []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func policyDoc(name, spec string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: AccessPolicy\nmetadata: { name: " + name + " }\nspec:\n" + spec + "---\n"
}

func appDoc(name, spec string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: AccessApplication\nmetadata: { name: " + name + " }\nspec:\n" + spec + "---\n"
}

func emailRule(e string) map[string]any { return map[string]any{"email": map[string]any{"email": e}} }

func (w *world) mustContain(s ...string) {
	w.t.Helper()
	for _, x := range s {
		if !strings.Contains(w.out.String(), x) {
			w.t.Errorf("output does not show %q:\n%s", x, w.out.String())
		}
	}
}

func (w *world) applyOK(res *PlanResult) []ApplyResult {
	w.t.Helper()
	results, err := w.engine().Apply(context.Background(), res)
	if err != nil {
		w.t.Fatalf("apply: %v\n%s", err, w.out.String())
	}
	return results
}

func (w *world) planIsEmpty() {
	w.t.Helper()
	w.out.Reset()
	if again := w.plan(); len(again.Changed()) > 0 || len(again.Failed()) > 0 {
		w.t.Errorf("the plan after apply is not empty:\n%s", w.out.String())
	}
}

// TestAccessCreate checks that a new policy and a new application that
// names it are created in order, the application with the policy's new
// ID, and that the next plan is empty.
func TestAccessCreate(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.accessManifest(policyDoc("allow-family", "  decision: allow\n  include:\n    - email: alice@example.com\n    - email_domain: example.org\n") +
		appDoc("grafana", "  domain: grafana.example.com\n  session_duration: 12h\n  policies: [allow-family]\n"))
	res := w.plan()
	w.mustContain("+ AccessPolicy allow-family", "will be created", "+ include", "email: alice@example.com, email_domain: example.org",
		"+ AccessApplication grafana", "+ policies", "[allow-family]", "allow-family is created by this plan", "Plan: + 2 to create")
	w.applyOK(res)
	writes := strings.Join(fake.Writes(), ",")
	if !strings.HasPrefix(writes, "POST /accounts/acc-acme/access/policies,POST /accounts/acc-acme/access/apps") {
		t.Errorf("writes: %s", writes)
	}
	pols, apps := fake.Policies(account), fake.Apps(account)
	if len(pols) != 1 || len(apps) != 1 {
		t.Fatalf("want one policy and one app, got %d and %d", len(pols), len(apps))
	}
	refs, _ := apps[0]["policies"].([]any)
	if len(refs) != 1 || field(refs[0], "id") != pols[0]["id"] || apps[0]["session_duration"] != "12h" {
		t.Errorf("the app does not use the new policy: %v", apps[0])
	}
	w.planIsEmpty()
}

// TestAccessUpdateKeepsUnmanagedFields checks that an update changes only
// what the manifest writes, shows who else uses a policy, and converges.
func TestAccessUpdateKeepsUnmanagedFields(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	pid := fake.AddPolicy(account, map[string]any{"name": "allow-owner", "decision": "allow", "session_duration": "730h",
		"include": []any{emailRule("owner@example.com"), emailRule("old@example.com")}, "exclude": []any{}, "require": []any{}})
	fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com", "http_only_cookie_attribute": false,
		"allowed_idps": []any{"idp-1"}, "policies": []any{map[string]any{"id": pid, "precedence": float64(1)}}})
	fake.AddApp(account, map[string]any{"name": "legacy", "domain": "legacy.example.com", "policies": []any{map[string]any{"id": pid, "precedence": float64(1)}}})
	w.accessManifest(policyDoc("allow-owner", "  include:\n    - email: owner@example.com\n    - email: carol@example.com\n") +
		appDoc("wiki", "  session_duration: 168h\n"))
	res := w.plan()
	w.mustContain("~ AccessPolicy allow-owner", "- email  old@example.com", "+ email  carol@example.com",
		"used by 2 applications: legacy (not in manifests), wiki", "~ session_duration  24h → 168h")
	w.applyOK(res)
	// An application's policies are sent as {id, precedence} only, never
	// with the contents the read returns.
	for _, b := range fake.AccessBodies() {
		if b["name"] != "wiki" {
			continue
		}
		list, _ := b["policies"].([]any)
		for _, x := range list {
			if m, _ := x.(map[string]any); len(m) != 2 {
				t.Errorf("wiki's policies were sent with their contents: %v", x)
			}
		}
	}
	pol := fake.Policies(account)[0]
	if pol["session_duration"] != "730h" || pol["decision"] != "allow" {
		t.Errorf("fields the manifest does not write changed: %v", pol)
	}
	for _, a := range fake.Apps(account) {
		if a["name"] == "wiki" && (a["http_only_cookie_attribute"] != false || len(listOf(a["allowed_idps"])) != 1 || a["session_duration"] != "168h") {
			t.Errorf("wiki lost fields the manifest does not write: %v", a)
		}
	}
	w.planIsEmpty()
}

// TestAccessPolicyOrder checks that a reordered policies list is a change
// and a reordered rule list is not.
func TestAccessPolicyOrder(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	a := fake.AddPolicy(account, map[string]any{"name": "a", "decision": "allow", "include": []any{emailRule("x@example.com"), emailRule("y@example.com")}})
	b := fake.AddPolicy(account, map[string]any{"name": "b", "decision": "allow", "include": []any{emailRule("z@example.com")}})
	fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com", "policies": []any{
		map[string]any{"id": a, "precedence": float64(1)}, map[string]any{"id": b, "precedence": float64(2)}}})
	w.accessManifest(policyDoc("a", "  include:\n    - email: y@example.com\n    - email: x@example.com\n") + appDoc("wiki", "  policies: [b, a]\n"))
	res := w.plan()
	if len(res.Changed()) != 1 || res.Changed()[0].Name != "wiki" {
		t.Fatalf("want only wiki to change:\n%s", w.out.String())
	}
	w.mustContain("~ policies  [a, b] → [b, a]")
	w.applyOK(res)
	w.planIsEmpty()
}

// TestAccessDomainChange checks that a domain change is sent without the
// old destinations, and that an application with other destinations is
// left out instead.
func TestAccessDomainChange(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com"})
	fake.AddApp(account, map[string]any{"name": "multi", "domain": "a.example.com", "destinations": []any{
		map[string]any{"type": "public", "uri": "a.example.com"}, map[string]any{"type": "public", "uri": "b.example.com"}}})
	w.accessManifest(appDoc("wiki", "  domain: docs.example.com\n") + appDoc("multi", "  domain: c.example.com\n"))
	res := w.plan()
	w.mustContain("~ domain  wiki.example.com → docs.example.com", "wiki.example.com is no longer protected by Access", "↳ destinations  wiki.example.com → docs.example.com", "it has destinations other than a.example.com")
	if len(res.Failed()) != 1 {
		t.Fatalf("want multi left out:\n%s", w.out.String())
	}
	if _, err := w.engine().Apply(context.Background(), res); err == nil {
		t.Errorf("apply with a target left out should fail")
	}
	for _, a := range fake.Apps(account) {
		if a["name"] == "wiki" {
			d := listOf(a["destinations"])
			if a["domain"] != "docs.example.com" || len(d) != 1 || field(d[0], "uri") != "docs.example.com" {
				t.Errorf("wiki: %v", a)
			}
		}
	}
}

// TestAccessDependencies checks ADR-006: a target left out at plan leaves
// out what depends on it, and one that does not succeed at apply stops
// what depends on it.
func TestAccessDependencies(t *testing.T) {
	t.Run("plan", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		fake.AddApp(account, map[string]any{"name": "grafana", "domain": "grafana.example.com"})
		fake.AddApp(account, map[string]any{"name": "grafana", "domain": "grafana2.example.com"})
		w.accessManifest(appDoc("grafana", "  session_duration: 1h\n"))
		w.manifest(header("spec:\n  records:\n    - { name: grafana, type: CNAME, content: origin.example.net }\n"))
		res := w.plan()
		w.mustContain("2 applications are named grafana", "it depends on AccessApplication grafana, which is left out of the plan")
		if len(res.Failed()) != 2 || len(res.Changed()) != 0 {
			t.Errorf("want both left out:\n%s", w.out.String())
		}
	})
	for _, tc := range []struct {
		name   string
		status int
		apply  bool
		want   write.Result
	}{{"rejected", 400, false, write.Failed}, {"unknown", 502, true, write.Unknown}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.accessManifest(policyDoc("allow", "  decision: allow\n  include: [{ email: a@example.com }]\n") +
				appDoc("grafana", "  domain: grafana.example.com\n  policies: [allow]\n"))
			w.manifest(header("spec:\n  records:\n    - { name: grafana, type: CNAME, content: origin.example.net }\n"))
			res := w.plan()
			fake.AccessHook = func(method, path string) (int, int, bool) {
				if strings.HasSuffix(path, "/policies") {
					return tc.status, 1000, tc.apply
				}
				return 0, 0, false
			}
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || len(results) != 3 || stoppedWith(results[0]) != tc.want || results[1].Blocked == nil || results[2].Blocked == nil {
				t.Fatalf("want the policy %s and the rest not run: %v\n%s", tc.want, err, w.out.String())
			}
			w.mustContain("AccessApplication grafana  not run: AccessPolicy allow, which it depends on, did not succeed",
				"Zone example.com  not run: AccessPolicy allow, which it depends on, did not succeed")
			if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "apps") || strings.Contains(writes, "batch") {
				t.Errorf("dependents were sent: %s", writes)
			}
		})
	}
}

// TestAccessChangedAfterPlan checks that an object changed between plan
// and apply is not sent.
func TestAccessChangedAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	id := fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com"})
	w.accessManifest(appDoc("wiki", "  session_duration: 1h\n"))
	res := w.plan()
	fake.SetAppField(account, id, "allowed_idps", []any{"idp-9"})
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Failed {
		t.Fatalf("want failed: %v\n%s", err, w.out.String())
	}
	w.mustContain("it changed after plan (allowed_idps)")
	if len(fake.Writes()) != 0 {
		t.Errorf("sent: %v", fake.Writes())
	}
}

// TestAccessServiceTokens checks that a service token is written by name,
// and that a token list the token cannot read fails only the policies that
// name one.
func TestAccessServiceTokens(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	tok := fake.AddServiceToken(account, "github-actions")
	fake.AddPolicy(account, map[string]any{"name": "ci", "decision": "non_identity", "include": []any{map[string]any{"service_token": map[string]any{"token_id": tok}}}})
	w.accessManifest(policyDoc("ci", "  decision: non_identity\n  include:\n    - service_token: github-actions\n") +
		policyDoc("people", "  decision: allow\n  include: [{ email: a@example.com }]\n"))
	if res := w.plan(); len(res.Changed()) != 1 || len(res.Failed()) != 0 {
		t.Errorf("want only people created:\n%s", w.out.String())
	}
	fake.TokensStatus = 403
	w.out.Reset()
	res := w.plan()
	if len(res.Failed()) != 1 || res.Failed()[0].Name != "ci" {
		t.Errorf("want ci left out:\n%s", w.out.String())
	}
	w.mustContain("service tokens cannot be listed")
}

// TestAccessAppOwnPolicy checks that an application with a policy of its
// own is left out when the manifest writes its policies.
func TestAccessAppOwnPolicy(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	pid := fake.AddPolicy(account, map[string]any{"name": "own", "decision": "allow", "reusable": false, "include": []any{emailRule("a@example.com")}})
	fake.AddPolicy(account, map[string]any{"name": "shared", "decision": "allow", "include": []any{emailRule("b@example.com")}})
	fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com", "policies": []any{map[string]any{"id": pid, "precedence": float64(1)}}})
	w.accessManifest(appDoc("wiki", "  policies: [shared]\n"))
	if res := w.plan(); len(res.Failed()) != 1 {
		t.Errorf("want wiki left out:\n%s", w.out.String())
	}
	w.mustContain("a policy of its own")
}

var _ = cffake.Record{}

func field(v any, key string) any {
	m, _ := v.(map[string]any)
	return m[key]
}

func listOf(v any) []any {
	l, _ := v.([]any)
	return l
}

// TestAccessDependenciesThroughUnchanged checks the dependency gaps the
// review found: an unchanged application between a policy and a zone, an
// application that names no policies, and an application whose account
// cannot be read.
func TestAccessDependenciesThroughUnchanged(t *testing.T) {
	setup := func(t *testing.T, app string) (*world, *cffake.Fake) {
		w := newWorld(t)
		fake := w.fake()
		pid := fake.AddPolicy(account, map[string]any{"name": "allow", "decision": "allow", "include": []any{emailRule("a@example.com")}})
		fake.AddApp(account, map[string]any{"name": "grafana", "domain": "grafana.example.com", "policies": []any{map[string]any{"id": pid, "precedence": float64(1)}}})
		w.accessManifest(policyDoc("allow", "  include: [{ email: b@example.com }]\n") + appDoc("grafana", app))
		w.manifest(header("spec:\n  records:\n    - { name: grafana, type: CNAME, content: origin.example.net }\n"))
		return w, fake
	}
	for name, app := range map[string]string{"unchanged app": "  policies: [allow]\n", "no policies written": "  session_duration: 1h\n"} {
		t.Run(name+"/apply", func(t *testing.T) {
			w, fake := setup(t, app)
			res := w.plan()
			fake.AccessHook = func(method, path string) (int, int, bool) {
				if strings.Contains(path, "/policies") {
					return 502, 0, false
				}
				return 0, 0, false
			}
			if _, err := w.engine().Apply(context.Background(), res); err == nil {
				t.Fatal("apply should fail")
			}
			if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "batch") || strings.Contains(writes, "/apps") {
				t.Errorf("dependents were sent after the policy failed: %s\n%s", writes, w.out.String())
			}
		})
	}
	t.Run("no policies written/plan", func(t *testing.T) {
		w, fake := setup(t, "  session_duration: 1h\n")
		fake.AddPolicy(account, map[string]any{"name": "allow", "decision": "allow", "include": []any{}})
		res := w.plan()
		if len(res.Changed()) != 0 {
			t.Errorf("a policy left out should leave out the app and the zone:\n%s", w.out.String())
		}
	})
	t.Run("account unreadable", func(t *testing.T) {
		w, fake := setup(t, "  session_duration: 1h\n")
		fake.TokensStatus = 0
		w.accessManifest(strings.Replace(appDoc("grafana", "  session_duration: 1h\n"), "{ name: grafana }", "{ name: grafana, account: nobody }", 1))
		res := w.plan()
		if len(res.Changed()) != 0 {
			t.Errorf("an app whose account cannot be read should leave out the zones:\n%s", w.out.String())
		}
	})
}

// TestAccessReviewCases covers the review's other findings: one object
// written by two documents, and an application with a policy of its own
// that the manifest would update without writing its policies.
func TestAccessReviewCases(t *testing.T) {
	t.Run("two documents", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		w.accessManifest(policyDoc("allow", "  decision: allow\n  include: [{ email: a@example.com }]\n") +
			strings.Replace(policyDoc("allow", "  decision: allow\n  include: [{ email: b@example.com }]\n"), "{ name: allow }", "{ name: allow, account: acme }", 1))
		res := w.plan()
		if len(res.Failed()) != 2 || len(fake.Writes()) != 0 {
			t.Errorf("want both left out:\n%s", w.out.String())
		}
		w.mustContain("is written by two documents")
	})
	t.Run("own policy", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		pid := fake.AddPolicy(account, map[string]any{"name": "own", "decision": "allow", "reusable": false, "include": []any{emailRule("a@example.com")}})
		fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com", "policies": []any{map[string]any{"id": pid, "precedence": float64(1)}}})
		w.accessManifest(appDoc("wiki", "  session_duration: 1h\n"))
		if res := w.plan(); len(res.Failed()) != 1 {
			t.Errorf("want wiki left out:\n%s", w.out.String())
		}
	})
}

// TestAccessDependencyWithOwnPolicy: an unchanged application that has a
// policy of its own besides a reusable one still depends on the reusable
// one.
func TestAccessDependencyWithOwnPolicy(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	own := fake.AddPolicy(account, map[string]any{"name": "own", "decision": "allow", "reusable": false, "include": []any{emailRule("a@example.com")}})
	shared := fake.AddPolicy(account, map[string]any{"name": "allow", "decision": "allow", "include": []any{emailRule("b@example.com")}})
	fake.AddApp(account, map[string]any{"name": "grafana", "domain": "grafana.example.com", "policies": []any{
		map[string]any{"id": shared, "precedence": float64(1)}, map[string]any{"id": own, "precedence": float64(2)}}})
	w.accessManifest(policyDoc("allow", "  include: [{ email: c@example.com }]\n") + appDoc("grafana", "  domain: grafana.example.com\n"))
	w.manifest(header("spec:\n  records:\n    - { name: grafana, type: CNAME, content: origin.example.net }\n"))
	res := w.plan()
	fake.AccessHook = func(string, string) (int, int, bool) { return 502, 0, false }
	if _, err := w.engine().Apply(context.Background(), res); err == nil {
		t.Fatal("apply should fail")
	}
	if writes := strings.Join(fake.Writes(), ","); strings.Contains(writes, "batch") {
		t.Errorf("the zone was sent after the policy failed: %s", writes)
	}
}

// TestAccessAppKinds checks that only self-hosted applications without SCIM
// are updated, since others hold values the API does not read back.
func TestAccessAppKinds(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddApp(account, map[string]any{"name": "crm", "type": "saas", "domain": ""})
	fake.AddApp(account, map[string]any{"name": "hr", "domain": "hr.example.com", "scim_config": map[string]any{"enabled": true}})
	w.accessManifest(appDoc("crm", "  session_duration: 1h\n") + appDoc("hr", "  session_duration: 1h\n"))
	res := w.plan()
	w.mustContain("application crm is of type saas", "application hr has SCIM provisioning")
	if len(res.Failed()) != 2 || len(fake.Writes()) != 0 {
		t.Errorf("want both left out:\n%s", w.out.String())
	}
}

// TestAccessEdgesCoverEveryHostname checks that a zone and a Tunnel wait
// for an application that protects a hostname through another destination
// or a path, not only its domain.
func TestAccessEdgesCoverEveryHostname(t *testing.T) {
	for _, tc := range []struct{ name, domain, extra string }{
		{"another destination", "wiki.example.org", "grafana.example.com"},
		{"a path", "grafana.example.com/admin", "grafana.example.com/admin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			fake.AddTunnel(account, "home")
			dests := []any{map[string]any{"type": "public", "uri": tc.domain}}
			if tc.extra != tc.domain {
				dests = append(dests, map[string]any{"type": "public", "uri": tc.extra})
			}
			fake.AddApp(account, map[string]any{"name": "grafana", "domain": tc.domain, "destinations": dests, "session_duration": "24h"})
			w.accessManifest(appDoc("grafana", "  session_duration: 1h\n") +
				tunnelDoc("home", "    - { hostname: grafana.example.com, service: http://localhost:3000 }\n    - { service: http_status:404 }\n"))
			w.manifest(header("spec:\n  records:\n    - { name: grafana, type: CNAME, content: origin.example.net }\n"))
			res := w.plan()
			for _, x := range res.Targets {
				if x.Kind == "AccessApplication" {
					continue
				}
				got := false
				for _, d := range x.deps {
					got = got || d.Kind == "AccessApplication"
				}
				if !got {
					t.Errorf("%s does not depend on the application:\n%s", x.Label(), w.out.String())
				}
			}
		})
	}
}

// TestAccessDomainChangeKeepsDestinationFields checks that a domain change
// is refused when the destination holds more than its URI.
func TestAccessDomainChangeKeepsDestinationFields(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com",
		"destinations": []any{map[string]any{"type": "public", "uri": "wiki.example.com", "overrides": map[string]any{"x": 1}}}})
	w.accessManifest(appDoc("wiki", "  domain: docs.example.com\n"))
	res := w.plan()
	w.mustContain("its destination holds overrides")
	if len(res.Failed()) != 1 {
		t.Errorf("want wiki left out:\n%s", w.out.String())
	}
}

// TestAccessSCIMAfterPlan checks that SCIM found only by the read just
// before sending still stops the write.
func TestAccessSCIMAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	id := fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com", "session_duration": "24h"})
	w.accessManifest(appDoc("wiki", "  session_duration: 1h\n"))
	res := w.plan()
	fake.SetAppField(account, id, "scim_config", map[string]any{"enabled": true})
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(w.out.String(), "has SCIM provisioning") {
		t.Fatalf("want wiki failed without a write: %v\n%s", err, w.out.String())
	}
	if len(fake.Writes()) != 0 {
		t.Errorf("sent: %v", fake.Writes())
	}
}
