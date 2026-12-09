package infra

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
)

func (w *world) importAll() *ImportResult {
	w.t.Helper()
	w.out.Reset()
	res, err := w.engine().Import(context.Background(), w.dir, nil)
	if err != nil {
		w.t.Fatalf("import: %v\n%s", err, w.out.String())
	}
	return res
}

func (w *world) file(rel string) string {
	w.t.Helper()
	b, err := os.ReadFile(filepath.Join(w.dir, rel))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// TestImportThenPlanIsEmpty checks that a plan of
// what import wrote shows no changes and no errors, and import only reads.
func TestImportThenPlanIsEmpty(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	z := w.fakeZone()
	zone := z.Name
	z.Settings["ssl"] = cffake.Setting{Value: "strict", Editable: true}
	z.Settings["min_tls_version"] = cffake.Setting{Value: "1.2", Editable: false}
	home := fake.AddTunnel(account, "home")
	fake.SetTunnelConfig(home.ID, map[string]any{
		"ingress": []any{
			map[string]any{"hostname": "grafana." + zone, "service": "http://localhost:3000", "originRequest": map[string]any{"noTLSVerify": true}},
			map[string]any{"hostname": "wiki." + zone, "path": "/docs/*", "service": "http://localhost:8080"},
			map[string]any{"service": "http_status:404"},
		},
		"warp-routing": map[string]any{"enabled": false},
	})
	fake.AddTunnel(account, "empty")
	fake.AddTunnelWithSource(account, "laptop", "local")
	comment := "owner: team, see #42 {x}"
	ten := 10
	for _, r := range []cffake.Record{
		{Type: "A", Name: zone, Content: "192.0.2.1", TTL: 1, Proxied: true},
		{Type: "A", Name: zone, Content: "192.0.2.2", TTL: 1, Proxied: true},
		{Type: "AAAA", Name: "v6." + zone, Content: "2001:db8::1", TTL: 300},
		{Type: "CNAME", Name: "grafana." + zone, Content: home.ID + ".cfargotunnel.com", TTL: 1, Proxied: true},
		{Type: "CNAME", Name: "gone." + zone, Content: "00000000-0000-0000-0000-000000000000.cfargotunnel.com", TTL: 1, Proxied: true},
		{Type: "CNAME", Name: "www." + zone, Content: "example.net", TTL: 1, Comment: &comment},
		{Type: "MX", Name: zone, Content: "mx1.example.net", TTL: 1, Priority: &ten},
		{Type: "TXT", Name: zone, Content: `"v=spf1 include:_spf.example.net ~all"`, TTL: 1},
		{Type: "TXT", Name: "_dmarc." + zone, Content: `"v=DMARC1; p=none, x"`, TTL: 1},
		{Type: "NS", Name: "sub." + zone, Content: "ns1.example.net", TTL: 3600},
		{Type: "SRV", Name: "_sip._tcp." + zone, Content: "1 5060 sip.example.net", TTL: 1},
		{Type: "AAAA", Name: "worker." + zone, Content: "100::", TTL: 1, Proxied: true, Meta: cffake.Meta{ReadOnly: true}},
	} {
		fake.AddRecord(z, r)
	}
	tok := fake.AddServiceToken(account, "ci")
	family := fake.AddPolicy(account, map[string]any{"name": "allow-family", "decision": "allow", "session_duration": "24h",
		"include": []any{emailRule("a@example.com"), map[string]any{"email_domain": map[string]any{"domain": "example.org"}}},
		"exclude": []any{}, "require": []any{map[string]any{"everyone": map[string]any{}}}})
	fake.AddPolicy(account, map[string]any{"name": "ci", "decision": "non_identity",
		"include": []any{map[string]any{"service_token": map[string]any{"token_id": tok}}}})
	fake.AddPolicy(account, map[string]any{"name": "office", "decision": "allow",
		"include": []any{map[string]any{"ip": map[string]any{"ip": "192.0.2.0/24"}}}})
	pol := func(id string) []any {
		return []any{map[string]any{"id": id, "precedence": float64(1)}}
	}
	fake.AddApp(account, map[string]any{"name": "grafana", "domain": "grafana." + zone, "session_duration": "24h",
		"app_launcher_visible": true, "auto_redirect_to_identity": false,
		"destinations": []any{map[string]any{"type": "public", "uri": "grafana." + zone}}, "self_hosted_domains": []any{"grafana." + zone},
		"policies": pol(family)})
	fake.AddApp(account, map[string]any{"name": "multi", "domain": "a." + zone, "session_duration": "24h",
		"destinations": []any{map[string]any{"type": "public", "uri": "a." + zone}, map[string]any{"type": "public", "uri": "b." + zone}}})
	fake.AddApp(account, map[string]any{"name": "crm", "type": "saas"})
	images := fake.AddR2Bucket(account, "default", "images", "WEUR")
	fake.UpdateR2Bucket(account, images, func(b *cffake.R2Bucket) {
		b.ManagedDomain = true
		b.CORS = []any{
			map[string]any{"id": "web", "allowed": map[string]any{"origins": []any{"https://a.example.com", "https://b.example.com"}, "methods": []any{"GET", "HEAD"}, "headers": []any{"x-a"}},
				"exposeHeaders": []any{"etag"}, "maxAgeSeconds": float64(3600)},
			map[string]any{"allowed": map[string]any{"origins": []any{"*"}, "methods": []any{"PUT"}}},
		}
		b.Lifecycle = append(b.Lifecycle,
			map[string]any{"id": "archive", "enabled": false, "conditions": map[string]any{"prefix": "logs/"},
				"deleteObjectsTransition": map[string]any{"condition": map[string]any{"type": "Date", "date": "2030-01-01T00:00:00.000Z"}},
				"storageClassTransitions": []any{map[string]any{"condition": map[string]any{"type": "Age", "maxAge": float64(2592000)}, "storageClass": "InfrequentAccess"}}})
	})
	fake.AddR2Bucket(account, "eu", "images", "EEUR")
	legacy := fake.AddR2Bucket(account, "default", "legacy", "OC")
	fake.UpdateR2Bucket(account, legacy, func(b *cffake.R2Bucket) {
		b.CORS = []any{map[string]any{"allowed": map[string]any{"origins": []any{"*"}, "methods": []any{"GET"}}, "future": true}}
		b.Lifecycle = []any{}
	})
	fake.AddD1Database(account, "app", "")
	fake.AddD1Database(account, "events", "eu")
	fake.UpdateD1Database(account, "events", func(d *cffake.D1Database) {
		d.ReadReplication = map[string]any{"mode": "auto"}
		d.NumTables = 3
	})
	fake.AddD1Database(account, "future", "")
	fake.UpdateD1Database(account, "future", func(d *cffake.D1Database) { d.ReadReplication["regions"] = []any{"weur"} })
	before := len(fake.Writes())

	res := w.importAll()
	if len(res.Errors) > 0 || len(fake.Writes()) != before {
		t.Fatalf("import failed or wrote: %v %v\n%s", res.Errors, fake.Writes(), w.out.String())
	}
	zf := w.file("zones/" + zone + ".yaml")
	for _, want := range []string{
		"tunnel: home", "00000000-0000-0000-0000-000000000000.cfargotunnel.com", "priority: 10", "ttl: 300",
		`ssl: strict`, "1 read-only record (made by Workers or R2) is not written", "1 record of a type cf-infra cannot write is not written",
	} {
		if !strings.Contains(zf, want) {
			t.Errorf("the zone file does not hold %q:\n%s", want, zf)
		}
	}
	af := w.file("access.yaml")
	for _, want := range []string{"service_token: ci", "AccessPolicy office is not written", "AccessApplication crm is not written", "domain is not written"} {
		if !strings.Contains(af, want) {
			t.Errorf("the Access file does not hold %q:\n%s", want, af)
		}
	}
	if tf := w.file("tunnels/home.yaml"); !strings.Contains(tf, `path: "/docs/*"`) {
		t.Errorf("the Tunnel file:\n%s", tf)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "tunnels/laptop.yaml")); err == nil {
		t.Error("a local Tunnel was written")
	}
	rf := w.file("r2.yaml")
	for _, want := range []string{
		"location_hint: weur", "jurisdiction: eu", "location_hint: oc", "enabled: true", "id: Default Multipart Abort Rule",
		`date: "2030-01-01T00:00:00.000Z"`, "storage_class: InfrequentAccess", "max_age_seconds: 3600",
		"# cors is not written: they have fields cf-infra does not know: future", "lifecycle: []",
	} {
		if !strings.Contains(rf, want) {
			t.Errorf("the R2 file does not hold %q:\n%s", want, rf)
		}
	}
	if strings.Count(rf, "kind: R2Bucket") != 3 || strings.Count(rf, "location_hint") != 2 {
		t.Errorf("the R2 file:\n%s", rf)
	}

	df := w.file("d1.yaml")
	for _, want := range []string{
		"name: app\nspec:\n  read_replication:\n    mode: disabled\n",
		"name: events\n  jurisdiction: eu\nspec:\n  read_replication:\n    mode: auto\n",
		"# read_replication is not written: it has fields cf-infra does not know: regions",
		"name: future\nspec: {}\n",
	} {
		if !strings.Contains(df, want) {
			t.Errorf("the D1 file does not hold %q:\n%s", want, df)
		}
	}
	if strings.Count(df, "kind: D1Database") != 3 || strings.Contains(df, "location_hint") {
		t.Errorf("the D1 file:\n%s", df)
	}
	if a, e, f := strings.Index(df, "name: app\n"), strings.Index(df, "name: events\n"), strings.Index(df, "name: future\n"); a > e || e > f {
		t.Errorf("the D1 file is not in name order:\n%s", df)
	}

	if os.Getenv("SHOW_IMPORT") != "" {
		t.Log(w.out.String() + "\n" + zf + "\n" + af + "\n" + rf + "\n" + df)
	}
	w.out.Reset()
	plan := w.plan()
	if len(plan.Changed()) > 0 || len(plan.Failed()) > 0 {
		t.Errorf("the plan of what import wrote is not empty:\n%s", w.out.String())
	}

	// A second import writes nothing, since the files exist.
	if _, err := w.engine().Import(context.Background(), w.dir, nil); err == nil || !strings.Contains(err.Error(), "writes new files only") {
		t.Errorf("want import to refuse existing files: %v", err)
	}
}

