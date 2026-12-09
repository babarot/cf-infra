package cffake

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// The D1 behavior below was measured against the real API:
//   - a database's name is unique in its account: creating a name that
//     exists is 7502;
//   - creating past the account's limit is 7406 ("System limit reached:
//     databases per account (10)" on the Free plan);
//   - the create response holds primary_location_hint in upper case,
//     created_in_region, jurisdiction (null when none was sent) and
//     read_replication, disabled for a new database;
//   - a database is read by ID or by name; reading a name no database has
//     is 7404; a read holds running_in_region, read_replication and
//     jurisdiction, not primary_location_hint;
//   - the list holds neither read_replication nor a reliable num_tables
//     (it can read 0);
//   - PATCH with {"read_replication": {"mode": ...}} switches the mode, and
//     PUT with read_replication alone does the same.
//
// What was not measured is refused and recorded as unknown, so that
// cf-infra cannot rely on it here: read_replication in the create body,
// and writes addressed by name.

// D1Database is a database in the fake.
type D1Database struct {
	UUID string
	Name string
	// Jurisdiction is empty for a database created without one (null).
	Jurisdiction string
	// ReadReplication is the read_replication object.
	ReadReplication map[string]any
	// Region is where the database runs, in upper case.
	Region    string
	NumTables int
	created   string
}

func (d *D1Database) copy() D1Database {
	c := *d
	c.ReadReplication = copyMap(d.ReadReplication)
	return c
}

func (f *Fake) d1Databases(accountID string) map[string]*D1Database {
	if f.d1 == nil {
		f.d1 = map[string]map[string]*D1Database{}
	}
	m := f.d1[accountID]
	if m == nil {
		m = map[string]*D1Database{}
		f.d1[accountID] = m
	}
	return m
}

func (f *Fake) newD1Database(name, jurisdiction, region string) *D1Database {
	n := f.nextID + 1
	f.nextID = n
	return &D1Database{
		UUID: fmt.Sprintf("00000000-0000-4000-8000-%012d", n), Name: name, Jurisdiction: jurisdiction,
		ReadReplication: map[string]any{"mode": "disabled"}, Region: region, created: f.stamp(),
	}
}

// AddD1Database adds a database as the API creates it, with read
// replication disabled, and returns its UUID.
func (f *Fake) AddD1Database(accountID, name, jurisdiction string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.newD1Database(name, jurisdiction, "WEUR")
	f.d1Databases(accountID)[name] = d
	return d.UUID
}

// UpdateD1Database changes a stored database as given, without checks, as
// a change made in the dashboard would.
func (f *Fake) UpdateD1Database(accountID, name string, change func(d *D1Database)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := f.d1Databases(accountID)[name]; d != nil {
		change(d)
	}
}

// D1Database returns a copy of a stored database.
func (f *Fake) D1Database(accountID, name string) (D1Database, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.d1Databases(accountID)[name]
	if d == nil {
		return D1Database{}, false
	}
	return d.copy(), true
}

