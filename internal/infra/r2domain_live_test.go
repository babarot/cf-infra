//go:build live

package infra

// TestLiveR2CustomDomain runs plan and apply for a bucket's custom domain
// against a real account and zone:
//
//	CFINFRA_LIVE_R2_ZONE=cf-infra-test.example CFINFRA_LIVE_R2_DOMAIN_TOKEN_FILE=/path/to/token \
//	  go test -tags live -run TestLiveR2CustomDomain ./internal/infra
//
// It writes to the account and the zone, so it runs only when asked for
// each time. The token needs Workers R2 Storage Write and Account Settings
// Read on the account, and Zone Read and DNS Read on the zone. With
// CFINFRA_LIVE_R2_READ_TOKEN_FILE, a token with Workers R2 Storage Read
// in place of Write also plans the bucket once, to check plan reads custom
// domains with the read permission. It creates
// an empty bucket cf-infra-live-<random> in eu with a custom domain under a
// cf-infra-live-<random> hostname of the zone, and, outside cf-infra, an
// empty bucket of the same name in default, to check the domain goes to
// the eu bucket. It changes the domain, detaches it with an authoritative
// collection, and at the end deletes the test's custom domains and
// buckets. No object is written.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/ui"
)

func TestLiveR2CustomDomain(t *testing.T) {
	zoneName, tokenFile := os.Getenv("CFINFRA_LIVE_R2_ZONE"), os.Getenv("CFINFRA_LIVE_R2_DOMAIN_TOKEN_FILE")
	if zoneName == "" || tokenFile == "" {
		t.Skip("CFINFRA_LIVE_R2_ZONE and CFINFRA_LIVE_R2_DOMAIN_TOKEN_FILE are not set")
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(raw))
	newClient := func() *cf.Client { return cf.New(cf.Options{Token: token, MaxRetries: -1}) }
	c := newClient()
	ctx := context.Background()
	zones, err := resolve.Zones(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	zone, err := resolve.FindZone(zones, zoneName, "")
	if err != nil {
		t.Fatal(err)
	}
	acc := zone.AccountID
	rnd := make([]byte, 3)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	name := liveHostPrefix + hex.EncodeToString(rnd)
	host := name + "." + zone.Name
	base := "accounts/" + acc + "/r2/buckets/"
	eu := cf.WithHeader("cf-r2-jurisdiction", r2.EU)
	t.Cleanup(func() {
		for _, b := range []struct {
			j    string
			opts []cf.Option
		}{{r2.EU, []cf.Option{eu}}, {r2.Default, nil}} {
			found, err := r2.Lookup(ctx, c, acc, b.j, name)
			if err != nil {
				t.Errorf("cleanup %s %s: %v", b.j, name, err)
				continue
			}
			if found == nil {
				continue
			}
			if domains, err := r2.FetchCustomDomains(ctx, c, acc, b.j, name); err == nil {
				for _, d := range domains {
					if _, err := c.Write(ctx, http.MethodDelete, base+name+"/domains/custom/"+d.Domain, nil, cf.Idempotent, b.opts...); err != nil {
						t.Errorf("cleanup custom domain %s: %v", d.Domain, err)
					}
				}
			} else {
				t.Errorf("cleanup: custom domains of %s %s cannot be read: %v", b.j, name, err)
			}
			if _, err := c.Write(ctx, http.MethodDelete, base+name, nil, cf.Idempotent, b.opts...); err != nil {
				t.Errorf("cleanup %s %s: %v", b.j, name, err)
			}
		}
	})

	ui.Disable()
	dir := t.TempDir()
	var out strings.Builder
	engine := func() *Engine { return &Engine{Client: newClient(), Printer: ui.New(&out, &out)} }
	doc := func(reconcile, spec string) string {
		return "apiVersion: cf-infra/v1alpha1\nkind: R2Bucket\nmetadata: { name: " + name + ", jurisdiction: eu }\n" + reconcile + "spec:\n" + spec
	}
	step := func(label, manifests string, wantChanged int) *PlanResult {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "r2.yaml"), []byte(manifests), 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		res, err := engine().Plan(ctx, []string{dir})
		if err != nil {
			t.Fatalf("%s: plan: %v\n%s", label, err, out.String())
		}
		if len(res.Changed()) != wantChanged || len(res.Failed()) > 0 {
			t.Fatalf("%s: want %d changed targets:\n%s", label, wantChanged, out.String())
		}
		t.Logf("%s: plan\n%s", label, out.String())
		return res
	}
	apply := func(label string, res *PlanResult) {
		t.Helper()
		out.Reset()
		if _, err := engine().Apply(ctx, res); err != nil {
			t.Fatalf("%s: apply: %v\n%s", label, err, out.String())
		}
	}
	// domains returns the custom domains of the bucket of the name in a
	// jurisdiction, as "domain enabled min_tls".
	domains := func(j string) []string {
		t.Helper()
		list, err := r2.FetchCustomDomains(ctx, c, acc, j, name)
		if err != nil {
			t.Fatalf("custom domains of %s: %v", j, err)
		}
		var out []string
		for _, d := range list {
			out = append(out, strings.TrimSpace(d.Domain+" "+map[bool]string{true: "enabled", false: "disabled"}[d.Enabled]+" "+d.MinTLS))
		}
		return out
	}

	// The eu bucket gets the domain with its creation.
	m := doc("", "  custom_domains:\n    - domain: "+host+"\n      min_tls: \"1.2\"\n")
	res := step("create", m, 1)
	// A bucket of the same name in default, made outside cf-infra after
	// plan, which a missing jurisdiction header would attach the domain to.
	if _, err := c.Write(ctx, http.MethodPost, "accounts/"+acc+"/r2/buckets", map[string]any{"name": name}, cf.NonIdempotent); err != nil {
		t.Fatal(err)
	}
	apply("create", res)
	if got := domains(r2.EU); !slices.Equal(got, []string{host + " enabled 1.2"}) {
		t.Fatalf("eu custom domains: %v", got)
	}
	if got := domains(r2.Default); len(got) != 0 {
		t.Fatalf("default custom domains: %v", got)
	}
	records, err := dns.Fetch(ctx, c, zone.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(records, func(r dns.Record) bool {
		return r.Name == host && r.Type == "CNAME" && r.ReadOnly && r.R2Bucket == "eu_"+name
	}) {
		for _, r := range records {
			if r.Name == host {
				t.Logf("record of %s: type %s, read-only %v, r2_bucket %q (the bucket is %q)", host, r.Type, r.ReadOnly, r.R2Bucket, name)
			}
		}
		t.Fatalf("the API's CNAME of %s is missing", host)
	}
	step("after create", m, 0)
	// A token with Workers R2 Storage Read only, when given, plans the same
	// manifest: plan reads the custom domains with the read permission.
	if f := os.Getenv("CFINFRA_LIVE_R2_READ_TOKEN_FILE"); f != "" {
		rawRead, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		readEngine := &Engine{Client: cf.New(cf.Options{Token: strings.TrimSpace(string(rawRead)), MaxRetries: -1}), Printer: ui.New(&out, &out)}
		out.Reset()
		res, err := readEngine.Plan(ctx, []string{dir})
		if err != nil || len(res.Changed()) != 0 || len(res.Failed()) != 0 {
			t.Fatalf("plan with the read token: %v\n%s", err, out.String())
		}
		t.Logf("plan with the read token\n%s", out.String())
	}

	m = doc("", "  custom_domains:\n    - domain: "+host+"\n      enabled: false\n      min_tls: \"1.3\"\n")
	apply("update", step("update", m, 1))
	if got := domains(r2.EU); !slices.Equal(got, []string{host + " disabled 1.3"}) {
		t.Fatalf("eu custom domains: %v", got)
	}
	step("after update", m, 0)

	m = doc("reconcile: { custom_domains: authoritative }\n", "  custom_domains: []\n")
	apply("detach", step("detach", m, 1))
	if got := domains(r2.EU); len(got) != 0 {
		t.Fatalf("eu custom domains: %v", got)
	}
	step("after detach", m, 0)
}
