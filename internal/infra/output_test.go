package infra

import (
	"context"
	"fmt"
	"html"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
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

// TestSummaryMatchesText checks that the documents count a bucket or a
// database as the text does, one change however many writes carry it,
// applied only when every write was: the plan's counts in json and
// markdown, and apply's applied and failed counts, while each write keeps
// an entry with its own status and each write that did not succeed is an
// error of the document.
func TestSummaryMatchesText(t *testing.T) {
	const settings = "  managed_domain: { enabled: true }\n  cors:\n    - allowed: { origins: ['*'], methods: [GET] }\n  lifecycle: []\n"
	failLifecycle := func(f *cffake.Fake) {
		f.R2Hook = func(_, path string) (int, int, bool) {
			if strings.HasSuffix(path, "/lifecycle") {
				return 400, 10040, false
			}
			return 0, 0, false
		}
	}
	for _, tc := range []struct {
		name    string
		setup   func(w *world)
		fail    func(f *cffake.Fake)
		entries int
		// statuses are the entries' statuses, in the plan's order: the
		// creation, r2.dev, CORS, lifecycle. Writes are sent as create, CORS,
		// lifecycle, r2.dev.
		statuses string
	}{
		{"a bucket's CORS, lifecycle and r2.dev change", func(w *world) {
			w.fake().AddR2Bucket(account, "default", "images", "ENAM")
			w.r2Manifest(bucketDoc("", settings))
		}, nil, 3, "applied,applied,applied"},
		{"a new bucket with settings", func(w *world) {
			w.r2Manifest(bucketDoc("", settings))
		}, nil, 4, "applied,applied,applied,applied"},
		{"a new database with read replication", func(w *world) {
			w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
		}, nil, 2, "applied,applied"},
		{"an existing bucket whose second write fails", func(w *world) {
			w.fake().AddR2Bucket(account, "default", "images", "ENAM")
			w.r2Manifest(bucketDoc("", settings))
		}, failLifecycle, 3, "skipped,applied,failed"},
		{"a new bucket whose third write fails", func(w *world) {
			w.r2Manifest(bucketDoc("", settings))
		}, failLifecycle, 4, "applied,skipped,applied,failed"},
		{"a new database whose read replication fails", func(w *world) {
			w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
		}, func(f *cffake.Fake) {
			f.D1Hook = func(method, _ string) (int, int, bool) {
				if method == "PATCH" {
					return 400, 7400, false
				}
				return 0, 0, false
			}
		}, 2, "applied,failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			tc.setup(w)
			res := w.plan()
			c, u, d := res.Counts()
			text := fmt.Sprintf("Plan: + %d to create   ~ %d to update   - %d to destroy", c, u, d)
			w.mustContain(text)
			if c+u+d != 1 {
				t.Fatalf("want one change: %s", text)
			}
			plan := w.engine().PlanDocument(res)
			var md strings.Builder
			_ = plan.WriteMarkdown(&md)
			if plan.Summary.Create != c || plan.Summary.Update != u || plan.Summary.Delete != d ||
				!strings.Contains(md.String(), fmt.Sprintf("### Plan: %d to create, %d to update, %d to destroy", c, u, d)) {
				t.Errorf("plan summary %+v, markdown:\n%s", plan.Summary, md.String())
			}
			applied, failed := 1, 0
			if tc.fail != nil {
				tc.fail(w.fake())
				applied, failed = 0, 1
			}
			w.out.Reset()
			results, err := w.engine().Apply(context.Background(), res)
			if (err != nil) != (tc.fail != nil) {
				t.Fatalf("apply: %v\n%s", err, w.out.String())
			}
			if tc.fail == nil {
				w.mustContain("Apply complete! 1 change applied.")
			} else {
				w.mustContain("Apply finished with errors: 0 changes applied, 1 target failed")
			}
			doc := w.engine().ApplyDocument(res, results)
			var statuses []string
			for _, ch := range doc.Changes {
				statuses = append(statuses, ch.Status)
			}
			if len(doc.Changes) != tc.entries || strings.Join(statuses, ",") != tc.statuses {
				t.Errorf("entries: %v, want %s", statuses, tc.statuses)
			}
			var js strings.Builder
			_ = doc.Write(&js)
			if *doc.Summary.Applied != applied || *doc.Summary.Failed != failed || *doc.Summary.Skipped != 0 || doc.Summary.Create != c || doc.Summary.Update != u ||
				!strings.Contains(js.String(), fmt.Sprintf(`"applied": %d,`, applied)) {
				t.Errorf("apply summary does not match the text:\n%s", js.String())
			}
			if len(doc.Errors) != failed || failed > 0 && !strings.Contains(doc.Errors[0].Message, ": failed: HTTP 400") {
				t.Errorf("errors: %+v", doc.Errors)
			}
		})
	}
}

// TestMarkdownImpliedOnly checks that a change whose details are all done
// by the API on its own keeps a row of its own and is counted, as the text
// counts it: a Worker custom domain added or removed, an R2 custom domain
// removed.
func TestMarkdownImpliedOnly(t *testing.T) {
	implied := []Detail{{Field: "dns_record", Action: "implied"}, {Field: "certificate", Action: "implied"}}
	for _, tc := range []struct {
		name     string
		change   ChangeEntry
		row, sum string
	}{
		{"a Worker custom domain added", ChangeEntry{Resource: "worker_custom_domain", Action: "create", Name: "api.example.com", Details: implied},
			"| + | worker&#95;custom&#95;domain | <code>api.example.com</code> |", "1 to create"},
		{"a Worker custom domain removed", ChangeEntry{Resource: "worker_custom_domain", Action: "delete", Name: "api.example.com", Details: implied},
			"| - | worker&#95;custom&#95;domain | <code>api.example.com</code> |", "1 to destroy"},
		{"an R2 custom domain removed", ChangeEntry{Resource: "r2_custom_domain", Action: "delete", Name: "cdn.example.com", Details: implied},
			"| - | r2&#95;custom&#95;domain | <code>cdn.example.com</code> |", "1 to destroy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.change.Target = "Worker acme/shop"
			var b strings.Builder
			writeTargetMarkdown(&b, tc.change.Target, []ChangeEntry{tc.change})
			md := b.String()
			if !strings.Contains(md, tc.row) || !strings.Contains(md, "</code>: "+tc.sum+"</summary>") || strings.Count(md, "| ↳ |") != 2 {
				t.Errorf("markdown:\n%s", md)
			}
		})
	}
}
