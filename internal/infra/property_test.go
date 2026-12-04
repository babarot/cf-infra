package infra

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/write"
)

// zoneName is the zone the cases are written for. Against the real API it
// is replaced by the test zone's name (see live_test.go).
const zoneName = "example.com"

type world struct {
	t   *testing.T
	b   backend
	dir string
	out bytes.Buffer
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ui.Disable()
	return &world{t: t, b: newBackend(t), dir: t.TempDir()}
}

// fake returns the fake API, and skips the test against the real API.
func (w *world) fake() *cffake.Fake {
	f, ok := w.b.(*fakeBackend)
	if !ok {
		w.t.Skip("needs the fake API")
	}
	return f.fake
}

// sub writes s for the zone the test runs against.
func (w *world) sub(s string) string { return strings.ReplaceAll(s, zoneName, w.b.zoneName()) }

func (w *world) engine() *Engine {
	return &Engine{Client: w.b.client(), Printer: ui.New(&w.out, &w.out)}
}

func (w *world) addRecord(r cffake.Record) {
	w.t.Helper()
	if r.Meta.ReadOnly {
		w.fake() // read-only records cannot be made through the API
	}
	r.Name = w.sub(r.Name)
	w.b.addRecord(w.t, r)
}

func (w *world) manifest(body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, "zone.yaml"), []byte(w.sub(body)), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) plan() *PlanResult {
	w.t.Helper()
	res, err := w.engine().Plan(context.Background(), []string{w.dir})
	if err != nil {
		w.t.Fatalf("plan: %v\n%s", err, w.out.String())
	}
	return res
}

// state is the zone's records in the fields cf-infra manages.
func (w *world) state() []string {
	var out []string
	for _, r := range w.b.records(w.t) {
		c := ""
		if r.Comment != nil {
			c = *r.Comment
		}
		p := 0
		if r.Priority != nil {
			p = *r.Priority
		}
		out = append(out, fmt.Sprintf("%s %s %q ttl=%d proxied=%v comment=%q prio=%d ro=%v", r.Type, r.Name, r.Content, r.TTL, r.Proxied, c, p, r.Meta.ReadOnly))
	}
	sort.Strings(out)
	return out
}

func predictedState(p *dns.Plan) []string {
	var out []string
	for _, r := range p.Predicted {
		out = append(out, fmt.Sprintf("%s %s %q ttl=%d proxied=%v comment=%q prio=%d ro=%v", r.Type, r.Name, r.Content, r.TTL, r.Proxied, r.Comment, r.Priority, r.ReadOnly))
	}
	sort.Strings(out)
	return out
}

func header(extra string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: Zone\nmetadata:\n  name: " + zoneName + "\n" + extra
}

