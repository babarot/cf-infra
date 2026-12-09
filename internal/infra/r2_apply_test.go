package infra

import (
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

const r2Base = "accounts/acc-acme/r2/buckets"

// applyStopsAt applies the plan, which must fail with the first change
// stopped at want, and the output must show msgs.
func (w *world) applyStopsAt(res *PlanResult, want write.Result, msgs ...string) []ApplyResult {
	w.t.Helper()
	results, err := w.engine().Apply(w.t.Context(), res)
	if err == nil || len(results) == 0 || stoppedWith(results[0]) != want {
		w.t.Fatalf("want an apply stopped with %v: %v\n%s", want, err, w.out.String())
	}
	w.mustContain(msgs...)
	return results
}

// TestR2CreateMismatch checks that a bucket that is created in another
// jurisdiction or location than the one sent is reported as mismatched,
// and that one that cannot be read back is too.
func TestR2CreateMismatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		spec   string
		change func(b *cffake.R2Bucket)
		read   func(path, j string) (int, int)
		want   []string
	}{
		{"the jurisdiction", "  location_hint: enam\n", func(b *cffake.R2Bucket) { b.Jurisdiction = "eu" }, nil,
			[]string{"jurisdiction came back as eu"}},
		{"the location", "  location_hint: enam\n", func(b *cffake.R2Bucket) { b.Location = "WEUR" }, nil,
			[]string{"location came back as WEUR, not ENAM"}},
		{"the bucket is not there", "  {}\n", nil, func(path, j string) (int, int) {
			if path == "images" {
				return 404, 10006
			}
			return 0, 0
		}, []string{"it was created, but could not be read back: the API says it does not exist"}},
		{"the bucket cannot be read", "  {}\n", nil, func(path, j string) (int, int) {
			if path == "images" {
				return 500, 10001
			}
			return 0, 0
		}, []string{"it was created, but could not be read back"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.r2Manifest(bucketDoc("", tc.spec))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if method == "POST" && path == r2Base && tc.change != nil {
					fake.UpdateR2BucketInHook(account, "default/images", tc.change)
				}
			}
			fake.R2ReadHook = tc.read
			w.applyStopsAt(res, write.Mismatched, tc.want...)
		})
	}
}

// TestR2WriteFailures checks that a failed write of the creation, of a
// custom domain's attach or detach, or of r2.dev, stops the bucket there
// as failed.
func TestR2WriteFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(f *cffake.Fake, z *cffake.Zone)
		spec   string
		reconc string
		fail   func(method, path string) bool
		want   string
	}{
		{"the creation", nil, "  {}\n", "", func(m, p string) bool { return m == "POST" && strings.HasSuffix(p, "/r2/buckets") }, "create: failed"},
		{"the attach", nil, "  custom_domains:\n    - domain: img.example.com\n", "", func(m, p string) bool { return m == "POST" && strings.HasSuffix(p, "/domains/custom") }, "failed"},
		{"the detach", func(f *cffake.Fake, z *cffake.Zone) {
			k := f.AddR2Bucket(account, "default", "images", "ENAM")
			f.AddR2CustomDomain(account, k, z, "old.example.com", true, "")
		}, "  custom_domains: []\n", "reconcile: { custom_domains: authoritative }\n",
			func(m, p string) bool { return m == "DELETE" && strings.Contains(p, "/domains/custom/") }, "failed"},
		{"the change", func(f *cffake.Fake, z *cffake.Zone) {
			k := f.AddR2Bucket(account, "default", "images", "ENAM")
			f.AddR2CustomDomain(account, k, z, "img.example.com", true, "")
		}, "  custom_domains:\n    - domain: img.example.com\n      enabled: false\n", "",
			func(m, p string) bool { return m == "PUT" && strings.Contains(p, "/domains/custom/") }, "failed"},
		{"r2.dev", func(f *cffake.Fake, z *cffake.Zone) { f.AddR2Bucket(account, "default", "images", "ENAM") },
			"  managed_domain: { enabled: true }\n", "", func(m, p string) bool { return m == "PUT" && strings.HasSuffix(p, "/domains/managed") }, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			z := w.fakeZone()
			if tc.setup != nil {
				tc.setup(fake, z)
			}
			w.r2Manifest(bucketDomainsDoc(tc.reconc, tc.spec))
			res := w.plan()
			fake.R2Hook = func(method, path string) (int, int, bool) {
				if tc.fail(method, path) {
					return 400, 10040, false
				}
				return 0, 0, false
			}
			w.applyStopsAt(res, write.Failed, tc.want)
		})
	}
}

