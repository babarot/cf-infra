package infra

import (
	"testing"

	"github.com/babarot/cf-infra/internal/cffake"
	"github.com/babarot/cf-infra/internal/write"
)

const d1Base = "accounts/acc-acme/d1/database"

// TestD1CreateNameTakenAfterPlan checks that a creation that finds the
// name taken, because a database of it was made after plan, is a failure
// that says to plan again.
func TestD1CreateNameTakenAfterPlan(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	w.d1Manifest(databaseDoc("", "  {}\n"))
	res := w.plan()
	fake.AddD1Database(account, "app", "")
	w.applyStopsAt(res, write.Failed, "a database of that name exists, made after plan; run plan again", "code 7502")
	if d, _ := fake.D1Database(account, "app"); d.UUID == "" || len(fake.D1DatabaseNames(account)) != 1 {
		t.Errorf("databases: %v", fake.D1DatabaseNames(account))
	}
}

// TestD1CreateMismatch checks that a create response that does not match
// the plan is mismatched, with what is different.
func TestD1CreateMismatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		spec   string
		meta   string
		change func(m map[string]any)
		want   string
	}{
		{"the name", "  {}\n", "", func(m map[string]any) { m["name"] = "other" }, "name came back as other"},
		{"no ID", "  {}\n", "", func(m map[string]any) { m["uuid"] = "" }, "the response has no ID"},
		{"no jurisdiction", "  {}\n", "", func(m map[string]any) { delete(m, "jurisdiction") }, "the response has no jurisdiction"},
		{"jurisdiction none", "  {}\n", ", jurisdiction: eu", func(m map[string]any) { m["jurisdiction"] = nil }, "jurisdiction came back as none"},
		{"another jurisdiction", "  {}\n", "", func(m map[string]any) { m["jurisdiction"] = "eu" }, "jurisdiction came back as eu"},
		{"no hint", "  primary_location_hint: weur\n", "", func(m map[string]any) { m["primary_location_hint"] = nil }, "the response has no primary_location_hint"},
		{"another hint", "  primary_location_hint: weur\n", "", func(m map[string]any) { m["primary_location_hint"] = "ENAM" }, "primary_location_hint came back as ENAM, not WEUR"},
		{"read replication", "  {}\n", "", func(m map[string]any) { m["read_replication"] = map[string]any{"mode": "auto"} }, `read_replication came back as {"mode":"auto"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			w.d1Manifest(databaseDoc(tc.meta, tc.spec))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if m, ok := result.(map[string]any); ok && method == "POST" && path == d1Base {
					tc.change(m)
				}
			}
			w.applyStopsAt(res, write.Mismatched, tc.want)
		})
	}
}

// TestD1ReplicationRecheckDeleted checks that a database deleted after
// plan, before read replication is sent, is a failure with nothing sent.
func TestD1ReplicationRecheckDeleted(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddD1Database(account, "app", "")
	w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
	res := w.plan()
	fake.DeleteD1Database(account, "app")
	w.applyStopsAt(res, write.Failed, "it no longer exists; nothing was sent; run plan again")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestD1ReplicationReadAgainFails checks that a database that cannot be
// read again before read replication is sent gets nothing sent.
func TestD1ReplicationReadAgainFails(t *testing.T) {
	w := newWorld(t)
	fake := w.fake()
	fake.AddD1Database(account, "app", "")
	w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
	res := w.plan()
	fake.D1ReadHook = func(string) (int, int) { return 500, 7500 }
	w.applyStopsAt(res, write.Failed, "its read replication could not be read again before sending")
	if writes := fake.Writes(); len(writes) != 0 {
		t.Errorf("writes: %v", writes)
	}
}

// TestD1ReplicationReadBack checks a write of read replication whose
// response does not show it: it is read back, and succeeds when the read
// agrees; and that what comes back different, or cannot be read back, is
// mismatched.
func TestD1ReplicationReadBack(t *testing.T) {
	strip := func(m map[string]any) { delete(m, "read_replication") }
	for _, tc := range []struct {
		name string
		// onWrite runs inside the fake's lock after the write.
		onWrite func(f *cffake.Fake, m map[string]any)
		want    write.Result
		msg     string
	}{
		{"the response is not enough and the read agrees", func(f *cffake.Fake, m map[string]any) { strip(m) }, write.Succeeded, ""},
		{"the response is different", func(f *cffake.Fake, m map[string]any) { m["read_replication"] = map[string]any{"mode": "disabled"} },
			write.Mismatched, `read_replication came back as {"mode":"disabled"}`},
		{"the read is different", func(f *cffake.Fake, m map[string]any) {
			strip(m)
			f.UpdateD1DatabaseInHook(account, "app", func(d *cffake.D1Database) { d.ReadReplication = map[string]any{"mode": "disabled"} })
		}, write.Mismatched, `read_replication came back as {"mode":"disabled"}`},
		{"the read fails", func(f *cffake.Fake, m map[string]any) {
			strip(m)
			f.D1ReadHook = func(string) (int, int) { return 500, 7500 }
		}, write.Mismatched, "its read replication was sent, but could not be read back"},
		{"the database is gone", func(f *cffake.Fake, m map[string]any) {
			strip(m)
			f.DeleteD1DatabaseInHook(account, "app")
		}, write.Mismatched, "the API says the database does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			fake := w.fake()
			fake.AddD1Database(account, "app", "")
			w.d1Manifest(databaseDoc("", "  read_replication: { mode: auto }\n"))
			res := w.plan()
			fake.ResponseHook = func(method, path string, result any) {
				if m, ok := result.(map[string]any); ok && method == "PATCH" {
					tc.onWrite(fake, m)
				}
			}
			if tc.want == write.Succeeded {
				w.applyOK(res)
				return
			}
			w.applyStopsAt(res, tc.want, tc.msg)
		})
	}
}