// TestApplyProperties checks, for each case, the three properties of
// ADR-001 against the fake: the plan after apply shows no changes, apply
// changed the fake's state to exactly what the plan predicted, and every
// planned write succeeded.
func TestApplyProperties(t *testing.T) {
	type rec = cffake.Record
	cases := []struct {
		name     string
		remote   []rec
		tunnels  []string
		manifest string
		// want lists lines the plan body must contain.
		want []string
	}{
		{
			name: "create in an empty zone, with values the API normalizes",
			manifest: header(`spec:
  records:
    - { name: "@", type: A, content: 192.0.2.1 }
    - { name: v6, type: AAAA, content: "2001:0db8:0000:0000:0000:0000:0000:0001" }
    - { name: WWW, type: CNAME, content: Origin.Example.NET. }
    - { name: "@", type: TXT, content: "v=spf1 -all" }
    - { name: "@", type: MX, content: mail.example.net, priority: 10 }
`),
			want: []string{"+ A @", "+ 2001:db8::1", "+ origin.example.net", `+ "v=spf1 -all"`, "priority 10"},
		},
		{
			name: "a TXT value changes in place and the other values stay",
			remote: []rec{
				{Type: "TXT", Name: zoneName, Content: "v=spf1 include:_spf.example.net ~all"},
				{Type: "TXT", Name: zoneName, Content: "old-verification=4f2a9c"},
				{Type: "TXT", Name: zoneName, Content: "site-verification=k3j9", Comment: new("kept")},
			},
			manifest: header(`spec:
  records:
    - { name: "@", type: TXT, content: "v=spf1 include:_spf.example.net include:mail.example.org ~all" }
    - { name: "@", type: TXT, content: "site-verification=k3j9" }
`),
			want: []string{"~ TXT @", `- "old-verification=4f2a9c"`},
		},
		{
			name: "several values left on each side are deleted and created",
			remote: []rec{
				{Type: "A", Name: "www." + zoneName, Content: "192.0.2.10"},
				{Type: "A", Name: "www." + zoneName, Content: "192.0.2.11"},
				{Type: "A", Name: "www." + zoneName, Content: "192.0.2.13"},
			},
			manifest: header(`spec:
  records:
    - { name: www, type: A, content: 192.0.2.11 }
    - { name: www, type: A, content: 192.0.2.12 }
    - { name: www, type: A, content: 192.0.2.14 }
`),
			want: []string{"- 192.0.2.10", "- 192.0.2.13", "+ 192.0.2.12", "+ 192.0.2.14"},
		},
		{
			name:   "turning the proxy on shows the TTL change the API makes",
			remote: []rec{{Type: "CNAME", Name: "app." + zoneName, Content: "origin.example.net", TTL: 300}},
			manifest: header(`spec:
  records:
    - { name: app, type: CNAME, content: origin.example.net, proxied: true }
`),
			want: []string{"proxied false → true", "↳ ttl  300 → auto"},
		},
		{
			name: "authoritative deletes unwritten sets but not ignored or read-only records",
			remote: []rec{
				{Type: "A", Name: zoneName, Content: "198.51.100.1"},
				{Type: "TXT", Name: "legacy." + zoneName, Content: "v=1"},
				{Type: "TXT", Name: "_acme-challenge." + zoneName, Content: "token"},
				{Type: "AAAA", Name: "worker." + zoneName, Content: "100::", Meta: cffake.Meta{ReadOnly: true}},
				{Type: "CAA", Name: zoneName, Content: `0 issue "letsencrypt.org"`},
			},
			manifest: header(`reconcile:
  records: authoritative
ignore:
  records:
    - { name: _acme-challenge, type: TXT }
spec:
  records:
    - { name: "@", type: A, content: 198.51.100.1 }
`),
			want: []string{"- TXT legacy  not in manifests", "1 record left alone by ignore", "1 read-only record is not compared", "1 record of types cf-infra does not manage is not compared"},
		},
		{
			name: "additive leaves unwritten sets alone",
			remote: []rec{
				{Type: "MX", Name: zoneName, Content: "mx.example.net", Priority: new(10)},
			},
			manifest: header(`spec:
  records:
    - { name: "@", type: A, content: 192.0.2.1 }
`),
			want: []string{"+ A @"},
		},
		{
			name:   "a CNAME becomes an A in one batch when the zone is authoritative",
			remote: []rec{{Type: "CNAME", Name: "swap." + zoneName, Content: "origin.example.net"}},
			manifest: header(`reconcile:
  records: authoritative
spec:
  records:
    - { name: swap, type: A, content: 192.0.2.40 }
`),
			want: []string{"- CNAME swap", "+ A swap"},
		},
		{
			name:    "a CNAME names a tunnel",
			tunnels: []string{"home"},
			manifest: header(`spec:
  records:
    - { name: grafana, type: CNAME, tunnel: home, proxied: true }
`),
			want: []string{"+ tunnel home ("},
		},
		{
			name: "a written comment changes and an unwritten one stays",
			remote: []rec{
				{Type: "A", Name: "a." + zoneName, Content: "192.0.2.1", Comment: new("old")},
				{Type: "A", Name: "b." + zoneName, Content: "192.0.2.2", Comment: new("not managed")},
			},
			manifest: header(`spec:
  records:
    - { name: a, type: A, content: 192.0.2.1, comment: new }
    - { name: b, type: A, content: 192.0.2.3 }
`),
			want: []string{`comment "old" → "new"`, "~ 192.0.2.2 → 192.0.2.3"},
		},
		{
			name: "two MX records with one host are not swapped",
			remote: []rec{
				{Type: "MX", Name: zoneName, Content: "mx.example.net", Priority: new(20)},
				{Type: "MX", Name: zoneName, Content: "mx.example.net", Priority: new(10)},
				{Type: "MX", Name: zoneName, Content: "old.example.net", Priority: new(30)},
			},
			manifest: header(`spec:
  records:
    - { name: "@", type: MX, content: mx.example.net, priority: 10 }
    - { name: "@", type: MX, content: mx.example.net, priority: 20 }
`),
			want: []string{"- old.example.net"},
		},
		{
			name:   "an MX priority changes",
			remote: []rec{{Type: "MX", Name: zoneName, Content: "mx.example.net", Priority: new(10)}},
			manifest: header(`spec:
  records:
    - { name: example.com., type: MX, content: mx.example.net, priority: 20 }
`),
			want: []string{"priority 10 → 20"},
		},
		{
			name:   "an RFC warning shows under the set it is about",
			remote: []rec{{Type: "CNAME", Name: "app." + zoneName, Content: "origin.example.net"}},
			manifest: header(`spec:
  records:
    - { name: app, type: TXT, content: owner=team-a }
`),
			want: []string{"⚠ app.example.com has a CNAME and a TXT record"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			for _, name := range tc.tunnels {
				w.fake() // skips the case against the real API
				fb, _ := w.b.(*fakeBackend)
				fb.fake.AddTunnel(fb.zone.AccountID, name)
			}
			for _, r := range tc.remote {
				w.addRecord(r)
			}
			w.manifest(tc.manifest)

			res := w.plan()
			if f := res.Failed(); len(f) > 0 {
				t.Fatalf("plan left out %s: %v\n%s", f[0].Label(), f[0].Err, w.out.String())
			}
			if len(res.Changed()) != 1 {
				t.Fatalf("want one changed target, got %d\n%s", len(res.Changed()), w.out.String())
			}
			body := w.out.String()
			for _, s := range tc.want {
				if s = w.sub(s); !strings.Contains(body, s) {
					t.Errorf("plan does not show %q:\n%s", s, body)
				}
			}
			predicted := predictedState(res.Changed()[0].DNS)

			results, err := w.engine().Apply(context.Background(), res)
			// Property 3: every planned write succeeds.
			if err != nil {
				t.Fatalf("apply: %v\n%s", err, w.out.String())
			}
			for _, r := range results {
				if op, stopped := r.Stopped(); stopped {
					t.Fatalf("%s: %s %s %v %v", r.Target.Label(), op.Name, op.Outcome.Result, op.Outcome.Err, op.Outcome.Mismatches)
				}
			}
			// Property 2: the fake's state is what the plan predicted.
			if got := w.state(); strings.Join(got, "\n") != strings.Join(predicted, "\n") {
				t.Errorf("state after apply differs from the prediction\n--- got\n%s\n--- predicted\n%s", strings.Join(got, "\n"), strings.Join(predicted, "\n"))
			}
			// Property 1: the plan after apply shows no changes.
			w.out.Reset()
			again := w.plan()
			if len(again.Changed()) > 0 || len(again.Failed()) > 0 {
				t.Errorf("plan after apply is not empty:\n%s", w.out.String())
			}
		})
	}
}

