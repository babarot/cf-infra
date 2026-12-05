package infra

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

func (w *world) r2Manifest(body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, "r2.yaml"), []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func bucketDoc(meta, spec string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: R2Bucket\nmetadata: { name: images" + meta + " }\nspec:\n" + spec + "---\n"
}

// defaultLifecycle is the lifecycle rule a new bucket has, as a manifest
// writes it.
const defaultLifecycle = "    - id: Default Multipart Abort Rule\n      enabled: true\n      conditions: {}\n      abort_multipart_uploads_transition:\n        condition: { type: Age, max_age: 604800 }\n"

func corsRule(origin string, methods ...string) map[string]any {
	ms := make([]any, len(methods))
	for i, m := range methods {
		ms[i] = m
	}
	return map[string]any{"allowed": map[string]any{"origins": []any{origin}, "methods": ms}}
}

// TestR2Create checks that a new bucket is created with its hint, and
// that its CORS, lifecycle rules and r2.dev follow in that order, the
// default lifecycle rule removed as the plan shows; and that the next plan
// is empty.
func TestR2Create(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.r2Manifest(bucketDoc("", "  location_hint: weur\n  managed_domain: { enabled: true }\n"+
		"  cors:\n    - allowed: { origins: [https://example.com], methods: [GET, HEAD], headers: [x-a] }\n      expose_headers: [etag]\n      max_age_seconds: 3600\n"+
		"  lifecycle:\n    - id: expire-tmp\n      enabled: true\n      conditions: { prefix: tmp/ }\n      delete_objects_transition: { condition: { type: Age, max_age: 86400 } }\n"+
		"    - id: archive\n      enabled: false\n      conditions: {}\n      delete_objects_transition: { condition: { type: Date, date: 2030-01-01T09:00:00+09:00 } }\n"))
	res := w.plan()
	w.mustContain("+ R2Bucket acme/default/images", "will be created", "+ location_hint", "weur",
		"+ managed_domain.enabled", "+ cors", "origins: [https://example.com]", "+ lifecycle",
		"- Default Multipart Abort Rule", "the API gives a new bucket this rule", "+ expire-tmp", "+ archive", "Plan: + 1 to create")
	w.applyOK(res)
	writes := strings.Join(fake.Writes(), ",")
	base := "/accounts/acc-acme/r2/buckets"
	if want := "POST " + base + ",PUT " + base + "/images/cors,PUT " + base + "/images/lifecycle,PUT " + base + "/images/domains/managed"; writes != want {
		t.Errorf("writes:\n%s\nwant\n%s", writes, want)
	}
	b, ok := fake.R2Bucket(account, "default/images")
	if !ok || b.Location != "WEUR" || !b.ManagedDomain || len(b.CORS) != 1 || len(b.Lifecycle) != 2 {
		t.Fatalf("bucket: %+v", b)
	}
	first, _ := b.Lifecycle[0].(map[string]any)
	cond, _ := first["deleteObjectsTransition"].(map[string]any)["condition"].(map[string]any)
	if first["id"] != "archive" || cond["date"] != "2030-01-01T00:00:00.000Z" {
		t.Errorf("lifecycle: %v", b.Lifecycle)
	}
	w.planIsEmpty()
}

// TestR2CreateInEU checks that a bucket in eu is created and read with
// the jurisdiction header, and that a new bucket that writes nothing else
// is a creation alone.
func TestR2CreateInEU(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.r2Manifest(bucketDoc(", jurisdiction: eu", "  {}\n"))
	res := w.plan()
	w.mustContain("+ R2Bucket acme/eu/images", "+ jurisdiction  eu")
	w.applyOK(res)
	if b, ok := fake.R2Bucket(account, "eu/images"); !ok || b.Location != "EEUR" {
		t.Fatalf("bucket: %+v %v", b, ok)
	}
	if keys := fake.R2BucketKeys(account); len(keys) != 1 {
		t.Errorf("buckets: %v", keys)
	}
	w.planIsEmpty()
}

