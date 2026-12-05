package infra

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

func (w *world) d1Manifest(body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, "d1.yaml"), []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func databaseDoc(meta, spec string) string {
	return "apiVersion: cf-infra/v1alpha1\nkind: D1Database\nmetadata: { name: app" + meta + " }\nspec:\n" + spec + "---\n"
}

func mode(d cffake.D1Database) string {
	m, _ := d.ReadReplication["mode"].(string)
	return m
}

// TestD1Create checks that a new database is created with its hint, and
// that read replication other than disabled follows as a write of its
// own, sent to the new database's ID; and that the next plan is empty.
func TestD1Create(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.d1Manifest(databaseDoc("", "  primary_location_hint: weur\n  read_replication: { mode: auto }\n"))
	res := w.plan()
	w.mustContain("+ D1Database acme/app", "will be created", "+ primary_location_hint  weur", "+ read_replication.mode  auto", "Plan: + 1 to create")
	w.applyOK(res)
	w.mustContain("created, then read_replication", "Apply complete! 1 change applied.")
	d, ok := fake.D1Database(account, "app")
	if !ok || d.Region != "WEUR" || mode(d) != "auto" || d.Jurisdiction != "" {
		t.Fatalf("database: %+v %v", d, ok)
	}
	base := "/accounts/acc-acme/d1/database"
	if writes, want := strings.Join(fake.Writes(), ","), "POST "+base+",PATCH "+base+"/"+d.UUID; writes != want {
		t.Errorf("writes:\n%s\nwant\n%s", writes, want)
	}
	w.planIsEmpty()
}

// TestD1CreateInEU checks that a database in eu is created with its
// jurisdiction, that disabled read replication sends nothing after the
// creation, and that the jurisdiction reads back.
func TestD1CreateInEU(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.d1Manifest(databaseDoc(", jurisdiction: eu", "  read_replication: { mode: disabled }\n"))
	res := w.plan()
	w.mustContain("+ D1Database acme/app", "+ jurisdiction  eu")
	if strings.Contains(w.out.String(), "read_replication") {
		t.Errorf("disabled read replication is shown:\n%s", w.out.String())
	}
	w.applyOK(res)
	if d, ok := fake.D1Database(account, "app"); !ok || d.Jurisdiction != "eu" || mode(d) != "disabled" {
		t.Fatalf("database: %+v %v", d, ok)
	}
	if writes := fake.Writes(); len(writes) != 1 {
		t.Errorf("writes: %v", writes)
	}
	w.planIsEmpty()
}

// TestD1Changes switches read replication both ways, each followed by an
// empty plan.
func TestD1Changes(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	id := fake.AddD1Database(account, "app", "eu")
	for _, tc := range []struct{ from, to string }{{"disabled", "auto"}, {"auto", "disabled"}} {
		w.d1Manifest(databaseDoc("", "  primary_location_hint: wnam\n  read_replication: { mode: "+tc.to+" }\n"))
		w.out.Reset()
		res := w.plan()
		w.mustContain("~ D1Database acme/app", "1 to update", "~ read_replication.mode  "+tc.from+" → "+tc.to, "Plan: + 0 to create   ~ 1 to update   - 0 to destroy")
		w.applyOK(res)
		if d, _ := fake.D1Database(account, "app"); mode(d) != tc.to {
			t.Fatalf("mode: %v", d.ReadReplication)
		}
		w.planIsEmpty()
	}
	if writes := strings.Join(fake.Writes(), ","); writes != "PATCH /accounts/acc-acme/d1/database/"+id+",PATCH /accounts/acc-acme/d1/database/"+id {
		t.Errorf("writes: %s", writes)
	}
}

// TestD1UnwrittenIsLeftAlone checks that a database whose manifest writes
// no jurisdiction and no read replication is not compared on either; the
// location hint is never compared after creation.
func TestD1UnwrittenIsLeftAlone(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddD1Database(account, "app", "eu")
	fake.UpdateD1Database(account, "app", func(d *cffake.D1Database) { d.ReadReplication = map[string]any{"mode": "auto"} })
	w.d1Manifest(databaseDoc("", "  primary_location_hint: apac\n"))
	res := w.plan()
	if len(res.Changed()) != 0 || len(res.Failed()) != 0 {
		t.Fatalf("want no changes:\n%s", w.out.String())
	}
}

