package main

import "github.com/babarot/cf-infra/internal/cffake"

// scenarios fill the fake with what Cloudflare holds when a recording
// starts. Each one goes with a directory of manifests under docs/tapes
// (testdata of the same name) that its tape plans or applies; the test in
// this package checks that the two still fit.
var scenarios = map[string]func(*cffake.Fake){
	"intro": intro,
}

const account = "acc-acme"

// intro is an account with one zone and two apps, which drifted from the
// manifests in a few places, and to which the manifests add a bucket and a
// custom domain:
//   - the zone's ssl was set to full in the dashboard, and www was pointed
//     elsewhere; the manifests add a record for status
//   - the Access application admin got a second policy by hand
//   - the Worker shop gets a new custom domain, and the app a bucket for
//     backups; its database's read replication is turned on
func intro(f *cffake.Fake) {
	z := f.AddZone("example.com", "acme")
	z.Settings["ssl"] = cffake.Setting{Value: "full", Editable: true}
	z.Settings["always_use_https"] = cffake.Setting{Value: "on", Editable: true}
	z.Settings["min_tls_version"] = cffake.Setting{Value: "1.2", Editable: true}
	f.AddRecord(z, cffake.Record{Type: "A", Name: "example.com", Content: "192.0.2.10", Proxied: true})
	f.AddRecord(z, cffake.Record{Type: "CNAME", Name: "www.example.com", Content: "old-lb.example.net", Proxied: true})
	f.AddRecord(z, cffake.Record{Type: "MX", Name: "example.com", Content: "mx.example.net", TTL: 3600, Priority: new(10)})
	f.AddRecord(z, cffake.Record{Type: "TXT", Name: "example.com", Content: `"v=spf1 include:_spf.example.net ~all"`, TTL: 3600})

	email := func(e string) map[string]any { return map[string]any{"email": map[string]any{"email": e}} }
	team := f.AddPolicy(account, map[string]any{"name": "Allow team", "decision": "allow", "include": []any{map[string]any{"email_domain": map[string]any{"domain": "example.com"}}}})
	contractors := f.AddPolicy(account, map[string]any{"name": "Contractors", "decision": "allow", "include": []any{email("dev@contractor.example")}})
	f.AddApp(account, map[string]any{"name": "admin", "domain": "admin.example.com", "type": "self_hosted", "policies": []any{
		map[string]any{"id": team, "precedence": float64(1)},
		map[string]any{"id": contractors, "precedence": float64(2)},
	}})

	f.AddWorker(account, "shop", true, false, false)
	f.AddCustomDomain(account, z, "shop.example.com", "shop")
	f.AddR2Bucket(account, "default", "shop-images", "APAC")
	f.AddD1Database(account, "shop-db", "")

	f.AddWorker(account, "blog", true, false, false)
	f.AddRoute(z, "example.com/blog/*", "blog")
	f.AddD1Database(account, "blog-db", "")
}
