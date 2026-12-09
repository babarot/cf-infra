package infra

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

const workerAddsBoth = "  routes:\n    - pattern: app.example.com/*\n  custom_domains:\n    - hostname: api.example.com\n"

// applyStopped applies res, which must fail, and returns the result of the
// Worker's write that stopped it.
func (w *world) applyStopped(res *PlanResult) write.Result {
	w.t.Helper()
	results, err := w.engine().Apply(w.t.Context(), res)
	if err == nil {
		w.t.Fatalf("apply succeeded:\n%s", w.out.String())
	}
	for _, r := range results {
		if op, ok := r.Stopped(); ok {
			return op.Outcome.Result
		}
	}
	w.t.Fatalf("nothing stopped:\n%s", w.out.String())
	return write.Succeeded
}

// TestWorkerRecheck checks what apply reads again before the first route or
// custom domain: each change someone else makes between plan and apply
// stops the Worker with nothing sent.
func TestWorkerRecheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		manif  string
		setup  func(f *cffake.Fake, z *cffake.Zone)
		change func(f *cffake.Fake, z *cffake.Zone)
		want   string
	}{
		{"worker deleted", workerAddsBoth, nil,
			func(f *cffake.Fake, z *cffake.Zone) { f.DeleteWorker(account, "app") },
			"the Worker no longer exists; nothing was sent; run plan again"},
		{"never deployed", workerAddsBoth, nil,
			func(f *cffake.Fake, z *cffake.Zone) {
				f.UpdateWorker(account, "app", func(x *cffake.FakeWorker) { x.Deployed = false })
			},
			"the Worker reads as never deployed"},
		{"workers.dev changed", workerAddsBoth, nil,
			func(f *cffake.Fake, z *cffake.Zone) {
				f.UpdateWorker(account, "app", func(x *cffake.FakeWorker) { x.WorkersDev = true })
			},
			"the Worker's workers.dev or preview setting changed after plan"},
		{"preview changed", workerAddsBoth, nil,
			func(f *cffake.Fake, z *cffake.Zone) {
				f.UpdateWorker(account, "app", func(x *cffake.FakeWorker) { x.Previews = true })
			},
			"the Worker's workers.dev or preview setting changed after plan"},
		{"route added", "  routes:\n    - pattern: app.example.com/*\n",
			nil,
			func(f *cffake.Fake, z *cffake.Zone) { f.AddRoute(z, "extra.example.com/*", "app") },
			"the Worker's routes changed after plan; nothing was sent"},
		{"route removed", "  routes:\n    - pattern: app.example.com/*\n",
			func(f *cffake.Fake, z *cffake.Zone) { f.AddRoute(z, "old.example.com/*", "app") },
			func(f *cffake.Fake, z *cffake.Zone) { f.DeleteRoute(z, "old.example.com/*") },
			"the Worker's routes changed after plan; nothing was sent"},
		{"custom domain added", "  custom_domains:\n    - hostname: api.example.com\n", nil,
			func(f *cffake.Fake, z *cffake.Zone) { f.AddCustomDomain(account, z, "extra.example.com", "app") },
			"the Worker's custom domains changed after plan; nothing was sent"},
		{"custom domain removed", "  custom_domains:\n    - hostname: api.example.com\n",
			func(f *cffake.Fake, z *cffake.Zone) { f.AddCustomDomain(account, z, "old.example.com", "app") },
			func(f *cffake.Fake, z *cffake.Zone) { f.DeleteCustomDomain(account, "old.example.com") },
			"the Worker's custom domains changed after plan; nothing was sent"},
		{"hostname taken by another Worker", "  custom_domains:\n    - hostname: api.example.com\n", nil,
			func(f *cffake.Fake, z *cffake.Zone) {
				f.AddWorker(account, "other", true, false, false)
				f.AddCustomDomain(account, z, "api.example.com", "other")
			},
			"custom domain api.example.com changed after plan; nothing was sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			z := w.fakeZone()
			fake.AddWorker(account, "app", true, false, false)
			if tc.setup != nil {
				tc.setup(fake, z)
			}
			w.workerManifest(workerDoc("", tc.manif))
			res := w.plan()
			if len(res.Failed()) > 0 {
				t.Fatalf("plan failed:\n%s", w.out.String())
			}
			tc.change(fake, z)
			if got := w.applyStopped(res); got != write.Failed {
				t.Errorf("stopped with %v, want failed", got)
			}
			w.mustContain(tc.want)
			if writes := fake.Writes(); len(writes) != 0 {
				t.Errorf("writes: %v", writes)
			}
		})
	}
}

