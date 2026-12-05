package infra

import (
	"slices"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
)

func bucketDomainsDoc(reconcile, spec string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: R2Bucket\nmetadata: { name: images }\n" + reconcile + "spec:\n" + spec
}

func (w *world) bucketDomains(key string) []string {
	w.t.Helper()
	b, _ := w.fake().R2Bucket(account, key)
	var out []string
	for _, d := range b.CustomDomains {
		s := d.Domain
		if !d.Enabled {
			s += " disabled"
		}
		if d.MinTLS != "" {
			s += " " + d.MinTLS
		}
		out = append(out, s)
	}
	return out
}

// TestR2CustomDomainOnNewBucket checks that a new bucket gets its custom
// domain in the same apply, with the record the API makes shown, and that
// the plan is empty after.
func TestR2CustomDomainOnNewBucket(t *testing.T) {
	w := newWorld(t)
	z := w.fakeZone()
	w.r2Manifest(bucketDomainsDoc("", "  custom_domains:\n    - domain: img.example.com\n      min_tls: \"1.2\"\n"))
	res := w.plan()
	w.mustContain("+ R2Bucket acme/default/images", "+ img.example.com", "zone example.com  enabled=true min_tls=1.2",
		"implied: + CNAME img.example.com public.r2.dev (proxied, read-only), made by the API")
	w.applyOK(res)
	if got := w.bucketDomains("default/images"); !slices.Equal(got, []string{"img.example.com 1.2"}) {
		t.Errorf("custom domains: %v", got)
	}
	found := false
	for _, r := range w.fake().Records(z) {
		found = found || (r.Name == "img.example.com" && r.Type == "CNAME" && r.Meta.ReadOnly)
	}
	if !found {
		t.Error("the API's CNAME is missing")
	}
	w.planIsEmpty()
}

// TestR2CustomDomainReconcile checks changes in place, that custom domains
// not written are left alone unless authoritative, and the detach with
// what the API removes.
func TestR2CustomDomainReconcile(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	fake.AddR2CustomDomain(account, key, z, "img.example.com", true, "")
	fake.AddR2CustomDomain(account, key, z, "old.example.com", true, "1.0")
	w.r2Manifest(bucketDomainsDoc("", "  custom_domains:\n    - domain: img.example.com\n      enabled: false\n      min_tls: \"1.3\"\n"))
	res := w.plan()
	w.mustContain("~ img.example.com", "enabled  true → false", "min_tls  (none) → 1.3")
	if strings.Contains(w.out.String(), "old.example.com") {
		t.Errorf("additive shows what it leaves alone:\n%s", w.out.String())
	}
	w.applyOK(res)
	if got := w.bucketDomains(key); !slices.Equal(got, []string{"img.example.com disabled 1.3", "old.example.com 1.0"}) {
		t.Errorf("custom domains: %v", got)
	}
	w.planIsEmpty()

	w.r2Manifest(bucketDomainsDoc("reconcile: { custom_domains: authoritative }\n", "  custom_domains:\n    - domain: img.example.com\n"))
	w.out.Reset()
	res = w.plan()
	w.mustContain("- old.example.com", "not in manifests; reconcile: authoritative", "implied: - CNAME old.example.com public.r2.dev (read-only), deleted by the API")
	w.applyOK(res)
	if got := w.bucketDomains(key); !slices.Equal(got, []string{"img.example.com disabled 1.3"}) {
		t.Errorf("custom domains: %v", got)
	}
	for _, r := range fake.Records(z) {
		if r.Name == "old.example.com" {
			t.Errorf("the record is left: %+v", r)
		}
	}
	w.planIsEmpty()
}

// TestR2CustomDomainPlanErrors checks what cf-infra refuses to attach.
func TestR2CustomDomainPlanErrors(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	other := fake.AddR2Bucket(account, "default", "other", "ENAM")
	fake.AddR2CustomDomain(account, other, z, "taken.example.com", true, "")
	euBucket := fake.AddR2Bucket(account, "eu", "archive", "EEUR")
	fake.AddR2CustomDomain(account, euBucket, z, "eu.example.com", true, "")
	fake.AddRecord(z, cffake.Record{Type: "AAAA", Name: "v6.example.com", Content: "2001:db8::1", TTL: 1})
	_ = key
	for _, tc := range []struct{ spec, zone, want string }{
		{"    - domain: taken.example.com\n", "", "custom domain taken.example.com cannot be attached: the hostname has the custom domain of R2 bucket other"},
		{"    - domain: eu.example.com\n", "", "custom domain eu.example.com cannot be attached: the hostname has the custom domain of R2 bucket archive in jurisdiction eu"},
		{"    - domain: v6.example.com\n", "", "custom domain v6.example.com cannot be attached: the hostname has an AAAA record"},
		{"    - domain: img.example.net\n", "", "no zone of the account that the token can see holds custom domain img.example.net"},
		{"    - domain: img.example.com\n", "  records:\n    - { name: img, type: CNAME, content: example.net }\n", "the hostname has a CNAME record written at"},
	} {
		w.r2Manifest(bucketDomainsDoc("", "  custom_domains:\n"+tc.spec))
		if tc.zone != "" {
			w.manifest(header("spec:\n") + tc.zone)
		} else {
			w.manifest(header("spec: {}\n"))
		}
		w.planFails(tc.want)
	}
	// A custom domain the bucket has is still an error when a Zone
	// manifest writes a record of it.
	fake.AddR2CustomDomain(account, key, z, "img.example.com", true, "")
	w.r2Manifest(bucketDomainsDoc("", "  custom_domains:\n    - domain: img.example.com\n"))
	w.manifest(header("spec:\n") + "  records:\n    - { name: img, type: A, content: 192.0.2.1 }\n")
	w.planFails("custom domain img.example.com is also written as an A record")
}

