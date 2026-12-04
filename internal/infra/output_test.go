package infra

import (
	"context"
	"html"
	"strings"
	"testing"
)

// TestApplyDocumentStatuses checks that each change gets the status of the
// write that carried it: a setting that failed, the zone's records not
// sent after it, and a target not run because one it depends on failed.
func TestApplyDocumentStatuses(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddTunnel(account, "home")
	w.accessManifest(policyDoc("allow", "  decision: allow\n  include: [{ email: a@example.com }]\n") +
		appDoc("grafana", "  domain: grafana.example.com\n  policies: [allow]\n"))
	w.manifest(header("spec:\n  settings:\n    security_level: high\n    ssl: strict\n  records:\n    - { name: grafana, type: CNAME, content: origin.example.net }\n"))
	res := w.plan()
	fake.SettingHook = func(id string) (int, int, bool) {
		if id == "ssl" {
			return 400, 1000, false
		}
		return 0, 0, false
	}
	results, _ := w.engine().Apply(context.Background(), res)
	doc := w.engine().ApplyDocument(res, results)
	got := map[string]string{}
	for _, c := range doc.Changes {
		got[c.Resource+" "+c.Name] = c.Status
	}
	want := map[string]string{
		"access_policy allow":         "applied",
		"access_application grafana":  "applied",
		"zone_setting security_level": "applied",
		"zone_setting ssl":            "failed",
		"dns_records grafana":         "skipped",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: status %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if *doc.Summary.Applied != 3 || *doc.Summary.Failed != 1 || *doc.Summary.Skipped != 1 {
		t.Errorf("summary: %+v %d %d %d", doc.Summary, *doc.Summary.Applied, *doc.Summary.Failed, *doc.Summary.Skipped)
	}

	// A target not run because the policy it depends on failed.
	w2 := newWorld(t)
	w2.accessManifest(policyDoc("allow", "  decision: allow\n  include: [{ email: a@example.com }]\n") +
		appDoc("grafana", "  domain: grafana.example.com\n  policies: [allow]\n"))
	res2 := w2.plan()
	w2.fake().AccessHook = func(method, path string) (int, int, bool) {
		if strings.HasSuffix(path, "/policies") {
			return 400, 1000, false
		}
		return 0, 0, false
	}
	results2, _ := w2.engine().Apply(context.Background(), res2)
	for _, c := range w2.engine().ApplyDocument(res2, results2).Changes {
		if c.Name == "grafana" && (c.Status != "skipped" || !strings.Contains(c.Error, "AccessPolicy allow, which it depends on")) {
			t.Errorf("grafana: %q %q", c.Status, c.Error)
		}
	}
}

// TestDocumentTwoAccounts checks that changes of the same name in two
// accounts carry their account, and that apply's status of each comes
// from its own target.
func TestDocumentTwoAccounts(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddZone("example.org", "other")
	in := func(acc, doc string) string {
		return strings.Replace(doc, "{ name: allow }", "{ name: allow, account: "+acc+" }", 1)
	}
	w.accessManifest(in("acme", policyDoc("allow", "  decision: allow\n  include: [{ email: a@example.com }]\n")) +
		in("other", policyDoc("allow", "  decision: allow\n  include: [{ email: b@example.com }]\n")))
	res := w.plan()
	fake.AccessHook = func(method, path string) (int, int, bool) {
		if strings.Contains(path, "acc-other") {
			return 400, 1000, false
		}
		return 0, 0, false
	}
	results, _ := w.engine().Apply(context.Background(), res)
	got := map[string]string{}
	for _, c := range w.engine().ApplyDocument(res, results).Changes {
		got[c.Account] = c.Status
	}
	if got["acme"] != "applied" || got["other"] != "failed" {
		t.Errorf("statuses by account: %v", got)
	}
}

// TestDocumentPolicyReach checks that a policy's change lists every
// application that uses it, and that markdown keeps long values whole.
func TestDocumentPolicyReach(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	pid := fake.AddPolicy(account, map[string]any{"name": "allow", "decision": "allow", "include": []any{emailRule("old@example.com")}})
	fake.AddApp(account, map[string]any{"name": "admin", "domain": "admin.example.com", "policies": []any{map[string]any{"id": pid, "precedence": float64(1)}}})
	long := strings.Repeat("a", 250) + "@example.com"
	w.accessManifest(policyDoc("allow", "  decision: allow\n  include: [{ email: "+long+" }]\n"))
	doc := w.engine().PlanDocument(w.plan())
	if len(doc.Changes) != 1 || len(doc.Changes[0].UsedBy) != 1 || doc.Changes[0].UsedBy[0].Name != "admin" || doc.Changes[0].UsedBy[0].InManifests {
		t.Fatalf("used_by: %+v", doc.Changes)
	}
	var b strings.Builder
	if err := doc.WriteMarkdown(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "<code>admin</code> (not in manifests)") || !strings.Contains(b.String(), long) {
		t.Errorf("markdown:\n%s", b.String())
	}
}

// TestMarkdownEscapes checks that HTML and Markdown characters in a value
// are written once each as character references, so the value shows as it
// is and two values never show the same.
func TestMarkdownEscapes(t *testing.T) {
	for _, v := range []string{"/api/.*/admin/_x_ `a` [l](u) ~~s~~ \\ | <b> #1 !x", `"value"`, "&#34;value&#34;", "it's &amp;"} {
		got := cell(v)
		if strings.ContainsAny(strings.ReplaceAll(got, "&#", ""), "*_`[]~\\|<>\"'!") {
			t.Errorf("%q: a character is left in %s", v, got)
		}
		if back := html.UnescapeString(got); back != v {
			t.Errorf("%q reads back as %q", v, back)
		}
	}
	if cell(`"value"`) == cell("&#34;value&#34;") {
		t.Error("two values show the same")
	}
}