// TestR2Changes covers changes to an existing bucket, each followed by an
// empty plan.
func TestR2Changes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(b *cffake.R2Bucket)
		spec  string
		want  []string
		write string
	}{
		{"r2.dev is enabled", nil, "  managed_domain: { enabled: true }\n",
			[]string{"~ managed_domain.enabled  false → true", "1 to update"}, "PUT /accounts/acc-acme/r2/buckets/images/domains/managed"},
		{"a lifecycle rule is added and the default kept", nil,
			"  lifecycle:\n    - id: a-tmp\n      enabled: true\n      conditions: { prefix: tmp/ }\n      delete_objects_transition: { condition: { type: Age, max_age: 60 } }\n" + defaultLifecycle,
			[]string{"~ lifecycle", "Default Multipart Abort Rule  {enabled: true", "+ a-tmp", "1 to update"}, "lifecycle"},
		{"a lifecycle rule changes in place", nil,
			"  lifecycle:\n    - id: Default Multipart Abort Rule\n      enabled: true\n      conditions: {}\n      abort_multipart_uploads_transition: { condition: { type: Age, max_age: 86400 } }\n",
			[]string{"~ Default Multipart Abort Rule", "max_age: 604800", "max_age: 86400", "1 to update"}, "lifecycle"},
		{"lifecycle: [] removes every rule", nil, "  lifecycle: []\n",
			[]string{"- Default Multipart Abort Rule", "1 to update"}, "lifecycle"},
		{"CORS rules are reordered", func(b *cffake.R2Bucket) {
			b.CORS = []any{corsRule("https://a.example.com", "GET"), corsRule("https://b.example.com", "PUT")}
		}, "  cors:\n    - allowed: { origins: [https://b.example.com], methods: [PUT] }\n    - allowed: { origins: [https://a.example.com], methods: [GET] }\n",
			[]string{"~ cors", "1 to update"}, "cors"},
		{"a CORS rule is replaced", func(b *cffake.R2Bucket) {
			b.CORS = []any{corsRule("https://a.example.com", "GET")}
		}, "  cors:\n    - allowed: { origins: [https://a.example.com], methods: [GET, HEAD] }\n",
			[]string{"+ {allowed: {origins: [https://a.example.com], methods: [GET, HEAD]}}", "- {allowed: {origins: [https://a.example.com], methods: [GET]}}", "1 to update"}, "cors"},
		{"cors: [] deletes the configuration", func(b *cffake.R2Bucket) {
			b.CORS = []any{corsRule("https://a.example.com", "GET")}
		}, "  cors: []\n", []string{"the CORS configuration is deleted", "1 to update"}, "DELETE /accounts/acc-acme/r2/buckets/images/cors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			key := fake.AddR2Bucket(account, "default", "images", "ENAM")
			if tc.setup != nil {
				fake.UpdateR2Bucket(account, key, tc.setup)
			}
			w.r2Manifest(bucketDoc("", tc.spec))
			res := w.plan()
			w.mustContain(append([]string{"~ R2Bucket acme/default/images"}, tc.want...)...)
			if len(res.Changed()) != 1 {
				t.Fatalf("want a change:\n%s", w.out.String())
			}
			// The bucket is counted, not its rules.
			if c, u, d := res.Counts(); c != 0 || u != 1 || d != 0 {
				t.Errorf("counts: %d to create, %d to update, %d to destroy\n%s", c, u, d, w.out.String())
			}
			w.applyOK(res)
			w.mustContain("Apply complete! 1 change applied.")
			if writes := strings.Join(fake.Writes(), ","); !strings.Contains(writes, tc.write) {
				t.Errorf("writes: %s", writes)
			}
			w.planIsEmpty()
		})
	}
}

// TestR2UnwrittenIsLeftAlone checks that a bucket whose manifest writes
// nothing is not changed, and that its CORS and lifecycle rules, which
// hold fields cf-infra does not know, are not read.
func TestR2UnwrittenIsLeftAlone(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	key := fake.AddR2Bucket(account, "default", "images", "WEUR")
	fake.UpdateR2Bucket(account, key, func(b *cffake.R2Bucket) {
		b.CORS = []any{map[string]any{"allowed": map[string]any{"origins": []any{"*"}, "methods": []any{"GET"}}, "future": true}}
		b.ManagedDomain = true
	})
	fake.R2ReadHook = func(path, _ string) (int, int) {
		if strings.HasSuffix(path, "/cors") || strings.HasSuffix(path, "/lifecycle") {
			return 500, 1
		}
		return 0, 0
	}
	w.r2Manifest(bucketDoc("", "  location_hint: weur\n"))
	res := w.plan()
	if len(res.Changed()) != 0 || len(res.Failed()) != 0 {
		t.Fatalf("want no changes:\n%s", w.out.String())
	}
}