// TestR2CustomDomainMismatch checks that an attach or a change whose
// response does not say what was sent is reported as mismatched, with what
// came back; the API answers with the fields it was sent.
func TestR2CustomDomainMismatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		exists bool
		spec   string
		change func(m map[string]any)
		want   []string
	}{
		{"attach: another domain", false, "  custom_domains:\n    - domain: img.example.com\n", func(m map[string]any) { m["domain"] = "other.example.com" },
			[]string{`domain came back as "other.example.com"`}},
		{"attach: enabled", false, "  custom_domains:\n    - domain: img.example.com\n", func(m map[string]any) { m["enabled"] = false },
			[]string{"enabled came back as false"}},
		{"attach: enabled missing", false, "  custom_domains:\n    - domain: img.example.com\n", func(m map[string]any) { delete(m, "enabled") },
			[]string{"enabled came back as missing"}},
		{"attach: minTLS", false, "  custom_domains:\n    - domain: img.example.com\n      min_tls: \"1.2\"\n", func(m map[string]any) { m["minTLS"] = "1.0" },
			[]string{"minTLS came back as 1.0"}},
		{"attach: minTLS missing", false, "  custom_domains:\n    - domain: img.example.com\n      min_tls: \"1.2\"\n", func(m map[string]any) { delete(m, "minTLS") },
			[]string{"minTLS came back as missing"}},
		{"change: enabled", true, "  custom_domains:\n    - domain: img.example.com\n      enabled: false\n", func(m map[string]any) { m["enabled"] = true },
			[]string{"enabled came back as true"}},
		{"change: minTLS", true, "  custom_domains:\n    - domain: img.example.com\n      min_tls: \"1.3\"\n", func(m map[string]any) { m["minTLS"] = "1.2" },
			[]string{"minTLS came back as 1.2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			z := w.fakeZone()
			if tc.exists {
				k := fake.AddR2Bucket(account, "default", "images", "ENAM")
				fake.AddR2CustomDomain(account, k, z, "img.example.com", true, "")
			}
			w.r2Manifest(bucketDomainsDoc("", tc.spec))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if m, ok := result.(map[string]any); ok && strings.Contains(path, "/domains/custom") && (method == "POST" || method == "PUT") {
					tc.change(m)
				}
			}
			w.applyStopsAt(res, write.Mismatched, tc.want...)
		})
	}
}

// TestR2CustomDomainDetachChecks checks that a detach is checked by
// reading the list back: a domain still listed, or a list that cannot be
// read, is mismatched.
func TestR2CustomDomainDetachChecks(t *testing.T) {
	setup := func(t *testing.T) (*world, *cffake.Fake, *PlanResult) {
		w := newWorld(t)
		fake := w.fake()
		z := w.fakeZone()
		k := fake.AddR2Bucket(account, "default", "images", "ENAM")
		fake.AddR2CustomDomain(account, k, z, "old.example.com", true, "")
		w.r2Manifest(bucketDomainsDoc("reconcile: { custom_domains: authoritative }\n", "  custom_domains: []\n"))
		return w, fake, w.plan()
	}
	t.Run("still listed", func(t *testing.T) {
		w, fake, res := setup(t)
		fake.ResponseHook = func(method, path string, result any) {
			if method == "DELETE" {
				fake.UpdateR2BucketInHook(account, "default/images", func(b *cffake.R2Bucket) {
					b.CustomDomains = append(b.CustomDomains, cffake.R2CustomDomain{Domain: "old.example.com", Enabled: true})
				})
			}
		}
		w.applyStopsAt(res, write.Mismatched, "the custom domain is still listed")
	})
	t.Run("the list cannot be read", func(t *testing.T) {
		w, fake, res := setup(t)
		fake.ResponseHook = func(method, path string, result any) {
			if method == "DELETE" {
				fake.R2ReadHook = func(path, j string) (int, int) {
					if strings.HasSuffix(path, "domains/custom") {
						return 500, 10001
					}
					return 0, 0
				}
			}
		}
		w.applyStopsAt(res, write.Mismatched, "its custom domains was sent, but could not be read back")
	})
}

