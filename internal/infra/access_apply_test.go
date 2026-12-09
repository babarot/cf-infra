package infra

import (
	"context"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/write"
)

// TestAccessVerifyMismatch checks that a write whose response disagrees
// with what was sent is reported as Mismatched, naming the field, for a
// created policy, a created application and an updated one (ADR-005).
func TestAccessVerifyMismatch(t *testing.T) {
	for _, tc := range []struct {
		name, method, suffix, field string
		change                      any
		setup                       func(w *world)
		manifest                    string
		want                        string
	}{
		{"policy create", "POST", "/access/policies", "decision", "deny", nil,
			policyDoc("p", "  decision: allow\n  include: [{ email: a@example.com }]\n"),
			"decision is deny, sent allow"},
		{"application create", "POST", "/access/apps", "session_duration", "1h", nil,
			appDoc("wiki", "  domain: wiki.example.com\n  session_duration: 12h\n"),
			"session_duration is 1h, sent 12h"},
		{"application update", "PUT", "/access/apps/", "session_duration", nil,
			func(w *world) { w.fake().AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com"}) },
			appDoc("wiki", "  session_duration: 1h\n"),
			"session_duration is (none), sent 1h"},
		{"policy update", "PUT", "/access/policies/", "include", []any{},
			func(w *world) {
				w.fake().AddPolicy(account, map[string]any{"name": "p", "decision": "allow", "include": []any{emailRule("a@example.com")}})
			},
			policyDoc("p", "  include: [{ email: b@example.com }]\n"),
			"include is []"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			if tc.setup != nil {
				tc.setup(w)
			}
			w.accessManifest(tc.manifest)
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				m, ok := result.(map[string]any)
				if method != tc.method || !strings.Contains("/"+path, tc.suffix) || !ok {
					return
				}
				if tc.change == nil {
					delete(m, tc.field)
				} else {
					m[tc.field] = tc.change
				}
			}
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || stoppedWith(results[0]) != write.Mismatched {
				t.Fatalf("want a mismatch: %v\n%s", err, w.out.String())
			}
			w.mustContain(tc.want)
		})
	}
}

// TestAccessGoneAfterPlan checks that an object deleted between plan and
// apply is not written, and that the failure says it could not be read
// again.
func TestAccessGoneAfterPlan(t *testing.T) {
	for _, kind := range []string{"application", "policy"} {
		t.Run(kind, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			if kind == "application" {
				id := fake.AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com"})
				w.accessManifest(appDoc("wiki", "  session_duration: 1h\n"))
				res := w.plan()
				fake.DeleteApp(account, id)
				w.assertGone(res)
				return
			}
			id := fake.AddPolicy(account, map[string]any{"name": "p", "decision": "allow", "include": []any{emailRule("a@example.com")}})
			w.accessManifest(policyDoc("p", "  include: [{ email: b@example.com }]\n"))
			res := w.plan()
			fake.DeletePolicy(account, id)
			w.assertGone(res)
		})
	}
}

func (w *world) assertGone(res *PlanResult) {
	w.t.Helper()
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Failed {
		w.t.Fatalf("want failed: %v\n%s", err, w.out.String())
	}
	w.mustContain("it could not be read again before sending")
	if len(w.fake().Writes()) != 0 {
		w.t.Errorf("sent: %v", w.fake().Writes())
	}
}