// TestR2PlanErrors checks what leaves a bucket out of the plan, and that no
// write is sent.
func TestR2PlanErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(f *cffake.Fake)
		manifest string
		want     string
		failed   int
	}{
		{"the location differs from the hint", func(f *cffake.Fake) { f.AddR2Bucket(account, "default", "images", "ENAM") },
			bucketDoc("", "  location_hint: weur\n"), "set location_hint to enam", 1},
		{"remote CORS rules hold unknown fields", func(f *cffake.Fake) {
			k := f.AddR2Bucket(account, "default", "images", "ENAM")
			f.UpdateR2Bucket(account, k, func(b *cffake.R2Bucket) {
				b.CORS = []any{map[string]any{"allowed": map[string]any{"origins": []any{"*"}, "methods": []any{"GET"}, "credentials": true}, "future": 1}}
			})
		}, bucketDoc("", "  cors: []\n"), "fields cf-infra does not know (allowed.credentials, future)", 1},
		{"remote lifecycle rules hold unknown fields", func(f *cffake.Fake) {
			k := f.AddR2Bucket(account, "default", "images", "ENAM")
			f.UpdateR2Bucket(account, k, func(b *cffake.R2Bucket) {
				b.Lifecycle = []any{map[string]any{"id": "x", "enabled": true, "conditions": map[string]any{"prefix": "", "tag": "a"}}}
			})
		}, bucketDoc("", "  lifecycle: []\n"), "lifecycle rules have fields cf-infra does not know (conditions.tag)", 1},
		{"the name exists in another jurisdiction", func(f *cffake.Fake) { f.AddR2Bucket(account, "default", "images", "ENAM") },
			bucketDoc(", jurisdiction: eu", "  {}\n"), "a bucket of that name exists in default", 1},
		{"two documents create one name in two jurisdictions", nil,
			bucketDoc("", "  {}\n") + bucketDoc(", jurisdiction: eu", "  {}\n"), "would be created in jurisdictions default and eu", 2},
		{"another jurisdiction cannot be read", func(f *cffake.Fake) {
			f.R2ReadHook = func(path, j string) (int, int) {
				if j == "eu" {
					return 500, 10001
				}
				return 0, 0
			}
		}, bucketDoc("", "  {}\n"), "whether the name exists in eu cannot be read", 1},
		{"fedramp answers something other than Access Denied", func(f *cffake.Fake) {
			f.R2ReadHook = func(path, j string) (int, int) {
				if j == "fedramp" {
					return 500, 10001
				}
				return 0, 0
			}
		}, bucketDoc("", "  {}\n"), "whether the name exists in fedramp cannot be read", 1},
		{"the bucket cannot be read", func(f *cffake.Fake) {
			f.R2ReadHook = func(string, string) (int, int) { return 403, 10000 }
		}, bucketDoc("", "  {}\n"), "The token may lack the permission Workers R2 Storage Read", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			if tc.setup != nil {
				tc.setup(fake)
			}
			w.r2Manifest(tc.manifest)
			res := w.plan()
			f := res.Failed()
			if len(f) != tc.failed || !strings.Contains(f[0].Err.Error(), tc.want) {
				t.Fatalf("want %d left out with %q:\n%s", tc.failed, tc.want, w.out.String())
			}
			if _, err := w.engine().Apply(context.Background(), res); err == nil {
				t.Errorf("apply of a plan with errors should fail")
			}
			if writes := fake.Writes(); len(writes) > 0 {
				t.Errorf("writes: %v", writes)
			}
		})
	}
}

// TestR2SameNameInTwoJurisdictions checks that a bucket that exists in its
// manifest's jurisdiction is managed whatever another jurisdiction holds.
func TestR2SameNameInTwoJurisdictions(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddR2Bucket(account, "default", "images", "ENAM")
	fake.AddR2Bucket(account, "eu", "images", "EEUR")
	w.r2Manifest(bucketDoc("", "  managed_domain: { enabled: true }\n") + bucketDoc(", jurisdiction: eu", "  managed_domain: { enabled: false }\n"))
	res := w.plan()
	if len(res.Changed()) != 1 || len(res.Failed()) != 0 {
		t.Fatalf("want the default bucket changed:\n%s", w.out.String())
	}
	w.applyOK(res)
	if b, _ := fake.R2Bucket(account, "eu/images"); b.ManagedDomain {
		t.Errorf("the eu bucket changed")
	}
	w.planIsEmpty()
}