// TestPlanErrors checks that what Cloudflare would reject, or what would
// not converge, leaves the zone out of the plan with a reason, and that no
// write is sent.
func TestPlanErrors(t *testing.T) {
	type rec = cffake.Record
	cases := []struct {
		name     string
		remote   []rec
		manifest string
		want     string
	}{
		{
			name:   "a TTL on a record that stays proxied",
			remote: []rec{{Type: "A", Name: "p." + zoneName, Content: "192.0.2.1", Proxied: true}},
			manifest: header(`spec:
  records:
    - { name: p, type: A, content: 192.0.2.1, ttl: 300 }
`),
			want: "would be stored as automatic",
		},
		{
			name:   "a CNAME beside a read-only record the manifest does not write",
			remote: []rec{{Type: "AAAA", Name: "api." + zoneName, Content: "100::", Meta: cffake.Meta{ReadOnly: true}}},
			manifest: header(`spec:
  records:
    - { name: api, type: CNAME, content: origin.example.net }
`),
			want: "has a CNAME and an AAAA record",
		},
		{
			name:   "a CNAME beside an unwritten A in an additive zone",
			remote: []rec{{Type: "CNAME", Name: "swap." + zoneName, Content: "origin.example.net"}},
			manifest: header(`spec:
  records:
    - { name: swap, type: A, content: 192.0.2.40 }
`),
			want: "has a CNAME and an A record",
		},
		{
			name: "more changes than one batch takes",
			manifest: func() string {
				var b strings.Builder
				b.WriteString(header("spec:\n  records:\n"))
				for i := range dns.MaxBatch + 1 {
					fmt.Fprintf(&b, "    - { name: h%d, type: A, content: 192.0.2.1 }\n", i)
				}
				return b.String()
			}(),
			want: "one DNS batch takes at most 200",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			for _, r := range tc.remote {
				w.addRecord(r)
			}
			w.manifest(tc.manifest)
			before := w.state()
			res := w.plan()
			f := res.Failed()
			if len(f) != 1 || !strings.Contains(f[0].Err.Error(), tc.want) {
				t.Fatalf("want the zone left out with %q, got %v\n%s", tc.want, f, w.out.String())
			}
			if len(res.Changed()) != 0 {
				t.Errorf("a target left out still has changes")
			}
			if _, err := w.engine().Apply(context.Background(), res); err == nil {
				t.Errorf("apply of a plan with errors should fail")
			}
			if after := w.state(); strings.Join(after, "\n") != strings.Join(before, "\n") {
				t.Errorf("the zone changed:\n%s", strings.Join(after, "\n"))
			}
		})
	}
}

