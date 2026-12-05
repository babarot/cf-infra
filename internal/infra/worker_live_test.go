//go:build live

package infra

// TestLiveWorker runs plan and apply for a Worker against a real account
// and zone:
//
//	CFINFRA_LIVE_WORKER_ZONE=cf-infra-test.example CFINFRA_LIVE_WORKER_TOKEN_FILE=/path/to/token \
//	  go test -tags live -run TestLiveWorker ./internal/infra
//
// It writes to the account and the zone, so it runs only when asked for
// each time. The token needs Workers Scripts Write and Account Settings
// Read on the account, and Workers Routes Write, Zone Read and DNS Read on
// the zone. It creates a Worker, cf-infra-live-<random>, without code;
// uploads a one-line script onto it, standing in for the application's
// deploy; adds a route and a custom domain under cf-infra-live-<random>
// hostnames of the zone; deletes them with authoritative collections; and
// at the end deletes the test's custom domains, routes and Worker, found
// by their names.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/worker"
	"github.com/babarot/cf-infra/internal/write"
)

func TestLiveWorker(t *testing.T) {
	zoneName, tokenFile := os.Getenv("CFINFRA_LIVE_WORKER_ZONE"), os.Getenv("CFINFRA_LIVE_WORKER_TOKEN_FILE")
	if zoneName == "" || tokenFile == "" {
		t.Skip("CFINFRA_LIVE_WORKER_ZONE and CFINFRA_LIVE_WORKER_TOKEN_FILE are not set")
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
	routeHost, domainHost := name+"-r."+zone.Name, name+"-d."+zone.Name
	t.Cleanup(func() {
		if domains, err := worker.Domains(ctx, c, acc); err == nil {
			for _, d := range domains {
				if d.Service == name && strings.HasPrefix(d.Hostname, name) {
					if _, err := c.Write(ctx, http.MethodDelete, "accounts/"+acc+"/workers/domains/"+d.ID, nil, cf.Idempotent); err != nil {
						t.Errorf("cleanup custom domain %s: %v", d.Hostname, err)
					}
				}
			}
		} else {
			t.Errorf("cleanup: custom domains cannot be read: %v", err)
		}
		if routes, err := worker.ZoneRoutes(ctx, c, zone.ID); err == nil {
			for _, r := range routes {
				if strings.HasPrefix(r.Pattern, name) {
					if _, err := c.Write(ctx, http.MethodDelete, "zones/"+zone.ID+"/workers/routes/"+r.ID, nil, cf.Idempotent); err != nil {
						t.Errorf("cleanup route %s: %v", r.Pattern, err)
					}
				}
			}
		} else {
			t.Errorf("cleanup: routes cannot be read: %v", err)
		}
		if w, err := worker.Lookup(ctx, c, acc, name); err != nil {
			t.Errorf("cleanup %s: %v", name, err)
		} else if w != nil {
			if _, err := c.Write(ctx, http.MethodDelete, "accounts/"+acc+"/workers/scripts/"+name+"?force=true", nil, cf.Idempotent); err != nil {
				t.Errorf("cleanup %s: %v", name, err)
			}
		}
	})

	ui.Disable()
	dir := t.TempDir()
	var out strings.Builder
	engine := func() *Engine { return &Engine{Client: newClient(), Printer: ui.New(&out, &out)} }
	doc := func(extra, spec string) string {
		return "apiVersion: cf-infra/v1alpha1\nkind: Worker\nmetadata: { name: " + name + " }\n" + extra + "spec:\n" + spec
	}
	plan := func(label, manifests string) *PlanResult {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "workers.yaml"), []byte(manifests), 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		res, err := engine().Plan(ctx, []string{dir})
		if err != nil {
			t.Fatalf("%s: plan: %v\n%s", label, err, out.String())
		}
		t.Logf("%s: plan\n%s", label, out.String())
		return res
	}
	step := func(label, manifests string, wantChanged int) *PlanResult {
		t.Helper()
		res := plan(label, manifests)
		if len(res.Changed()) != wantChanged || len(res.Failed()) > 0 {
			t.Fatalf("%s: want %d changed targets:\n%s", label, wantChanged, out.String())
		}
		return res
	}
	apply := func(label string, res *PlanResult) {
		t.Helper()
		out.Reset()
		if _, err := engine().Apply(ctx, res); err != nil {
			t.Fatalf("%s: apply: %v\n%s", label, err, out.String())
		}
	}

	// A new Worker: the creation alone, its route and custom domain
	// waiting; then a plan error until code is deployed.
	m := doc("", "  routes:\n    - pattern: "+routeHost+"/*\n  custom_domains:\n    - hostname: "+domainHost+"\n")
	apply("create", step("create", m, 1))
	if res := plan("before deploy", m); len(res.Failed()) != 1 || !strings.Contains(out.String(), "never been deployed") {
		t.Fatalf("before deploy: want a plan error:\n%s", out.String())
	}

	deploy(t, token, acc, name)
	apply("routes", step("routes", m, 1))
	step("after routes", m, 0)

	// A route added after plan stops apply without a write.
	m2 := doc("", "  routes:\n    - pattern: "+routeHost+"/*\n    - pattern: "+routeHost+"/x/*\n  custom_domains:\n    - hostname: "+domainHost+"\n")
	res := step("changed after plan", m2, 1)
	created, err := c.Write(ctx, http.MethodPost, "zones/"+zone.ID+"/workers/routes", map[string]any{"pattern": routeHost + "/y/*", "script": name}, cf.NonIdempotent)
	if err != nil {
		t.Fatal(err)
	}
	// The keys of the route creation's response, which apply verifies.
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(created, &keys)
	t.Logf("route creation response keys: %v", slices.Sorted(maps.Keys(keys)))
	out.Reset()
	results, err := engine().Apply(ctx, res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(out.String(), "changed after plan") {
		t.Fatalf("want the Worker failed without a write: %v\n%s", err, out.String())
	}

	// Authoritative collections delete what the manifest does not write,
	// the route added above included.
	m = doc("reconcile: { routes: authoritative, custom_domains: authoritative }\n", "  routes: []\n  custom_domains: []\n")
	apply("delete", step("delete", m, 1))
	step("after delete", m, 0)
}

// deploy uploads a one-line module onto the Worker through the scripts
// API, as the application's tool would, without touching its triggers.
func deploy(t *testing.T, token, accountID, name string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	meta, _ := json.Marshal(map[string]any{"main_module": "index.js", "compatibility_date": "2026-11-01"})
	if err := mw.WriteField("metadata", string(meta)); err != nil {
		t.Fatal(err)
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="index.js"; filename="index.js"`)
	h.Set("Content-Type", "application/javascript+module")
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, `export default { fetch() { return new Response("ok"); } };`); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPut, "https://api.cloudflare.com/client/v4/accounts/"+accountID+"/workers/scripts/"+name, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("deploy: %s", fmt.Sprint(resp.StatusCode, " ", len(b), " bytes"))
	}
}