// TestWorkerCreateAfterPlanRace checks that a Worker made by someone else
// after plan stops the creation before anything is sent.
func TestWorkerCreateAfterPlanRace(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.fakeZone()
	w.workerManifest(workerDoc("", "  {}\n"))
	res := w.plan()
	w.mustContain("will be created")
	fake.AddWorker(account, "app", true, false, false)
	if got := w.applyStopped(res); got != write.Failed {
		t.Errorf("stopped with %v, want failed", got)
	}
	w.mustContain("a Worker of that name exists, made after plan; nothing was sent; run plan again")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestWorkerRereadFails checks that a read that fails before the writes
// (the Worker itself, its routes, the custom domains, a zone's routes, and
// the Worker's existence before creating it) stops the Worker with nothing
// sent, and names what could not be read.
func TestWorkerRereadFails(t *testing.T) {
	for _, tc := range []struct {
		name, manif, suffix, want string
		fresh                     bool
	}{
		{"lookup", workerAddsBoth, "/workers/workers/app", "the Worker could not be read again before sending", false},
		{"script routes", workerAddsBoth, "/workers/scripts/app/routes", "the Worker's routes could not be read again before sending", false},
		{"domains", workerAddsBoth, "/workers/domains", "the custom domains could not be read again before sending", false},
		{"zone routes", workerAddsBoth, "/workers/routes", "could not be read again before sending", false},
		{"before creating", "  {}\n", "/workers/workers/app", "whether the Worker exists could not be read again before creating it", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.fakeZone()
			if !tc.fresh {
				fake.AddWorker(account, "app", true, false, false)
			}
			w.workerManifest(workerDoc("", tc.manif))
			res := w.plan()
			if len(res.Failed()) > 0 {
				t.Fatalf("plan failed:\n%s", w.out.String())
			}
			fake.WorkerReadHook = func(path string) (int, int) {
				if strings.HasSuffix(path, tc.suffix) {
					return 500, 10000
				}
				return 0, 0
			}
			if got := w.applyStopped(res); got != write.Failed {
				t.Errorf("stopped with %v, want failed", got)
			}
			w.mustContain(tc.want)
			if writes := fake.Writes(); len(writes) != 0 {
				t.Errorf("writes: %v", writes)
			}
		})
	}
}

// TestWorkerWriteErrorCodes checks that the API's refusals of a route or
// custom domain are reported with what they mean, and that the Worker
// stops there.
func TestWorkerWriteErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		name, method, suffix string
		status, code         int
		want                 string
	}{
		{"route exists", "POST", "/workers/routes", 409, 10020, "a route of this pattern was made after plan; run plan again"},
		{"route without Worker", "POST", "/workers/routes", 400, 10019, "the API says the Worker does not exist or was never deployed"},
		{"domain in use", "PUT", "/workers/domains", 409, 100116, "the hostname became another Worker's custom domain after plan; run plan again"},
		{"domain records", "PUT", "/workers/domains", 409, 100117, "the hostname has a DNS record the custom domain collides with; run plan again"},
		{"domain without deployment", "PUT", "/workers/domains", 400, 100124, "the API says the Worker was never deployed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.fakeZone()
			fake.AddWorker(account, "app", true, false, false)
			if tc.method == "POST" {
				w.workerManifest(workerDoc("", "  routes:\n    - pattern: app.example.com/*\n"))
			} else {
				w.workerManifest(workerDoc("", "  custom_domains:\n    - hostname: api.example.com\n"))
			}
			res := w.plan()
			fake.WorkerHook = func(method, path string) (int, int, bool) {
				if method == tc.method && strings.HasSuffix(path, tc.suffix) {
					return tc.status, tc.code, false
				}
				return 0, 0, false
			}
			if got := w.applyStopped(res); got != write.Failed {
				t.Errorf("stopped with %v, want failed", got)
			}
			w.mustContain(tc.want)
		})
	}
}

// TestWorkerStopsAtFirstFailedWrite checks that a refused route stops the
// Worker before its custom domains are sent.
func TestWorkerStopsAtFirstFailedWrite(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.fakeZone()
	fake.AddWorker(account, "app", true, false, false)
	w.workerManifest(workerDoc("", workerAddsBoth))
	res := w.plan()
	fake.WorkerHook = func(method, path string) (int, int, bool) {
		if method == "POST" {
			return 500, 10000, false
		}
		return 0, 0, false
	}
	w.applyStopped(res)
	if got := fake.CustomDomains(account); len(got) != 0 {
		t.Errorf("custom domains: %v", got)
	}
	if writes := fake.Writes(); len(writes) != 1 {
		t.Errorf("writes: %v", writes)
	}
}

