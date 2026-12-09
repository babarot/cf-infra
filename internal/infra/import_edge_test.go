package infra

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/importer"
)

// importTargets imports the targets and returns the result.
func (w *world) importTargets(targets ...string) *ImportResult {
	w.t.Helper()
	var ts []importer.Target
	for _, s := range targets {
		t, err := importer.ParseTarget(s)
		if err != nil {
			w.t.Fatal(err)
		}
		ts = append(ts, t)
	}
	w.out.Reset()
	res, err := w.engine().Import(context.Background(), w.dir, ts)
	if err != nil {
		w.t.Fatalf("import: %v\n%s", err, w.out.String())
	}
	return res
}

// wantImportError checks that exactly one target failed, with a message
// that holds want, and that no file was written.
func (w *world) wantImportError(res *ImportResult, target, want string) {
	w.t.Helper()
	if len(res.Errors) != 1 || res.Errors[0].Target != target || !strings.Contains(res.Errors[0].Error(), want) {
		w.t.Fatalf("want the error %q for %s, got %v\n%s", want, target, res.Errors, w.out.String())
	}
	if len(res.Files) != 0 {
		w.t.Errorf("files written: %v", res.Files)
	}
	w.mustContain(want)
}

// TestImportTunnelByName checks that importing one Tunnel by name writes its
// file alone, and that a name that is missing, a Tunnel whose ingress is
// read from a local file, and a name two Tunnels share are errors that
// leave the other targets alone.
func TestImportTunnelByName(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	home := fake.AddTunnel(account, "home")
	fake.SetTunnelConfig(home.ID, map[string]any{"ingress": []any{
		map[string]any{"hostname": "a.example.com", "service": "http://localhost:3000"},
		map[string]any{"service": "http_status:404"},
	}})
	fake.AddTunnel(account, "other")
	fake.AddTunnelWithSource(account, "laptop", "local")
	fake.AddTunnel(account, "twin")
	fake.AddTunnel(account, "twin")

	res := w.importTargets("tunnel/home")
	if len(res.Errors) > 0 || len(res.Files) != 1 || res.Files[0].Path != "tunnels/home.yaml" {
		t.Fatalf("want tunnels/home.yaml alone: %v %v", res.Files, res.Errors)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "tunnels/other.yaml")); err == nil {
		t.Error("a Tunnel that was not named was written")
	}

	w.wantImportError(w.importTargets("tunnel/missing"), "tunnel/missing", "tunnel missing does not exist, or the token cannot see it")
	w.wantImportError(w.importTargets("tunnel/laptop"), "tunnel/laptop", "reads its ingress from a file on the machine that runs cloudflared (config_src: local)")
	w.wantImportError(w.importTargets("tunnel/twin"), "tunnel/twin", "2 tunnels are named twin")
}

// TestImportListFailures checks that a list that fails is reported as the
// error of its target, with the API's message, while the other targets are
// still written.
func TestImportListFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
		label  string
		setup  func(*cffake.Fake)
		want   string
	}{
		{"r2 list", "r2", "r2 acme", func(f *cffake.Fake) {
			f.R2ReadHook = func(path, j string) (int, int) { return 500, 10000 }
		}, "R2 buckets in jurisdiction default cannot be listed"},
		{"r2 bucket", "r2", "r2 acme", func(f *cffake.Fake) {
			f.AddR2Bucket(account, "default", "b", "")
			f.R2ReadHook = func(path, j string) (int, int) {
				if strings.HasSuffix(path, "/cors") {
					return 500, 10000
				}
				return 0, 0
			}
		}, "its CORS configuration cannot be read"},
		{"d1 list", "d1", "d1 acme", func(f *cffake.Fake) {
			f.D1ReadHook = func(path string) (int, int) { return 500, 10000 }
		}, "D1 databases cannot be listed"},
		{"workers list", "workers", "workers acme", func(f *cffake.Fake) {
			f.WorkerReadHook = func(path string) (int, int) { return 500, 10000 }
		}, "Workers cannot be listed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			tc.setup(fake)
			res := w.importTargets(tc.target)
			w.wantImportError(res, tc.label, tc.want)
		})
	}
}