// TestApplyUnknownOutcome checks that a batch whose response is lost is
// reported as unknown, not failed, and that the next plan reads what
// happened.
func TestApplyUnknownOutcome(t *testing.T) {
	w := newWorld(t)
	w.manifest(header(`spec:
  records:
    - { name: "@", type: A, content: 192.0.2.1 }
`))
	fake := w.fake()
	res := w.plan()
	fake.BatchHook = func() (int, int, bool) { return 502, 0, true }
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || len(results) != 1 || stoppedWith(results[0]) != write.Unknown {
		t.Fatalf("want an unknown outcome, got %v %+v", err, results)
	}
	fake.BatchHook = nil
	w.out.Reset()
	if again := w.plan(); len(again.Changed()) > 0 {
		t.Errorf("the batch was applied, the next plan should be empty:\n%s", w.out.String())
	}
}

// TestApplyRejectedBatch checks that a batch the API rejects is reported as
// failed and changes nothing.
func TestApplyRejectedBatch(t *testing.T) {
	w := newWorld(t)
	w.manifest(header(`spec:
  records:
    - { name: "@", type: A, content: 192.0.2.1 }
`))
	fake := w.fake()
	res := w.plan()
	fake.BatchHook = func() (int, int, bool) { return 400, 81058, false }
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || stoppedWith(results[0]) != write.Failed {
		t.Fatalf("want a failed outcome, got %v %+v", err, results)
	}
	if len(w.state()) != 0 {
		t.Errorf("a rejected batch changed the zone")
	}
}

// TestOneZoneInTwoDocuments checks that a zone written by two documents,
// one naming the account and one not, is left out of the plan.
func TestOneZoneInTwoDocuments(t *testing.T) {
	w := newWorld(t)
	w.fake()
	w.manifest(header("spec:\n  records:\n    - { name: a, type: A, content: 192.0.2.1 }\n---\n" +
		strings.Replace(header("spec:\n  records:\n    - { name: b, type: A, content: 192.0.2.2 }\n"), "metadata:\n", "metadata:\n  account: acme\n", 1)))
	res := w.plan()
	if len(res.Failed()) != 2 || len(res.Changed()) != 0 || !strings.Contains(res.Failed()[0].Err.Error(), "also written at") {
		t.Fatalf("want both documents left out\n%s", w.out.String())
	}
}

// TestZoneWithoutRecords checks that a zone that does not write
// spec.records leaves its records alone and does not read them.
func TestZoneWithoutRecords(t *testing.T) {
	w := newWorld(t)
	w.addRecord(cffake.Record{Type: "A", Name: zoneName, Content: "192.0.2.1"})
	w.manifest(header(""))
	res := w.plan()
	if len(res.Changed()) != 0 || len(res.Failed()) != 0 {
		t.Fatalf("want no changes\n%s", w.out.String())
	}
}

// TestMXWithOneHostIsUpToDate checks that two MX records with one host
// and different priorities, listed in the other order, need no change.
func TestMXWithOneHostIsUpToDate(t *testing.T) {
	w := newWorld(t)
	w.addRecord(cffake.Record{Type: "MX", Name: zoneName, Content: "mx.example.net", Priority: new(20)})
	w.addRecord(cffake.Record{Type: "MX", Name: zoneName, Content: "mx.example.net", Priority: new(10)})
	w.manifest(header(`spec:
  records:
    - { name: "@", type: MX, content: mx.example.net, priority: 10 }
    - { name: "@", type: MX, content: mx.example.net, priority: 20 }
`))
	if res := w.plan(); len(res.Changed()) != 0 || len(res.Failed()) != 0 {
		t.Fatalf("want no changes\n%s", w.out.String())
	}
}

// stoppedWith returns the result of the write that stopped r, or Succeeded.
func stoppedWith(r ApplyResult) write.Result {
	if op, ok := r.Stopped(); ok {
		return op.Outcome.Result
	}
	return write.Succeeded
}