// TestR2ChangedAfterPlan checks that apply sends nothing when what a write
// replaces changed after plan.
func TestR2ChangedAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	w.r2Manifest(bucketDoc("", "  lifecycle: []\n"))
	res := w.plan()
	fake.UpdateR2Bucket(account, key, func(b *cffake.R2Bucket) {
		b.Lifecycle = append(b.Lifecycle, map[string]any{"id": "added", "enabled": true, "conditions": map[string]any{}})
	})
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(w.out.String(), "lifecycle rules changed after plan") {
		t.Fatalf("want a failure without a write: %v\n%s", err, w.out.String())
	}
	if writes := fake.Writes(); len(writes) > 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestR2CreateStopsAtTheFirstFailure checks that a failed write stops the
// bucket's later writes, and that each change gets the status of its
// write.
func TestR2CreateStopsAtTheFirstFailure(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.r2Manifest(bucketDoc("", "  managed_domain: { enabled: true }\n  cors:\n    - allowed: { origins: ['*'], methods: [GET] }\n  lifecycle: []\n"))
	res := w.plan()
	fake.R2Hook = func(method, path string) (int, int, bool) {
		if strings.HasSuffix(path, "/cors") {
			return 400, 10040, false
		}
		return 0, 0, false
	}
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || len(results) != 1 || len(results[0].Ops) != 2 || stoppedWith(results[0]) != write.Failed {
		t.Fatalf("want the creation applied and CORS failed: %v %+v\n%s", err, results, w.out.String())
	}
	w.mustContain("cors: failed", "Applied before it: create")
	doc := w.engine().ApplyDocument(res, results)
	got := map[string]string{}
	for _, c := range doc.Changes {
		got[c.Field] = c.Status
	}
	want := map[string]string{"": "applied", "cors": "failed", "lifecycle": "skipped", "managed_domain.enabled": "skipped"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("statuses: %v", got)
	}
	if b, _ := fake.R2Bucket(account, "default/images"); b.ManagedDomain || len(b.Lifecycle) != 1 {
		t.Errorf("writes after the failure were sent: %+v", b)
	}
}

// TestR2Exposure checks the warning about r2.dev on a bucket that Access
// protects through a custom domain, and that what cannot be read is
// reported as not checked.
func TestR2Exposure(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	fake.UpdateR2Bucket(account, key, func(b *cffake.R2Bucket) { b.CustomDomains = []string{"img.example.com"} })
	fake.AddApp(account, map[string]any{"name": "images", "domain": "img.example.com"})
	w.r2Manifest(bucketDoc("", "  managed_domain: { enabled: true }\n"))
	res := w.plan()
	w.mustContain("⚠ r2.dev is enabled, and the custom domain img.example.com is protected by the Access application images")
	doc := w.engine().PlanDocument(res)
	if len(doc.Warnings) != 1 {
		t.Errorf("warnings: %v", doc.Warnings)
	}
	w.applyOK(res)

	// Unchanged, the warning stays; custom domains that cannot be read are
	// not taken as unprotected.
	w.out.Reset()
	w.plan()
	w.mustContain("r2.dev is enabled, and the custom domain img.example.com")
	fake.R2ReadHook = func(path, _ string) (int, int) {
		if strings.HasSuffix(path, "/domains/custom") {
			return 403, 10000
		}
		return 0, 0
	}
	w.out.Reset()
	res = w.plan()
	w.mustContain("the bucket's custom domains cannot be read")
	if doc := w.engine().PlanDocument(res); len(doc.Warnings) != 1 {
		t.Errorf("warnings: %v", doc.Warnings)
	}
}

// TestR2Order checks that buckets run after Tunnel ingress and before
// zones, and depend on nothing.
func TestR2Order(t *testing.T) {
	w := newWorld(t)
	w.fake().AddTunnel(account, "home")
	w.accessManifest(tunnelDoc("home", "    - { service: http_status:404 }\n"))
	w.r2Manifest(bucketDoc("", "  {}\n"))
	w.manifest(header("spec:\n  records:\n    - { name: www, type: A, content: 192.0.2.1 }\n"))
	res := w.plan()
	var kinds []string
	for _, x := range res.Changed() {
		kinds = append(kinds, x.Kind)
		if x.Kind == "R2Bucket" && len(x.deps) > 0 {
			t.Errorf("a bucket has dependencies: %v", x.deps)
		}
	}
	if strings.Join(kinds, ",") != "Tunnel,R2Bucket,Zone" {
		t.Fatalf("order = %v\n%s", kinds, w.out.String())
	}
}