// TestImportCases covers states whose import leaves something out, each
// followed by an empty plan.
func TestImportCases(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(w *world)
		file  string
		want  string
	}{
		{"zone on another plan", func(w *world) {
			w.fakeZone().Plan = "pro"
			w.fake().AddRecord(w.fakeZone(), cffake.Record{Type: "A", Name: w.fakeZone().Name, Content: "192.0.2.1", TTL: 1})
		}, "zones/example.com.yaml", "zone settings are not written: the zone is on the pro plan"},
		{"application with its own policy", func(w *world) {
			pid := w.fake().AddPolicy(account, map[string]any{"name": "own", "decision": "allow", "reusable": false, "include": []any{emailRule("a@example.com")}})
			w.fake().AddApp(account, map[string]any{"name": "wiki", "domain": "wiki.example.com", "session_duration": "24h",
				"policies": []any{map[string]any{"id": pid, "precedence": float64(1)}}})
		}, "access.yaml", "policies are not written: the application has a policy of its own"},
		{"duplicate application names", func(w *world) {
			w.fake().AddApp(account, map[string]any{"name": "wiki", "domain": "a.example.com"})
			w.fake().AddApp(account, map[string]any{"name": "wiki", "domain": "b.example.com"})
		}, "access.yaml", "AccessApplication wiki is not written: 2 applications have that name"},
		{"name that reads back as another", func(w *world) {
			w.fake().AddRecord(w.fakeZone(), cffake.Record{Type: "A", Name: "www.example.com.example.com", Content: "192.0.2.1", TTL: 1})
			w.fake().AddRecord(w.fakeZone(), cffake.Record{Type: "A", Name: "www.example.com", Content: "192.0.2.2", TTL: 1})
		}, "zones/example.com.yaml", "name: www.example.com.example.com"},
		{"null MX", func(w *world) {
			zero := 0
			w.fake().AddRecord(w.fakeZone(), cffake.Record{Type: "MX", Name: "example.com", Content: ".", TTL: 1, Priority: &zero})
		}, "zones/example.com.yaml", "MX @ is not written"},
		{"tunnel without configuration", func(w *world) {
			w.fake().AddTunnel(account, "new")
		}, "tunnels/new.yaml", "the Tunnel has no ingress yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			tc.setup(w)
			res := w.importAll()
			if len(res.Errors) > 0 {
				t.Fatalf("import: %v\n%s", res.Errors, w.out.String())
			}
			if f := w.file(tc.file); !strings.Contains(f, tc.want) {
				t.Errorf("%s does not hold %q:\n%s", tc.file, tc.want, f)
			}
			w.out.Reset()
			if plan := w.plan(); len(plan.Changed()) > 0 || len(plan.Failed()) > 0 {
				t.Errorf("the plan of what import wrote is not empty:\n%s", w.out.String())
			}
		})
	}
}

// TestImportSameZoneInTwoAccounts checks that a zone name in two accounts
// is written once per account, with the account.
func TestImportSameZoneInTwoAccounts(t *testing.T) {
	w := newWorld(t)
	w.fake().AddZone(w.fakeZone().Name, "other")
	res := w.importAll()
	if len(res.Errors) > 0 {
		t.Fatalf("import: %v\n%s", res.Errors, w.out.String())
	}
	for _, p := range []string{"zones/acme/example.com.yaml", "zones/other/example.com.yaml"} {
		if f := w.file(p); !strings.Contains(f, "account:") {
			t.Errorf("%s has no account:\n%s", p, f)
		}
	}
	w.out.Reset()
	if plan := w.plan(); len(plan.Changed()) > 0 || len(plan.Failed()) > 0 {
		t.Errorf("the plan of what import wrote is not empty:\n%s", w.out.String())
	}
}