// TestWorkerResponseMismatch checks that a write whose response does not
// match what was sent is reported as mismatched (ADR-005): the Worker's
// creation, a route, and a custom domain.
func TestWorkerResponseMismatch(t *testing.T) {
	for _, tc := range []struct {
		name, manif, method, suffix string
		fresh                       bool
		change                      func(m map[string]any)
		want                        []string
	}{
		{"create name", "  {}\n", "POST", "/workers/workers", true,
			func(m map[string]any) { m["name"] = "other" }, []string{"name came back as other"}},
		{"route pattern", "  routes:\n    - pattern: app.example.com/*\n", "POST", "/workers/routes", false,
			func(m map[string]any) { m["pattern"] = "else.example.com/*" }, []string{"pattern came back as else.example.com/*"}},
		{"route script", "  routes:\n    - pattern: app.example.com/*\n", "POST", "/workers/routes", false,
			func(m map[string]any) { m["script"] = "other" }, []string{"script came back as other"}},
		{"domain hostname", "  custom_domains:\n    - hostname: api.example.com\n", "PUT", "/workers/domains", false,
			func(m map[string]any) { m["hostname"] = "else.example.com" }, []string{"hostname came back as else.example.com"}},
		{"domain service", "  custom_domains:\n    - hostname: api.example.com\n", "PUT", "/workers/domains", false,
			func(m map[string]any) { m["service"] = "other" }, []string{"service came back as other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.fakeZone()
			if !tc.fresh {
				fake.AddWorker(account, "app", true, false, false)
			}
			w.workerManifest(workerDoc("", tc.manif))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if m, ok := result.(map[string]any); ok && method == tc.method && strings.HasSuffix(path, tc.suffix) {
					tc.change(m)
				}
			}
			if got := w.applyStopped(res); got != write.Mismatched {
				t.Errorf("stopped with %v, want mismatched", got)
			}
			w.mustContain(tc.want...)
		})
	}
}

// TestWorkerRouteReadBack checks a route response that holds the ID only:
// the route is read back by it and verified, and a response that does not
// name a route the zone holds, or has no ID, is reported as mismatched.
func TestWorkerRouteReadBack(t *testing.T) {
	setup := func(t *testing.T) (*world, *cffake.Fake, *PlanResult) {
		w := newWorld(t)
		fake := w.fake()
		w.fakeZone()
		fake.AddWorker(account, "app", true, false, false)
		w.workerManifest(workerDoc("", "  routes:\n    - pattern: app.example.com/*\n"))
		return w, fake, w.plan()
	}
	idOnly := func(f func(m map[string]any)) func(method, path string, result any) {
		return func(method, path string, result any) {
			if m, ok := result.(map[string]any); ok && method == "POST" && strings.HasSuffix(path, "/workers/routes") {
				delete(m, "pattern")
				delete(m, "script")
				f(m)
			}
		}
	}

	t.Run("read back and verified", func(t *testing.T) {
		w, fake, res := setup(t)
		fake.ResponseHook = idOnly(func(m map[string]any) {})
		w.applyOK(res)
		if got := fake.Routes(w.fakeZone()); !slices.Equal(got, []string{"app.example.com/*=app"}) {
			t.Errorf("routes: %v", got)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(m map[string]any)
		want   string
	}{
		{"no ID", func(m map[string]any) { delete(m, "id") }, "it was created, but the response has no ID"},
		{"unknown ID", func(m map[string]any) { m["id"] = "nope" }, "it was created, but the zone's routes do not hold it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, fake, res := setup(t)
			fake.ResponseHook = idOnly(tc.change)
			if got := w.applyStopped(res); got != write.Mismatched {
				t.Errorf("stopped with %v, want mismatched", got)
			}
			w.mustContain(tc.want)
		})
	}
	t.Run("zone routes cannot be read", func(t *testing.T) {
		w, fake, res := setup(t)
		var written atomic.Bool
		fake.ResponseHook = func(method, path string, result any) {
			if method == "POST" {
				written.Store(true)
				if m, ok := result.(map[string]any); ok {
					delete(m, "pattern")
					delete(m, "script")
				}
			}
		}
		fake.WorkerReadHook = func(path string) (int, int) {
			if written.Load() && strings.HasSuffix(path, "/workers/routes") {
				return 500, 10000
			}
			return 0, 0
		}
		if got := w.applyStopped(res); got != write.Mismatched {
			t.Errorf("stopped with %v, want mismatched", got)
		}
		w.mustContain("it was created, but could not be read back")
	})
}