// TestImportNotes checks what import leaves out, and says so, for states
// cf-infra cannot write: the note is in the file and in the output, and the
// rest of the file is still written.
func TestImportNotes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
		file   string
		setup  func(w *world, f *cffake.Fake)
		want   []string
	}{
		{"zone setting that is not a string", "zone/example.com", "zones/example.com.yaml", func(w *world, f *cffake.Fake) {
			w.fakeZone().Settings["http3"] = cffake.Setting{Editable: true, Raw: map[string]any{"a": 1}}
			f.AddRecord(w.fakeZone(), cffake.Record{Type: "A", Name: "example.com", Content: "192.0.2.1", TTL: 1})
		}, []string{`zone setting http3 is not written: its value {"a":1} is not a string`}},
		{"d1 unknown read replication mode", "d1", "d1.yaml", func(w *world, f *cffake.Fake) {
			f.AddD1Database(account, "db", "")
			f.UpdateD1Database(account, "db", func(d *cffake.D1Database) { d.ReadReplication = map[string]any{"mode": "sometimes"} })
		}, []string{"read_replication is not written: cf-infra does not know the mode sometimes", "name: db\nspec: {}\n"}},
		{"d1 read replication that cannot be read", "d1", "d1.yaml", func(w *world, f *cffake.Fake) {
			f.AddD1Database(account, "db", "")
			f.UpdateD1Database(account, "db", func(d *cffake.D1Database) { d.ReadReplication = nil })
		}, []string{"read_replication is not written: it cannot be read"}},
		{"d1 jurisdiction cf-infra does not support", "d1", "d1.yaml", func(w *world, f *cffake.Fake) {
			f.AddD1Database(account, "db", "fedramp")
		}, []string{"jurisdiction is not written: cf-infra does not support jurisdiction fedramp"}},
		{"r2 location that is not a hint", "r2", "r2.yaml", func(w *world, f *cffake.Fake) {
			f.AddR2Bucket(account, "default", "b", "ZZZ")
		}, []string{"location_hint is not written: the bucket's location ZZZ is not a hint cf-infra knows"}},
		{"r2 custom domain with an unknown min_tls", "r2", "r2.yaml", func(w *world, f *cffake.Fake) {
			key := f.AddR2Bucket(account, "default", "b", "")
			f.AddR2CustomDomain(account, key, w.fakeZone(), "files.example.com", true, "0.9")
		}, []string{"custom_domains are not written: custom domain files.example.com has min_tls 0.9, which cf-infra does not know"}},
		// The API lists a Worker's routes in every zone, the ones the token
		// cannot see included; import writes them as they are.
		{"worker route in a zone the token cannot see", "workers", "workers.yaml", func(w *world, f *cffake.Fake) {
			f.AddWorker(account, "app", true, false, false)
			f.AddRoute(&cffake.Zone{ID: "hidden-zone", Name: "hidden.test"}, "app.hidden.test/*", "app")
		}, []string{`- pattern: "app.hidden.test/*"`}},
		{"worker route with a pattern a manifest cannot write", "workers", "workers.yaml", func(w *world, f *cffake.Fake) {
			f.AddWorker(account, "app", true, false, false)
			f.AddRoute(w.fakeZone(), "App.example.com/*", "app")
		}, []string{"Worker app: routes are not written: route App.example.com/* has upper case in its hostname"}},
		{"worker custom domain with a hostname a manifest cannot write", "workers", "workers.yaml", func(w *world, f *cffake.Fake) {
			f.AddWorker(account, "app", true, false, false)
			f.AddCustomDomain(account, w.fakeZone(), "Api.example.com", "app")
		}, []string{"custom_domains are not written: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			tc.setup(w, w.fake())
			res := w.importTargets(tc.target)
			if len(res.Errors) > 0 {
				t.Fatalf("import: %v\n%s", res.Errors, w.out.String())
			}
			f := w.file(tc.file)
			for _, want := range tc.want {
				if !strings.Contains(f, want) && !strings.Contains(w.out.String(), want) {
					t.Errorf("neither %s nor the output holds %q:\n%s\n%s", tc.file, want, f, w.out.String())
				}
			}
		})
	}
}