// TestR2CustomDomainReadAgainFails checks that apply sends nothing when
// the custom domains cannot be read again before the first write.
func TestR2CustomDomainReadAgainFails(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.fakeZone()
	fake.AddR2Bucket(account, "default", "images", "ENAM")
	w.r2Manifest(bucketDomainsDoc("", "  custom_domains:\n    - domain: img.example.com\n"))
	res := w.plan()
	fake.R2ReadHook = func(path, j string) (int, int) {
		if strings.HasSuffix(path, "domains/custom") {
			return 500, 10001
		}
		return 0, 0
	}
	w.applyStopsAt(res, write.Failed, "its custom domains could not be read again before sending")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestR2RulesChangedAfterPlan checks that apply sends nothing when the
// CORS configuration or r2.dev changed, or cannot be read, after plan.
func TestR2RulesChangedAfterPlan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		spec   string
		change func(f *cffake.Fake)
		want   string
	}{
		{"CORS changed", "  cors:\n    - allowed: { origins: ['*'], methods: [GET] }\n", func(f *cffake.Fake) {
			f.UpdateR2Bucket(account, "default/images", func(b *cffake.R2Bucket) { b.CORS = []any{corsRule("https://a.example.com", "PUT")} })
		}, "its CORS configuration changed after plan; nothing was sent"},
		{"CORS cannot be read", "  cors:\n    - allowed: { origins: ['*'], methods: [GET] }\n", func(f *cffake.Fake) {
			f.R2ReadHook = func(path, j string) (int, int) {
				if strings.HasSuffix(path, "/cors") {
					return 500, 10001
				}
				return 0, 0
			}
		}, "its CORS configuration could not be read again before sending"},
		{"r2.dev changed", "  managed_domain: { enabled: true }\n", func(f *cffake.Fake) {
			f.UpdateR2Bucket(account, "default/images", func(b *cffake.R2Bucket) { b.ManagedDomain = true })
		}, "its r2.dev setting changed after plan; nothing was sent"},
		{"r2.dev cannot be read", "  managed_domain: { enabled: true }\n", func(f *cffake.Fake) {
			f.R2ReadHook = func(path, j string) (int, int) {
				if strings.HasSuffix(path, "/domains/managed") {
					return 500, 10001
				}
				return 0, 0
			}
		}, "its r2.dev setting could not be read again before sending"},
		{"lifecycle cannot be read", "  lifecycle: []\n", func(f *cffake.Fake) {
			f.R2ReadHook = func(path, j string) (int, int) {
				if strings.HasSuffix(path, "/lifecycle") {
					return 500, 10001
				}
				return 0, 0
			}
		}, "its lifecycle rules could not be read again before sending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			fake.AddR2Bucket(account, "default", "images", "ENAM")
			w.r2Manifest(bucketDoc("", tc.spec))
			res := w.plan()
			tc.change(fake)
			w.applyStopsAt(res, write.Failed, tc.want)
			if writes := fake.Writes(); len(writes) != 0 {
				t.Errorf("writes: %v", writes)
			}
		})
	}
}

// TestR2RulesReadBack checks that a write of CORS, lifecycle rules or
// r2.dev whose result does not read back as sent, or cannot be read back,
// is mismatched, with what came back.
func TestR2RulesReadBack(t *testing.T) {
	broken := func(suffix string) func(path, j string) (int, int) {
		return func(path, j string) (int, int) {
			if strings.HasSuffix(path, suffix) {
				return 500, 10001
			}
			return 0, 0
		}
	}
	for _, tc := range []struct {
		name   string
		spec   string
		method string
		suffix string
		change func(b *cffake.R2Bucket)
		result func(m map[string]any)
		read   bool // the read after the write fails
		want   string
	}{
		{"CORS came back different", "  cors:\n    - allowed: { origins: ['*'], methods: [GET] }\n", "PUT", "/cors",
			func(b *cffake.R2Bucket) { b.CORS = []any{corsRule("https://x.example.com", "PUT")} }, nil, false, "the CORS rules came back as"},
		{"CORS cannot be read back", "  cors:\n    - allowed: { origins: ['*'], methods: [GET] }\n", "PUT", "/cors", nil, nil, true, "its CORS configuration was sent, but could not be read back"},
		{"lifecycle came back different", "  lifecycle: []\n", "PUT", "/lifecycle",
			func(b *cffake.R2Bucket) {
				b.Lifecycle = []any{map[string]any{"id": "x", "enabled": true, "conditions": map[string]any{}}}
			}, nil, false, "the lifecycle rules came back as"},
		{"lifecycle cannot be read back", "  lifecycle: []\n", "PUT", "/lifecycle", nil, nil, true, "its lifecycle rules was sent, but could not be read back"},
		{"r2.dev came back different", "  managed_domain: { enabled: true }\n", "PUT", "/domains/managed", nil,
			func(m map[string]any) { m["enabled"] = false }, false, "enabled came back as false"},
		{"r2.dev answer cannot be read", "  managed_domain: { enabled: true }\n", "PUT", "/domains/managed", nil,
			func(m map[string]any) { delete(m, "enabled") }, false, "the response cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			fake.AddR2Bucket(account, "default", "images", "ENAM")
			w.r2Manifest(bucketDoc("", tc.spec))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if method != tc.method || !strings.HasSuffix(path, tc.suffix) {
					return
				}
				if tc.change != nil {
					fake.UpdateR2BucketInHook(account, "default/images", tc.change)
				}
				if m, ok := result.(map[string]any); ok && tc.result != nil {
					tc.result(m)
				}
				if tc.read {
					fake.R2ReadHook = broken(tc.suffix)
				}
			}
			w.applyStopsAt(res, write.Mismatched, tc.want)
		})
	}
}