// TestD1PlanErrors checks what leaves a database out of the plan, and that
// no write is sent.
func TestD1PlanErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(f *cffake.Fake)
		manifest string
		want     string
		failed   int
	}{
		{"the jurisdiction differs", func(f *cffake.Fake) { f.AddD1Database(account, "app", "") },
			databaseDoc(", jurisdiction: eu", "  {}\n"), "has none, and a database's jurisdiction cannot change", 1},
		{"read replication holds unknown fields", func(f *cffake.Fake) {
			f.AddD1Database(account, "app", "")
			f.UpdateD1Database(account, "app", func(d *cffake.D1Database) { d.ReadReplication["regions"] = []any{"weur"} })
		}, databaseDoc("", "  read_replication: { mode: auto }\n"), "fields cf-infra does not know (regions)", 1},
		{"the database cannot be read", func(f *cffake.Fake) {
			f.D1ReadHook = func(string) (int, int) { return 403, 10000 }
		}, databaseDoc("", "  {}\n"), "The token may lack the permission D1 Read", 1},
		{"two documents name one database", nil,
			databaseDoc("", "  {}\n") + databaseDoc(", account: acme", "  {}\n"), "is written by two documents", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			if tc.setup != nil {
				tc.setup(fake)
			}
			w.d1Manifest(tc.manifest)
			res := w.plan()
			f := res.Failed()
			if len(f) != tc.failed || !strings.Contains(f[0].Err.Error(), tc.want) {
				t.Fatalf("want %d left out with %q:\n%s", tc.failed, tc.want, w.out.String())
			}
			if _, err := w.engine().Apply(context.Background(), res); err == nil {
				t.Errorf("apply of a plan with errors should fail")
			}
			if writes := fake.Writes(); len(writes) > 0 {
				t.Errorf("writes: %v", writes)
			}
		})
	}
}

// TestD1ChangedAfterPlan checks that apply sends nothing when the read
// replication, or the database itself, changed after plan.
func TestD1ChangedAfterPlan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *cffake.Fake)
		want   string
	}{
		{"read replication", func(f *cffake.Fake) {
			f.UpdateD1Database(account, "app", func(d *cffake.D1Database) { d.ReadReplication = map[string]any{"mode": "auto"} })
		}, "its read replication changed after plan"},
		{"the database", func(f *cffake.Fake) {
			f.UpdateD1Database(account, "app", func(d *cffake.D1Database) { d.UUID = "00000000-0000-4000-8000-999999999999" })
		}, "the database of this name changed after plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			fake.AddD1Database(account, "app", "")
			w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
			res := w.plan()
			tc.change(fake)
			results, err := w.engine().Apply(context.Background(), res)
			if err == nil || stoppedWith(results[0]) != write.Failed || !strings.Contains(w.out.String(), tc.want) {
				t.Fatalf("want a failure without a write: %v\n%s", err, w.out.String())
			}
			if writes := fake.Writes(); len(writes) > 0 {
				t.Errorf("writes: %v", writes)
			}
		})
	}
}

// TestD1Limit checks that a creation past the account's limit is an apply
// failure that says so; plan does not count databases.
func TestD1Limit(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.D1Limit = 1
	fake.AddD1Database(account, "other", "")
	w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
	res := w.plan()
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || len(results[0].Ops) != 1 || stoppedWith(results[0]) != write.Failed {
		t.Fatalf("want the creation failed: %v %+v\n%s", err, results, w.out.String())
	}
	w.mustContain("create: failed", "the account's database limit is reached", "code 7406", "It was not applied.")
	if names := fake.D1DatabaseNames(account); len(names) != 1 {
		t.Errorf("databases: %v", names)
	}
}

