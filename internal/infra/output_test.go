package infra

import (
	"context"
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
