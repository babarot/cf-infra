package infra

import (
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
)

// TestWorkersDevAndAccess checks ADR-011's rule on workers.dev: adding a
// route that Access protects to an exposed Worker is an error, an
// exposure the plan does not change is a warning, an Access application
// that starts protecting an exposed Worker's hostname is an error, and a
// path that cannot overlap is not.
func TestWorkersDevAndAccess(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "app", true, true, false)
	fake.AddApp(account, map[string]any{"name": "admin", "type": "self_hosted", "domain": "admin.example.com"})
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: admin.example.com/*\n"))
	w.planFails("workers.dev of Worker app is enabled", "admin.example.com/* is protected by the Access application admin")

	// An existing route behind Access: a warning, and an empty plan.
	fake.AddRoute(z, "admin.example.com/*", "app")
	w.out.Reset()
	if res := w.plan(); len(res.Failed()) > 0 || len(res.Changed()) > 0 {
		t.Fatalf("an unchanged exposure is not a warning:\n%s", w.out.String())
	}
	w.mustContain("workers.dev is enabled, and Access protects admin.example.com/* (Access application admin)")

	// A new application in front of the exposed Worker is an error.
	fake.AddRoute(z, "shop.example.com/*", "app")
	w.workerManifest("")
	w.accessManifest(appDoc("shop", "  domain: shop.example.com\n  session_duration: 24h\n"))
	w.planFails("this plan makes the Access application protect shop.example.com, but Worker app (workers.dev enabled) answers for it")

	// A route whose path cannot reach the protected path is not.
	w.accessManifest("")
	fake.AddApp(account, map[string]any{"name": "blog", "type": "self_hosted", "domain": "blog.example.com/admin"})
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: blog.example.com/api/*\n"))
	w.out.Reset()
	if res := w.plan(); len(res.Failed()) > 0 {
		t.Errorf("a path that cannot overlap is an error:\n%s", w.out.String())
	}
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: blog.example.com/*\n"))
	w.planFails("blog.example.com/* is protected by the Access application blog")
}

// TestPathsOverlap checks when a route's path and an Access
// application's path can match one request.
func TestPathsOverlap(t *testing.T) {
	for _, tc := range []struct {
		route, app string
		want       bool
	}{
		{"/*", "", true},
		{"/api/*", "admin", false},
		{"/api/*", "api", true},
		{"/api/*", "api/v1", true},
		{"/*", "admin", true},
		{"/admin", "admin", true},
		{"/api", "admin", false},
		{"/a*b", "c", true},
		{"/api/*", "x*", false},
		{"/api/*", "x*y", true},
	} {
		if got := pathsOverlap(tc.route, tc.app); got != tc.want {
			t.Errorf("pathsOverlap(%q, %q) = %v, want %v", tc.route, tc.app, got, tc.want)
		}
	}
}

// TestAccessRechecksWorkersDev checks that an Access application planned
// in front of a Worker is not sent when the Worker's workers.dev is
// enabled between plan and apply.
func TestAccessRechecksWorkersDev(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "app", true, false, false)
	fake.AddRoute(z, "shop.example.com/*", "app")
	w.accessManifest(appDoc("shop", "  domain: shop.example.com\n  session_duration: 24h\n"))
	res := w.plan()
	fake.UpdateWorker(account, "app", func(x *cffake.FakeWorker) { x.WorkersDev = true })
	if _, err := w.engine().Apply(t.Context(), res); err == nil {
		t.Fatalf("apply succeeded:\n%s", w.out.String())
	}
	w.mustContain("came to answer for shop.example.com with workers.dev or preview URLs enabled")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestWildcardAccessCoversSubzones checks that an application on a
// wildcard is checked against the routes of the zones under it.
func TestWildcardAccessCoversSubzones(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	sub := fake.AddZone("sub.example.com", "acme")
	fake.AddWorker(account, "app", true, true, false)
	fake.AddRoute(sub, "sub.example.com/*", "app")
	w.accessManifest(appDoc("all", "  domain: \"*.example.com\"\n  session_duration: 24h\n"))
	w.planFails("this plan makes the Access application protect *.example.com, but Worker app (workers.dev enabled) answers for it")
}

// TestWorkerRechecksAccess checks that a route planned for a Worker with
// workers.dev enabled is not added when an Access application comes to
// protect it between plan and apply.
func TestWorkerRechecksAccess(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.fakeZone()
	fake.AddWorker(account, "app", true, true, false)
	w.workerManifest(workerDoc("", "  routes:\n    - pattern: shop.example.com/*\n"))
	res := w.plan()
	fake.AddApp(account, map[string]any{"name": "shop", "type": "self_hosted", "domain": "shop.example.com"})
	if _, err := w.engine().Apply(t.Context(), res); err == nil {
		t.Fatalf("apply succeeded:\n%s", w.out.String())
	}
	w.mustContain("after plan, the Access application shop came to protect shop.example.com/*")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestAccessKeepsFoundExposure checks that a Worker that cannot be read
// does not turn an exposure already found into a warning.
func TestAccessKeepsFoundExposure(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	fake.AddWorker(account, "a", true, true, false)
	fake.AddRoute(z, "a.example.com/*", "a")
	fake.AddRoute(z, "b.example.com/*", "b")
	hit := false
	fake.WorkerReadHook = func(path string) (int, int) {
		if strings.HasSuffix(path, "/workers/workers/b") {
			hit = true
			return 403, 10000
		}
		return 0, 0
	}
	w.accessManifest(appDoc("all", "  domain: \"*.example.com\"\n  session_duration: 24h\n"))
	w.planFails("but Worker a (workers.dev enabled) answers for it")
	if !hit {
		t.Error("Worker b was not read")
	}
}

// TestR2Exposure checks the warning about r2.dev on a bucket that Access
// protects through a custom domain, and that what cannot be read is
// reported as not checked.
func TestR2Exposure(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	fake.AddR2CustomDomain(account, key, w.fakeZone(), "img.example.com", true, "")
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