// TestD1CreateThenReplicationFails checks that a failed write of read
// replication after the creation counts the database as failed, while the
// creation's entry is applied: each change gets the status of its write.
func TestD1CreateThenReplicationFails(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
	res := w.plan()
	fake.D1Hook = func(method, _ string) (int, int, bool) {
		if method == "PATCH" {
			return 500, 7500, false
		}
		return 0, 0, false
	}
	results, err := w.engine().Apply(context.Background(), res)
	if err == nil || len(results[0].Ops) != 2 || stoppedWith(results[0]) != write.Unknown {
		t.Fatalf("want the creation applied and read replication unknown: %v %+v\n%s", err, results, w.out.String())
	}
	// The database is one change, and not every write of it was applied:
	// it counts as failed, in the text and in the document.
	w.mustContain("read_replication: unknown", "Applied before it: create", "Run plan to see the database as it is", "0 changes applied, 1 target failed")
	doc := w.engine().ApplyDocument(res, results)
	got := map[string]string{}
	for _, c := range doc.Changes {
		got[c.Field] = c.Status
	}
	if want := map[string]string{"": "applied", "read_replication.mode": "unknown"}; !reflect.DeepEqual(got, want) {
		t.Errorf("statuses: %v", got)
	}
	if *doc.Summary.Applied != 0 || *doc.Summary.Failed != 1 || *doc.Summary.Skipped != 0 {
		t.Errorf("summary: %d applied, %d failed, %d skipped", *doc.Summary.Applied, *doc.Summary.Failed, *doc.Summary.Skipped)
	}
	if len(doc.Errors) != 1 || doc.Errors[0].Target != "D1Database acme/app" || doc.Errors[0].Message != "read_replication: unknown: HTTP 500: injected failure (code 7500)" {
		t.Errorf("errors: %+v", doc.Errors)
	}
}

// TestD1Order checks that databases run after buckets and before zones,
// and depend on nothing.
func TestD1Order(t *testing.T) {
	w := newWorld(t)
	w.fake().AddTunnel(account, "home")
	w.accessManifest(tunnelDoc("home", "    - { service: http_status:404 }\n"))
	w.r2Manifest(bucketDoc("", "  {}\n"))
	w.d1Manifest(databaseDoc("", "  {}\n"))
	w.manifest(header("spec:\n  records:\n    - { name: www, type: A, content: 192.0.2.1 }\n"))
	res := w.plan()
	var kinds []string
	for _, x := range res.Changed() {
		kinds = append(kinds, x.Kind)
		if x.Kind == "D1Database" && len(x.deps) > 0 {
			t.Errorf("a database has dependencies: %v", x.deps)
		}
	}
	if strings.Join(kinds, ",") != "Tunnel,R2Bucket,D1Database,Zone" {
		t.Fatalf("order = %v\n%s", kinds, w.out.String())
	}
}

// TestD1Document checks the machine-readable form of a creation and of a
// change.
func TestD1Document(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddD1Database(account, "logs", "")
	w.d1Manifest(databaseDoc(", jurisdiction: eu", "  read_replication: { mode: auto }\n") +
		"apiVersion: cf-infra/v1alpha1\nkind: D1Database\nmetadata: { name: logs }\nspec:\n  read_replication: { mode: auto }\n")
	doc := w.engine().PlanDocument(w.plan())
	if len(doc.Changes) != 3 || doc.Summary.Create != 1 || doc.Summary.Update != 1 || doc.Summary.Delete != 0 {
		t.Fatalf("changes: %+v %+v", doc.Changes, doc.Summary)
	}
	c := doc.Changes[0]
	if c.Target != "D1Database acme/app" || c.Account != "acme" || c.Resource != "d1_database" || c.Action != "create" ||
		len(c.Details) != 1 || c.Details[0].Field != "jurisdiction" {
		t.Errorf("creation: %+v", c)
	}
	if r := doc.Changes[1]; r.Field != "read_replication.mode" || r.After != "auto" || r.Before != nil {
		t.Errorf("read replication of the new database: %+v", r)
	}
	if u := doc.Changes[2]; u.Target != "D1Database acme/logs" || u.Action != "update" || u.Before != "disabled" || u.After != "auto" {
		t.Errorf("update: %+v", u)
	}
}