// TestR2CustomDomainChangedAfterPlan checks that apply sends nothing when
// the bucket's custom domains, or the hostname's records, change after
// plan.
func TestR2CustomDomainChangedAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	w.r2Manifest(bucketDomainsDoc("", "  custom_domains:\n    - domain: img.example.com\n"))
	res := w.plan()
	fake.AddR2CustomDomain(account, key, z, "other.example.com", true, "")
	if _, err := w.engine().Apply(t.Context(), res); err == nil {
		t.Fatalf("apply succeeded:\n%s", w.out.String())
	}
	w.mustContain("its custom domains changed after plan; nothing was sent")

	w.out.Reset()
	res = w.plan()
	fake.AddRecord(z, cffake.Record{Type: "A", Name: "img.example.com", Content: "192.0.2.1", TTL: 1})
	if _, err := w.engine().Apply(t.Context(), res); err == nil {
		t.Fatalf("apply succeeded:\n%s", w.out.String())
	}
	w.mustContain("custom domain img.example.com: the hostname has an A record, made after plan; the custom domains were not sent")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestR2CustomDomainAfterAccess checks that a bucket's custom domain waits
// for the Access application protecting it, and that r2.dev on a new
// bucket is warned about against an application in the manifests.
func TestR2CustomDomainAfterAccess(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.fakeZone()
	w.accessManifest(appDoc("images", "  domain: img.example.com\n  session_duration: 24h\n"))
	w.r2Manifest(bucketDomainsDoc("", "  managed_domain: { enabled: true }\n  custom_domains:\n    - domain: img.example.com\n"))
	res := w.plan()
	w.mustContain("r2.dev is enabled, and the custom domain img.example.com is protected by the Access application images")
	fake.AccessHook = func(method, path string) (int, int, bool) { return 500, 10000, false }
	if _, err := w.engine().Apply(t.Context(), res); err == nil {
		t.Fatalf("apply succeeded")
	}
	w.mustContain("R2Bucket acme/default/images  not run: AccessApplication images")
	if keys := fake.R2BucketKeys(account); len(keys) != 0 {
		t.Errorf("buckets: %v", keys)
	}
}

// TestR2CustomDomainDocument checks the entries of a custom domain and
// their statuses after apply.
func TestR2CustomDomainDocument(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	fake.AddR2CustomDomain(account, key, z, "old.example.com", true, "")
	w.r2Manifest(bucketDomainsDoc("reconcile: { custom_domains: authoritative }\n", "  custom_domains:\n    - domain: img.example.com\n"))
	res := w.plan()
	d := w.engine().PlanDocument(res)
	var got []string
	for _, c := range d.Changes {
		got = append(got, c.Resource+" "+c.Action+" "+c.Name)
	}
	want := []string{"r2_custom_domain delete old.example.com", "r2_custom_domain create img.example.com"}
	if !slices.Equal(got, want) || d.Summary.Update != 1 {
		t.Errorf("changes: %v, summary %+v", got, d.Summary)
	}
	results := w.applyOK(res)
	ad := w.engine().ApplyDocument(res, results)
	if *ad.Summary.Applied != 1 || ad.Changes[0].Status != "applied" || ad.Changes[1].Status != "applied" {
		t.Errorf("apply document: %+v %+v", ad.Summary, ad.Changes)
	}
}

// TestR2CustomDomainImportThenPlanIsEmpty checks that import writes a
// bucket's custom domains so that plan right after shows nothing.
func TestR2CustomDomainImportThenPlanIsEmpty(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	key := fake.AddR2Bucket(account, "default", "images", "ENAM")
	fake.AddR2CustomDomain(account, key, z, "img.example.com", false, "1.2")
	fake.AddR2CustomDomain(account, key, z, "cdn.example.com", true, "")
	w.importAll()
	got := w.file("r2.yaml")
	for _, want := range []string{"custom_domains:\n    - domain: img.example.com\n      enabled: false\n      min_tls: \"1.2\"\n    - domain: cdn.example.com\n      enabled: true\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("r2.yaml does not hold %q:\n%s", want, got)
		}
	}
	w.out.Reset()
	res := w.plan()
	if len(res.Changed()) > 0 || len(res.Failed()) > 0 {
		t.Fatalf("the plan after import is not empty:\n%s", w.out.String())
	}
}
