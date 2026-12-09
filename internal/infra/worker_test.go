package infra

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

func (w *world) workerManifest(body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, "workers.yaml"), []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func workerDoc(extra, spec string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: Worker\nmetadata: { name: app }\n" + extra + "spec:\n" + spec + "---\n"
}

// planFails plans and checks that every target named is left out with
// the messages given.
func (w *world) planFails(msgs ...string) {
	w.t.Helper()
	w.out.Reset()
	res := w.plan()
	if len(res.Failed()) == 0 {
		w.t.Fatalf("the plan has no error:\n%s", w.out.String())
	}
	w.mustContain(msgs...)
}

// TestWorkerCreateThenDeploy checks the two steps of a new Worker: the
// creation alone, with its routes and custom domains waiting; a plan error
// until the application deploys; then the routes and custom domains, with
// the record the API makes; and an empty plan after.
func TestWorkerCreateThenDeploy(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: app.example.com/*\n  custom_domains:\n    - hostname: api.example.com\n"))
	res := w.plan()
	w.mustContain("+ Worker acme/app", "will be created", "route app.example.com/*, custom domain api.example.com wait", "Plan: + 1 to create")
	w.applyOK(res)
	w.mustContain("Apply complete! 1 change applied.")
	if got, ok := fake.Worker(account, "app"); !ok || got.Deployed || got.WorkersDev {
		t.Fatalf("worker: %+v %v", got, ok)
	}
	w.planFails("Worker app has never been deployed")

	fake.UpdateWorker(account, "app", func(x *cffake.FakeWorker) { x.Deployed = true })
	w.out.Reset()
	res = w.plan()
	w.mustContain("~ Worker acme/app", "+ app.example.com/*", "zone example.com", "+ api.example.com",
		"implied: + AAAA api.example.com 100:: (proxied, read-only), made by the API", "Plan: + 0 to create   ~ 1 to update")
	w.applyOK(res)
	if got := fake.Routes(z); !slices.Equal(got, []string{"app.example.com/*=app"}) {
		t.Errorf("routes: %v", got)
	}
	if got := fake.CustomDomains(account); !slices.Equal(got, []string{"api.example.com=app"}) {
		t.Errorf("custom domains: %v", got)
	}
	w.planIsEmpty()
}

// TestWorkerReconcile checks that routes and custom domains the manifest
// does not write are left alone, unless the collection is authoritative,
// which deletes them with what the API deletes on its own.
func TestWorkerReconcile(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "app", true, false, false)
	fake.AddRoute(z, "old.example.com/*", "app")
	fake.AddCustomDomain(account, z, "old-api.example.com", "app")
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: app.example.com/*\n  custom_domains: []\n"))
	res := w.plan()
	if strings.Contains(w.out.String(), "old.example") || strings.Contains(w.out.String(), "old-api") {
		t.Errorf("additive shows what it leaves alone:\n%s", w.out.String())
	}
	w.applyOK(res)
	if got := fake.Routes(z); !slices.Equal(got, []string{"app.example.com/*=app", "old.example.com/*=app"}) {
		t.Errorf("routes: %v", got)
	}
	w.planIsEmpty()

	w.workerManifest(workerDoc("reconcile: { routes: authoritative, custom_domains: authoritative }\n", "  routes:\n    - pattern: app.example.com/*\n  custom_domains: []\n"))
	w.out.Reset()
	res = w.plan()
	w.mustContain("- old.example.com/*", "not in manifests; reconcile: authoritative", "reach the origin directly",
		"- old-api.example.com", "implied: - AAAA old-api.example.com 100:: (read-only), deleted by the API")
	w.applyOK(res)
	if got := fake.Routes(z); !slices.Equal(got, []string{"app.example.com/*=app"}) {
		t.Errorf("routes: %v", got)
	}
	if got := fake.CustomDomains(account); len(got) != 0 {
		t.Errorf("custom domains: %v", got)
	}
	for _, r := range fake.Records(z) {
		if r.Name == "old-api.example.com" {
			t.Errorf("the custom domain's record is left: %+v", r)
		}
	}
	w.planIsEmpty()
}

// TestWorkerPlanErrors checks what cf-infra refuses: a route or custom
// domain of another Worker, a hostname with a record the attach would
// collide with, read-only ones and the Zone manifest's included, and an
// authoritative collection that is not written.
func TestWorkerPlanErrors(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "app", true, false, false)
	fake.AddWorker(account, "other", true, false, false)
	fake.AddRoute(z, "taken.example.com/*", "other")
	fake.AddCustomDomain(account, z, "taken-api.example.com", "other")
	w.addRecord(cffake.Record{Type: "A", Name: "a.example.com", Content: "192.0.2.1", TTL: 1})
	w.addRecord(cffake.Record{Type: "AAAA", Name: "aaaa.example.com", Content: "2001:db8::1", TTL: 1})
	w.addRecord(cffake.Record{Type: "TXT", Name: "txt.example.com", Content: "\"x\"", TTL: 1})
	for _, tc := range []struct{ spec, want string }{
		{"  routes:\n    - pattern: taken.example.com/*\n", "route taken.example.com/* points to Worker other"},
		{"  custom_domains:\n    - hostname: taken-api.example.com\n", "custom domain taken-api.example.com belongs to Worker other"},
		{"  custom_domains:\n    - hostname: a.example.com\n", "the hostname has an A record"},
		{"  custom_domains:\n    - hostname: aaaa.example.com\n", "the hostname has an AAAA record"},
		{"  routes:\n    - pattern: app.example.org/*\n", "no zone of the account that the token can see holds the hostname of route app.example.org/*"},
	} {
		w.workerManifest(workerDoc("", tc.spec))
		w.planFails(tc.want)
	}
	// A TXT does not collide.
	w.workerManifest(workerDoc("", "  custom_domains:\n    - hostname: txt.example.com\n"))
	w.out.Reset()
	if res := w.plan(); len(res.Failed()) > 0 {
		t.Errorf("TXT collides:\n%s", w.out.String())
	}
	// A record the Zone manifest writes collides too.
	w.manifest(header("spec:\n") + "  records:\n    - { name: zz, type: CNAME, content: example.net }\n")
	w.workerManifest(workerDoc("", "  custom_domains:\n    - hostname: zz.example.com\n"))
	w.planFails("a CNAME record written at")

	w.workerManifest(workerDoc("reconcile: { routes: authoritative }\n", "  custom_domains: []\n"))
	w.out.Reset()
	if _, err := w.engine().Plan(t.Context(), []string{w.dir}); err == nil {
		t.Fatalf("an authoritative collection that is not written passes validation")
	}
	w.mustContain("reconcile.routes is authoritative but spec.routes is not written")
}

// TestWorkerChangedAfterPlan checks that a route made by someone else
// between plan and apply stops the Worker before anything is sent.
func TestWorkerChangedAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "app", true, false, false)
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: app.example.com/*\n"))
	res := w.plan()
	fake.AddRoute(z, "app.example.com/*", "other")
	if _, err := w.engine().Apply(t.Context(), res); err == nil {
		t.Fatalf("apply succeeded:\n%s", w.out.String())
	}
	w.mustContain("route app.example.com/* changed after plan; nothing was sent")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestWorkerAfterAccess checks that a Worker's route waits for the Access
// application protecting its hostname, and is not sent when it fails.
func TestWorkerAfterAccess(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddWorker(account, "app", true, false, false)
	w.accessManifest(appDoc("app", "  domain: app.example.com\n  session_duration: 24h\n"))
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: app.example.com/*\n"))
	fake.AccessHook = func(method, path string) (int, int, bool) { return 500, 10000, false }
	res := w.plan()
	if _, err := w.engine().Apply(t.Context(), res); err == nil {
		t.Fatalf("apply succeeded")
	}
	w.mustContain("Worker acme/app  not run: AccessApplication app")
	if got := fake.Routes(w.fakeZone()); len(got) != 0 {
		t.Errorf("routes: %v", got)
	}
}

// TestWorkerDocument checks the entries of a Worker's change.
func TestWorkerDocument(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddWorker(account, "app", true, false, false)
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: app.example.com/*\n  custom_domains:\n    - hostname: api.example.com\n"))
	res := w.plan()
	d := w.engine().PlanDocument(res)
	var got []string
	for _, c := range d.Changes {
		got = append(got, c.Resource+" "+c.Action+" "+c.Name)
	}
	want := []string{"worker_route create app.example.com/*", "worker_custom_domain create api.example.com"}
	if !slices.Equal(got, want) || d.Summary.Update != 1 {
		t.Errorf("changes: %v, summary %+v", got, d.Summary)
	}
	results := w.applyOK(res)
	ad := w.engine().ApplyDocument(res, results)
	if *ad.Summary.Applied != 1 || ad.Changes[0].Status != "applied" || ad.Changes[1].Status != "applied" {
		t.Errorf("apply document: %+v %+v", ad.Summary, ad.Changes)
	}
}

// TestWorkerImportThenPlanIsEmpty checks that the Workers import writes
// plan right after with no changes, including a Worker with workers.dev
// enabled behind Access, which is a warning, and a route in a zone the
// token cannot see.
func TestWorkerImportThenPlanIsEmpty(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "app", true, true, true)
	fake.AddWorker(account, "bare", false, false, false)
	fake.AddRoute(z, "app.example.com/*", "app")
	fake.AddRoute(z, "raw.example.com", "app")
	fake.AddRoute(&cffake.Zone{ID: "zone-unseen"}, "app.example.net/*", "app")
	fake.AddCustomDomain(account, z, "api.example.com", "app")
	fake.AddApp(account, map[string]any{"name": "app", "type": "self_hosted", "domain": "app.example.com"})
	w.importAll()
	got := w.file("workers.yaml")
	for _, want := range []string{"name: app\n", "pattern: \"app.example.com/*\"", "pattern: \"app.example.net/*\"", "pattern: raw.example.com\n", "hostname: api.example.com", "name: bare\nspec: {}"} {
		if !strings.Contains(got, want) {
			t.Errorf("workers.yaml does not hold %q:\n%s", want, got)
		}
	}
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("import wrote: %v", writes)
	}
	w.out.Reset()
	res := w.plan()
	if len(res.Changed()) > 0 || len(res.Failed()) > 0 {
		t.Fatalf("the plan after import is not empty:\n%s", w.out.String())
	}
	w.mustContain("workers.dev and preview URLs are enabled, and Access protects app.example.com/*")
}

// TestCustomDomainAlsoARecord checks that a custom domain the Worker has
// is an error when a Zone manifest writes a record of its hostname.
func TestCustomDomainAlsoARecord(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "app", true, false, false)
	fake.AddCustomDomain(account, z, "api.example.com", "app")
	w.workerManifest(workerDoc("", "  custom_domains:\n    - hostname: api.example.com\n"))
	w.manifest(header("spec:\n") + "  records:\n    - { name: api, type: A, content: 192.0.2.1 }\n")
	w.planFails("custom domain api.example.com is also written as an A record")
}

// TestWorkerDeleteReadBack checks that a deleted route and custom domain
// are read back: a delete whose result cannot be read is reported as
// applied, but not as sent, and stops the Worker.
func TestWorkerDeleteReadBack(t *testing.T) {
	for _, tc := range []struct{ name, kind, read, want string }{
		{"route", "routes", "workers/routes", "the routes could not be read back"},
		{"custom domain", "custom_domains", "workers/domains", "the custom domains could not be read back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			z := w.fakeZone()
			fake.AddWorker(account, "app", true, false, false)
			fake.AddRoute(z, "old.example.com/*", "app")
			fake.AddCustomDomain(account, z, "old-api.example.com", "app")
			w.workerManifest(workerDoc("reconcile: { "+tc.kind+": authoritative }\n", "  routes: []\n  custom_domains: []\n"))
			res := w.plan()
			deleted := false
			fake.WorkerHook = func(method, path string) (int, int, bool) {
				if method == "DELETE" && strings.Contains(path, tc.read) {
					deleted = true
				}
				return 0, 0, false
			}
			fake.WorkerReadHook = func(path string) (int, int) {
				if deleted && strings.Contains(path, tc.read) {
					return 500, 1000
				}
				return 0, 0
			}
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || !deleted || stoppedWith(results[0]) != write.Mismatched {
				t.Fatalf("want the delete read back and reported: %v\n%s", err, w.out.String())
			}
			w.mustContain(tc.want)
		})
	}
}