// TestD1ErrorsHoldNoIDs checks that a read that fails at plan, a read that
// fails before a write, a rejected creation, and a read that fails at
// import show no account ID, database ID or request path, in text, json
// and markdown.
func TestD1ErrorsHoldNoIDs(t *testing.T) {
	leaks := func(t *testing.T, label, out string, ids ...string) {
		t.Helper()
		noIDs(t, label, out)
		for _, leak := range append(ids, "d1/database") {
			if strings.Contains(out, leak) {
				t.Errorf("%s holds %q:\n%s", label, leak, out)
			}
		}
	}
	documents := func(t *testing.T, w *world, label string, res *PlanResult, results []ApplyResult, ids ...string) {
		t.Helper()
		var b strings.Builder
		if results != nil {
			_ = w.engine().ApplyDocument(res, results).Write(&b)
		} else {
			_ = w.engine().PlanDocument(res).Write(&b)
			_ = w.engine().PlanDocument(res).WriteMarkdown(&b)
		}
		leaks(t, label+" document", b.String(), ids...)
	}
	t.Run("plan", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		id := fake.AddD1Database(account, "app", "")
		fake.D1ReadHook = func(string) (int, int) { return 500, 7500 }
		w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
		res := w.plan()
		if len(res.Failed()) != 1 || !strings.Contains(w.out.String(), "HTTP 500") {
			t.Fatalf("want the database left out:\n%s", w.out.String())
		}
		leaks(t, "plan", w.out.String(), id)
		documents(t, w, "plan", res, nil, id)
	})
	t.Run("read before a write", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		id := fake.AddD1Database(account, "app", "")
		w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
		res := w.plan()
		fake.D1ReadHook = func(string) (int, int) { return 500, 7500 }
		results, err := w.engine().Apply(context.Background(), res)
		if err == nil || !strings.Contains(w.out.String(), "could not be read again before sending") || !strings.Contains(w.out.String(), "HTTP 500") {
			t.Fatalf("want the read reported: %v\n%s", err, w.out.String())
		}
		leaks(t, "apply", w.out.String(), id)
		documents(t, w, "apply", res, results, id)
	})
	t.Run("a message that names IDs", func(t *testing.T) {
		// The database is deleted after the read before the write; the
		// API's message names it and the account by ID.
		w := newWorld(t)
		fake := w.fake()
		id := fake.AddD1Database(account, "app", "")
		w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
		res := w.plan()
		fake.D1Hook = func(method, _ string) (int, int, bool) {
			if method == "PATCH" {
				return 404, 7404, false
			}
			return 0, 0, false
		}
		fake.D1HookMessage = "The database " + id + " could not be found in account " + account
		results, err := w.engine().Apply(context.Background(), res)
		if err == nil || !strings.Contains(w.out.String(), "The database <id> could not be found in account <id> (code 7404)") {
			t.Fatalf("want the write reported: %v\n%s", err, w.out.String())
		}
		leaks(t, "apply", w.out.String(), id)
		documents(t, w, "apply", res, results, id)
	})
	t.Run("rejected creation", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		w.d1Manifest(databaseDoc("", "  {}\n"))
		res := w.plan()
		fake.D1Hook = func(string, string) (int, int, bool) { return 403, 10000, false }
		results, err := w.engine().Apply(context.Background(), res)
		if err == nil || !strings.Contains(w.out.String(), "The token may lack the permission D1 Write") {
			t.Fatalf("want the creation reported: %v\n%s", err, w.out.String())
		}
		leaks(t, "apply", w.out.String())
		documents(t, w, "apply", res, results)
	})
	t.Run("import", func(t *testing.T) {
		w := newWorld(t)
		fake := w.fake()
		id := fake.AddD1Database(account, "app", "")
		fake.D1ReadHook = func(path string) (int, int) {
			if path != "" {
				return 500, 7500
			}
			return 0, 0
		}
		res := w.importAll()
		if len(res.Errors) != 1 || !strings.Contains(w.out.String(), "HTTP 500") {
			t.Fatalf("want the D1 import reported: %v\n%s", res.Errors, w.out.String())
		}
		leaks(t, "import", w.out.String(), id)
		leaks(t, "import error", res.Errors[0].Error(), id)
	})
}