// TestAccessPlanErrors checks the manifests plan refuses, each with the
// message that says what to add or change, and that nothing is written.
func TestAccessPlanErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(w *world)
		manifest string
		want     string
	}{
		{"new policy without decision", nil,
			policyDoc("p", "  include: [{ email: a@example.com }]\n"),
			"policy p does not exist; a new policy needs decision and include"},
		{"new policy without include", nil,
			policyDoc("p", "  decision: allow\n"),
			"policy p does not exist; a new policy needs decision and include"},
		{"unknown service token", nil,
			policyDoc("p", "  decision: non_identity\n  include: [{ service_token: nope }]\n"),
			"service token nope does not exist, or the token cannot see it"},
		{"missing referenced policy", nil,
			appDoc("wiki", "  domain: wiki.example.com\n  policies: [ghost]\n"),
			"policy ghost does not exist, and no AccessPolicy creates it"},
		{"new application without domain", nil,
			appDoc("wiki", "  session_duration: 1h\n"),
			"application wiki does not exist; a new application needs domain"},
		{"two policies of a name",
			func(w *world) {
				for range 2 {
					w.fake().AddPolicy(account, map[string]any{"name": "p", "decision": "allow", "include": []any{}})
				}
			},
			policyDoc("p", "  decision: allow\n  include: [{ email: a@example.com }]\n"),
			"2 policies are named p"},
		{"domain change over self_hosted_domains",
			func(w *world) {
				w.fake().AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com",
					"self_hosted_domains": []any{"wiki.example.com", "other.example.com"}})
			},
			appDoc("wiki", "  domain: docs.example.com\n"),
			"it has self_hosted_domains other than wiki.example.com, which the change would drop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			if tc.setup != nil {
				tc.setup(w)
			}
			w.accessManifest(tc.manifest)
			w.planFails(tc.want)
			if len(w.fake().Writes()) != 0 {
				t.Errorf("sent: %v", w.fake().Writes())
			}
		})
	}
}

// TestAccessRuleDisplay checks how a plan shows rules: a service token by
// name (or by ID when the list does not have it), an everyone rule, and a
// rule kind cf-infra does not model as its JSON.
func TestAccessRuleDisplay(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	tok := fake.AddServiceToken(account, "github-actions")
	fake.AddPolicy(account, map[string]any{"name": "p", "decision": "non_identity", "include": []any{
		map[string]any{"service_token": map[string]any{"token_id": tok}},
		map[string]any{"service_token": map[string]any{"token_id": "tok-unlisted"}},
		map[string]any{"everyone": map[string]any{}},
		map[string]any{"group": map[string]any{"id": "g-1"}},
	}})
	w.accessManifest(policyDoc("p", "  decision: non_identity\n  include:\n    - email: a@example.com\n"))
	w.plan()
	w.mustContain("- service_token  github-actions", "- service_token  tok-unlisted", "- everyone       true",
		`- group          {"id":"g-1"}`, "+ email          a@example.com")

	// The same rules in a new policy show as written.
	w.out.Reset()
	w.accessManifest(policyDoc("n", "  decision: non_identity\n  session_duration: 2h\n  include:\n    - service_token: github-actions\n    - everyone: true\n"))
	w.plan()
	w.mustContain("+ session_duration  2h", "everyone: true, service_token: github-actions")
}

// TestAccessCreateWritesOptionalFields checks that a new application
// carries the booleans the manifest writes, and that an existing one
// changes them and a shorter policies list.
func TestAccessCreateWritesOptionalFields(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.accessManifest(appDoc("wiki", "  domain: wiki.example.com\n  app_launcher_visible: false\n  auto_redirect_to_identity: true\n"))
	res := w.plan()
	w.mustContain("+ app_launcher_visible       false", "+ auto_redirect_to_identity  true")
	w.applyOK(res)
	app := fake.Apps(account)[0]
	if app["app_launcher_visible"] != false || app["auto_redirect_to_identity"] != true {
		t.Errorf("app: %v", app)
	}
	w.planIsEmpty()

	a := fake.AddPolicy(account, map[string]any{"name": "a", "decision": "allow", "include": []any{emailRule("a@example.com")}})
	b := fake.AddPolicy(account, map[string]any{"name": "b", "decision": "allow", "include": []any{emailRule("b@example.com")}})
	appID, _ := app["id"].(string)
	fake.SetAppField(account, appID, "policies", []any{
		map[string]any{"id": a, "precedence": float64(1)}, map[string]any{"id": b, "precedence": float64(2)}})
	w.accessManifest(appDoc("wiki", "  app_launcher_visible: true\n  policies: [a]\n"))
	w.out.Reset()
	res = w.plan()
	w.mustContain("~ app_launcher_visible  false → true", "~ policies              [a, b] → [a]")
	w.applyOK(res)
	w.planIsEmpty()
}
