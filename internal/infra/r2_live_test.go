//go:build live

package infra

// TestLiveR2 runs plan and apply for R2 buckets against a real account:
//
//	CFINFRA_LIVE_R2_TOKEN_FILE=/path/to/token go test -tags live -run TestLiveR2 ./internal/infra
//
// It creates buckets in the account, so it runs only when asked for each
// time. The token needs Workers R2 Storage Write and Account Settings Read.
// It creates two empty buckets, cf-infra-live-<random> in the default
// jurisdiction and cf-infra-live-<random>-eu in eu, changes them, and
// deletes buckets of those names only at the end, including any whose
// creation had an unknown outcome. No object is written.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/write"
)

func TestLiveR2(t *testing.T) {
	tokenFile := os.Getenv("CFINFRA_LIVE_R2_TOKEN_FILE")
	if tokenFile == "" {
		t.Skip("CFINFRA_LIVE_R2_TOKEN_FILE is not set")
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(raw))
	newClient := func() *cf.Client { return cf.New(cf.Options{Token: token, MaxRetries: -1}) }
	c := newClient()
	ctx := context.Background()
	accounts, err := resolve.Accounts(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := resolve.FindAccount(accounts, "")
	if err != nil {
		t.Fatal(err)
	}
	rnd := make([]byte, 4)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	name := liveHostPrefix + hex.EncodeToString(rnd)
	euName := name + "-eu"
	base := "accounts/" + acc.ID + "/r2/buckets/"
	t.Cleanup(func() {
		for _, b := range []struct{ j, name string }{{r2.Default, name}, {r2.EU, euName}} {
			var opts []cf.Option
			if b.j != r2.Default {
				opts = append(opts, cf.WithHeader("cf-r2-jurisdiction", b.j))
			}
			found, err := r2.Lookup(ctx, c, acc.ID, b.j, b.name)
			if err != nil {
				t.Errorf("cleanup %s: %v", b.name, err)
				continue
			}
			if found == nil {
				continue
			}
			if _, err := c.Write(ctx, http.MethodDelete, base+b.name, nil, cf.Idempotent, opts...); err != nil {
				t.Errorf("cleanup %s: %v", b.name, err)
			}
		}
	})

	ui.Disable()
	dir := t.TempDir()
	var out strings.Builder
	engine := func() *Engine { return &Engine{Client: newClient(), Printer: ui.New(&out, &out)} }
	doc := func(bucket, meta, spec string) string {
		return "apiVersion: cf-infra/v1alpha1\nkind: R2Bucket\nmetadata: { name: " + bucket + meta + " }\nspec:\n" + spec + "---\n"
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
	rule := func(id, prefix, condition string) string {
		return "    - id: " + id + "\n      enabled: true\n      conditions: { prefix: " + prefix + " }\n      delete_objects_transition:\n        condition: " + condition + "\n"
	}

	// A new bucket with a hint, CORS and lifecycle rules without the
	// default rule, which the creation's lifecycle write removes after
	// checking the bucket has exactly it.
	cors := "  cors:\n    - allowed: { origins: [https://a.example.com], methods: [GET, HEAD] }\n      max_age_seconds: 60\n" +
		"    - allowed: { origins: [https://b.example.com], methods: [PUT] }\n"
	lifecycle := "  lifecycle:\n" + rule("z-tmp", "tmp/", "{ type: Age, max_age: 86400 }")
	m := doc(name, "", "  location_hint: wnam\n"+cors+lifecycle) + doc(euName, ", jurisdiction: eu", "  {}\n")
	apply("create", step("create", m, 2))
	step("after create", m, 0)

	// r2.dev on, CORS rules reordered, a dated rule added (sorted before
	// z-tmp by the API, its date returned with milliseconds).
	cors = "  cors:\n    - allowed: { origins: [https://b.example.com], methods: [PUT] }\n" +
		"    - allowed: { origins: [https://a.example.com], methods: [GET, HEAD] }\n      max_age_seconds: 60\n"
	lifecycle += rule("a-old", "old/", "{ type: Date, date: 2030-01-01T00:00:00Z }")
	m = doc(name, "", "  location_hint: wnam\n  managed_domain: { enabled: true }\n"+cors+lifecycle) + doc(euName, ", jurisdiction: eu", "  {}\n")
	apply("update", step("update", m, 1))
	step("after update", m, 0)

	// cors: [] deletes the configuration; r2.dev off.
	m = doc(name, "", "  location_hint: wnam\n  managed_domain: { enabled: false }\n  cors: []\n"+lifecycle) + doc(euName, ", jurisdiction: eu", "  {}\n")
	apply("delete cors", step("delete cors", m, 1))
	step("after delete cors", m, 0)

	// A change made after plan stops apply without a write.
	m = doc(name, "", "  lifecycle: []\n")
	res := step("changed after plan", m, 1)
	if _, err := c.Write(ctx, http.MethodPut, base+name+"/lifecycle", map[string]any{"rules": []any{
		map[string]any{"id": "added", "enabled": true, "conditions": map[string]any{}, "deleteObjectsTransition": map[string]any{"condition": map[string]any{"type": "Age", "maxAge": 86400}}},
	}}, cf.Idempotent); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	results, err := engine().Apply(ctx, res)
	if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(out.String(), "changed after plan") {
		t.Fatalf("want the bucket failed without a write: %v\n%s", err, out.String())
	}
}