// TestR2Document checks the machine-readable form of a creation.
func TestR2Document(t *testing.T) {
	w := newWorld(t)
	w.fake()
	w.r2Manifest(bucketDoc("", "  location_hint: weur\n  lifecycle: []\n"))
	doc := w.engine().PlanDocument(w.plan())
	if len(doc.Changes) != 2 {
		t.Fatalf("changes: %+v", doc.Changes)
	}
	c := doc.Changes[0]
	if c.Target != "R2Bucket acme/default/images" || c.Account != "acme" || c.Resource != "r2_bucket" || c.Action != "create" || len(c.Details) != 2 {
		t.Errorf("creation: %+v", c)
	}
	if l := doc.Changes[1]; l.Field != "lifecycle" || len(l.Details) != 1 || l.Details[0].Action != "delete" {
		t.Errorf("lifecycle: %+v", l)
	}
}

// noIDs fails when output holds the account's ID or a request path: an
// API error is shown with its status and codes only, since its path holds
// IDs.
func noIDs(t *testing.T, label, out string) {
	t.Helper()
	for _, leak := range []string{account, "r2/buckets", "accounts/"} {
		if strings.Contains(out, leak) {
			t.Errorf("%s holds %q:\n%s", label, leak, out)
		}
	}
}

// failNth answers the nth read whose path ends with suffix, in the default
// jurisdiction, with a 500.
func failNth(suffix string, n int) func(string, string) (int, int) {
	seen := 0
	return func(path, j string) (int, int) {
		if j != "default" || !strings.HasSuffix("/"+path, suffix) {
			return 0, 0
		}
		seen++
		if seen == n {
			return 500, 10001
		}
		return 0, 0
	}
}

// TestR2ErrorsHoldNoIDs checks that a read that fails at plan, a read-back
// that fails after a write, and a read that fails at import show no
// account ID or request path, in text, json and markdown.
func TestR2ErrorsHoldNoIDs(t *testing.T) {
	documents := func(t *testing.T, w *world, label string, res *PlanResult, results []ApplyResult) {
		t.Helper()
		var b strings.Builder
		if results != nil {
			_ = w.engine().ApplyDocument(res, results).Write(&b)
		} else {
			_ = w.engine().PlanDocument(res).Write(&b)
			_ = w.engine().PlanDocument(res).WriteMarkdown(&b)
		}
		noIDs(t, label+" document", b.String())
	}
	t.Run("plan", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		fake.AddR2Bucket(account, "default", "images", "ENAM")
		fake.R2ReadHook = failNth("/cors", 1)
		w.r2Manifest(bucketDoc("", "  cors: []\n"))
		res := w.plan()
		if len(res.Failed()) != 1 {
			t.Fatalf("want the bucket left out:\n%s", w.out.String())
		}
		noIDs(t, "plan", w.out.String())
		documents(t, w, "plan", res, nil)
	})
	for _, tc := range []struct {
		name, suffix string
		n            int
		want         string
	}{
		// Counted from apply on: the bucket is read once, after the
		// creation.
		{"read-back after the creation", "/images", 1, "it was created, but could not be read back"},
		// The CORS write reads before and after sending.
		{"read-back after a write", "/cors", 2, "was sent, but could not be read back"},
		{"read before a write", "/lifecycle", 1, "could not be read again before sending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.r2Manifest(bucketDoc("", "  cors:\n    - allowed: { origins: ['*'], methods: [GET] }\n  lifecycle: []\n"))
			res := w.plan()
			fake.R2ReadHook = failNth(tc.suffix, tc.n)
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || !strings.Contains(w.out.String(), tc.want) || !strings.Contains(w.out.String(), "HTTP 500") {
				t.Fatalf("want the read reported: %v\n%s", err, w.out.String())
			}
			noIDs(t, "apply", w.out.String())
			documents(t, w, "apply", res, results)
		})
	}
	t.Run("import", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		fake.AddR2Bucket(account, "default", "images", "ENAM")
		fake.R2ReadHook = failNth("/lifecycle", 1)
		res := w.importAll()
		if len(res.Errors) != 1 || !strings.Contains(w.out.String(), "HTTP 500") {
			t.Fatalf("want the R2 import reported: %v\n%s", res.Errors, w.out.String())
		}
		noIDs(t, "import", w.out.String())
		noIDs(t, "import error", res.Errors[0].Error())
	})
}