// D1DatabaseNames returns the names of an account's databases, sorted.
func (f *Fake) D1DatabaseNames(accountID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for n := range f.d1Databases(accountID) {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// serveD1 answers accounts/{id}/d1/database and what is under it.
func (f *Fake) serveD1(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) < 4 || parts[0] != "accounts" || parts[2] != "d1" || parts[3] != "database" {
		return false
	}
	accountID := parts[1]
	rest := strings.Join(parts[4:], "/")
	if r.Method == http.MethodGet && f.D1ReadHook != nil {
		if status, code := f.D1ReadHook(rest); status != 0 {
			fail(w, status, code, "injected failure")
			return true
		}
	}
	dbs := f.d1Databases(accountID)
	if len(parts) == 4 {
		switch r.Method {
		case http.MethodGet:
			names := make([]string, 0, len(dbs))
			for n := range dbs {
				names = append(names, n)
			}
			// The real list is not in name order (newest first, measured
			// 2026-12-05); reverse name order makes a caller that needs
			// name order sort.
			sort.Sort(sort.Reverse(sort.StringSlice(names)))
			items := []any{}
			for _, n := range names {
				d := dbs[n]
				// num_tables is 0 in the list whatever the database holds.
				items = append(items, map[string]any{"uuid": d.UUID, "name": d.Name, "created_at": d.created, "version": "production", "num_tables": 0, "file_size": 12288})
			}
			page(w, r, items, len(items))
		case http.MethodPost:
			f.createD1(w, r, dbs)
		default:
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			fail(w, http.StatusMethodNotAllowed, 10405, "Method not allowed")
		}
		return true
	}
	if len(parts) != 5 {
		f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
		fail(w, http.StatusNotFound, 7000, "No route for that URI")
		return true
	}
	key := parts[4]
	var d *D1Database
	byID := false
	if d = dbs[key]; d == nil {
		for _, x := range dbs {
			if x.UUID == key {
				d, byID = x, true
			}
		}
	}
	switch r.Method {
	case http.MethodGet:
		if d == nil {
			fail(w, http.StatusNotFound, 7404, "The database "+key+" could not be found")
			return true
		}
		ok200(w, d1JSON(d))
	case http.MethodPatch, http.MethodPut:
		if d != nil && !byID {
			// A write by name was not measured.
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			fail(w, http.StatusNotFound, 7000, "No route for that URI")
			return true
		}
		if d == nil {
			fail(w, http.StatusNotFound, 7404, "The database "+key+" could not be found")
			return true
		}
		body, ok := f.readR2Body(w, r)
		if !ok {
			return true
		}
		rr, isMap := body["read_replication"].(map[string]any)
		mode, _ := rr["mode"].(string)
		if len(body) != 1 || !isMap || len(rr) != 1 {
			// Other fields were not measured.
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			fail(w, http.StatusBadRequest, 7400, "The request is malformed")
			return true
		}
		if mode != "auto" && mode != "disabled" {
			fail(w, http.StatusBadRequest, 7400, "The request is malformed")
			return true
		}
		if f.d1Hook(w, r) {
			return true
		}
		d.ReadReplication = map[string]any{"mode": mode}
		if f.afterHook(w) {
			return true
		}
		ok200(w, d1JSON(d))
	default:
		// Databases are never deleted by cf-infra, so DELETE is unknown here.
		f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
		fail(w, http.StatusMethodNotAllowed, 10405, "Method not allowed")
	}
	return true
}

func d1JSON(d *D1Database) map[string]any {
	var j any
	if d.Jurisdiction != "" {
		j = d.Jurisdiction
	}
	return map[string]any{
		"uuid": d.UUID, "name": d.Name, "created_at": d.created, "version": "production",
		"num_tables": d.NumTables, "file_size": 12288, "running_in_region": d.Region,
		"read_replication": copyMap(d.ReadReplication), "jurisdiction": j,
	}
}

func (f *Fake) createD1(w http.ResponseWriter, r *http.Request, dbs map[string]*D1Database) {
	body, ok := f.readR2Body(w, r)
	if !ok {
		return
	}
	for k := range body {
		switch k {
		case "name", "primary_location_hint", "jurisdiction":
		default:
			// read_replication in the create body was not measured.
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path+" with "+k)
			fail(w, http.StatusBadRequest, 7400, "The request is malformed")
			return
		}
	}
	name, _ := body["name"].(string)
	if name == "" {
		fail(w, http.StatusBadRequest, 7400, "The request is malformed")
		return
	}
	region := "ENAM"
	var hint any
	if h, has := body["primary_location_hint"]; has {
		s, _ := h.(string)
		if !fakeLocations[strings.ToLower(s)] {
			fail(w, http.StatusBadRequest, 7400, "The request is malformed")
			return
		}
		region = strings.ToUpper(s)
		hint = region
	}
	jurisdiction := ""
	if j, has := body["jurisdiction"]; has {
		s, _ := j.(string)
		if s != "eu" {
			fail(w, http.StatusBadRequest, 7400, "The request is malformed")
			return
		}
		jurisdiction = s
		if hint == nil {
			region = "EEUR"
		}
	}
	if dbs[name] != nil {
		fail(w, http.StatusBadRequest, 7502, "Database with name already exists")
		return
	}
	limit := f.D1Limit
	if limit == 0 {
		limit = 10
	}
	if len(dbs) >= limit {
		fail(w, http.StatusBadRequest, 7406, fmt.Sprintf("System limit reached: databases per account (%d)", limit))
		return
	}
	if f.d1Hook(w, r) {
		return
	}
	d := f.newD1Database(name, jurisdiction, region)
	dbs[name] = d
	if f.afterHook(w) {
		return
	}
	var j any
	if jurisdiction != "" {
		j = jurisdiction
	}
	ok200(w, map[string]any{
		"uuid": d.UUID, "name": d.Name, "created_at": d.created, "version": "production",
		"primary_location_hint": hint, "created_in_region": region, "jurisdiction": j,
		"read_replication": copyMap(d.ReadReplication),
	})
}

// d1Hook runs D1Hook before a write, as hook does for Access.
func (f *Fake) d1Hook(w http.ResponseWriter, r *http.Request) bool {
	f.pendingAfter = 0
	if f.D1Hook == nil {
		return false
	}
	status, code, applyFirst := f.D1Hook(r.Method, r.URL.Path)
	if status == 0 {
		return false
	}
	if applyFirst {
		f.pendingAfter, f.pendingCode = status, code
		return false
	}
	msg := "injected failure"
	if f.D1HookMessage != "" {
		msg = f.D1HookMessage
	}
	fail(w, status, code, msg)
	return true
}

// DeleteD1Database removes a stored database, as a deletion in the
// dashboard would. cf-infra never deletes one.
func (f *Fake) DeleteD1Database(accountID, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.d1Databases(accountID), name)
}

// DeleteD1DatabaseInHook is DeleteD1Database for a hook that runs while
// the fake is locked (ResponseHook, D1Hook).
func (f *Fake) DeleteD1DatabaseInHook(accountID, name string) {
	delete(f.d1Databases(accountID), name)
}

// UpdateD1DatabaseInHook is UpdateD1Database for a hook that runs while
// the fake is locked (ResponseHook, D1Hook).
func (f *Fake) UpdateD1DatabaseInHook(accountID, name string, change func(d *D1Database)) {
	if d := f.d1Databases(accountID)[name]; d != nil {
		change(d)
	}
}
