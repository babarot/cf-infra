package cffake

import (
	"net/http"
	"sort"
	"strings"
)

// The Workers behavior below was measured against the real API:
//   - POST accounts/{id}/workers/workers with a name only creates a Worker
//     without code: deployed_on null, workers.dev and preview disabled;
//   - GET accounts/{id}/workers/workers/{name} reads any Worker, deployed
//     by any tool; a name no Worker has is 10007 (404);
//   - GET accounts/{id}/workers/scripts/{name}/routes lists the Worker's
//     routes of every zone, with id, pattern, script and an empty
//     zone_name;
//   - a route for a Worker never deployed is 10019, and a route of a
//     pattern that exists, for any Worker, is 10020;
//   - PUT accounts/{id}/workers/domains attaches a custom domain and
//     makes a read-only AAAA 100:: record, proxied; detaching it deletes
//     the record. A Worker never deployed is 100124; a hostname of another
//     Worker is 100116; a hostname with an A or CNAME is 100117, while one
//     with an AAAA or a TXT is attached, the record kept;
//   - attaching and detaching needs no DNS permission.
//
// What was not measured is refused and recorded as unknown:
// override_existing_origin, an environment other than production, and
// creating a Worker whose name exists. Modeled without a measurement:
// the scripts list. The route creation's response (id, pattern, script)
// and the custom domain deletion's 204 with no body were measured.

// FakeWorker is a Worker in the fake.
type FakeWorker struct {
	ID         string
	Name       string
	Deployed   bool
	WorkersDev bool
	Previews   bool
}

type fakeRoute struct {
	ID      string
	Pattern string
	Script  string
}

type fakeDomain struct {
	ID       string
	Hostname string
	Service  string
	ZoneID   string
	recordID string
}

type workerState struct {
	workers map[string]*FakeWorker // by name
	domains []*fakeDomain
}

func (f *Fake) workerState(accountID string) *workerState {
	if f.workers == nil {
		f.workers = map[string]*workerState{}
	}
	s := f.workers[accountID]
	if s == nil {
		s = &workerState{workers: map[string]*FakeWorker{}}
		f.workers[accountID] = s
	}
	return s
}

// AddWorker adds a Worker. A deployed one has code; workersDev and
// previews are its workers.dev and preview settings.
func (f *Fake) AddWorker(accountID, name string, deployed, workersDev, previews bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workerState(accountID).workers[name] = &FakeWorker{ID: f.id("w"), Name: name, Deployed: deployed, WorkersDev: workersDev, Previews: previews}
}

// UpdateWorker changes a stored Worker, as a deploy would.
func (f *Fake) UpdateWorker(accountID, name string, change func(w *FakeWorker)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.workerState(accountID).workers[name]; w != nil {
		change(w)
	}
}

// Worker returns a copy of a stored Worker.
func (f *Fake) Worker(accountID, name string) (FakeWorker, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.workerState(accountID).workers[name]
	if w == nil {
		return FakeWorker{}, false
	}
	return *w, true
}

// AddRoute adds a route of a zone, for any script ("" for none).
func (f *Fake) AddRoute(z *Zone, pattern, script string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.id("route")
	list := f.routesOf(z.ID)
	f.routes[z.ID] = append(list, &fakeRoute{ID: id, Pattern: pattern, Script: script})
	return id
}

func (f *Fake) routesOf(zoneID string) []*fakeRoute {
	if f.routes == nil {
		f.routes = map[string][]*fakeRoute{}
	}
	return f.routes[zoneID]
}

// Routes returns a zone's routes as "pattern=script", sorted.
func (f *Fake) Routes(z *Zone) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.routesOf(z.ID) {
		out = append(out, r.Pattern+"="+r.Script)
	}
	sort.Strings(out)
	return out
}

// AddCustomDomain attaches a custom domain as the API does, with its
// read-only record.
func (f *Fake) AddCustomDomain(accountID string, z *Zone, hostname, service string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attach(accountID, z, hostname, service)
}

// CustomDomains returns an account's custom domains as
// "hostname=service", sorted.
func (f *Fake) CustomDomains(accountID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, d := range f.workerState(accountID).domains {
		out = append(out, d.Hostname+"="+d.Service)
	}
	sort.Strings(out)
	return out
}

func (f *Fake) attach(accountID string, z *Zone, hostname, service string) *fakeDomain {
	recID := f.id("rec")
	z.Records = append(z.Records, Record{ID: recID, Type: "AAAA", Name: hostname, Content: "100::", TTL: 1, Proxied: true, Meta: Meta{ReadOnly: true}})
	d := &fakeDomain{ID: f.id("dom"), Hostname: hostname, Service: service, ZoneID: z.ID, recordID: recID}
	s := f.workerState(accountID)
	s.domains = append(s.domains, d)
	return d
}

func workerJSON(w *FakeWorker) map[string]any {
	var deployed any
	if w.Deployed {
		deployed = "2026-12-05T00:00:00Z"
	}
	return map[string]any{
		"id": w.ID, "name": w.Name, "deployed_on": deployed, "logpush": false, "tags": []any{},
		"subdomain": map[string]any{"enabled": w.WorkersDev, "previews_enabled": w.Previews, "url": "https://" + w.Name + ".example.workers.dev"},
	}
}

func routeJSON(r *fakeRoute) map[string]any {
	return map[string]any{"id": r.ID, "pattern": r.Pattern, "script": r.Script, "request_limit_fail_open": false}
}

func domainJSON(d *fakeDomain, zoneName string) map[string]any {
	return map[string]any{"id": d.ID, "hostname": d.Hostname, "service": d.Service, "zone_id": d.ZoneID, "zone_name": zoneName, "environment": "production", "enabled": true, "previews_enabled": false}
}

// serveWorkers answers the Workers, routes and custom domains APIs.
func (f *Fake) serveWorkers(w http.ResponseWriter, r *http.Request, parts []string) bool {
	switch {
	case len(parts) >= 4 && parts[0] == "accounts" && parts[2] == "workers" && (parts[3] == "workers" || parts[3] == "scripts" || parts[3] == "domains"):
	case len(parts) >= 4 && parts[0] == "zones" && parts[2] == "workers" && parts[3] == "routes":
	default:
		return false
	}
	path := strings.Join(parts, "/")
	if r.Method == http.MethodGet && f.WorkerReadHook != nil {
		if status, code := f.WorkerReadHook(path); status != 0 {
			fail(w, status, code, "injected failure")
			return true
		}
	}
	if parts[0] == "zones" {
		f.serveZoneRoutes(w, r, parts)
		return true
	}
	accountID := parts[1]
	s := f.workerState(accountID)
	unknown := func() {
		f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
		fail(w, http.StatusNotFound, 7000, "No route for that URI")
	}
	switch {
	case parts[3] == "workers" && len(parts) == 4 && r.Method == http.MethodPost:
		body, ok := f.readR2Body(w, r)
		if !ok {
			return true
		}
		name, _ := body["name"].(string)
		if len(body) != 1 || name == "" || s.workers[name] != nil {
			// Other fields, and a name that exists, were not measured.
			unknown()
			return true
		}
		if f.workerHook(w, r) {
			return true
		}
		nw := &FakeWorker{ID: f.id("w"), Name: name}
		s.workers[name] = nw
		if f.afterHook(w) {
			return true
		}
		ok200(w, workerJSON(nw))
	case parts[3] == "workers" && len(parts) == 5 && r.Method == http.MethodGet:
		x := s.workers[parts[4]]
		if x == nil {
			fail(w, http.StatusNotFound, 10007, "This Worker does not exist on your account.")
			return true
		}
		ok200(w, workerJSON(x))
	case parts[3] == "scripts" && len(parts) == 4 && r.Method == http.MethodGet:
		var names []string
		for n := range s.workers {
			names = append(names, n)
		}
		sort.Strings(names)
		items := []any{}
		for _, n := range names {
			items = append(items, map[string]any{"id": n})
		}
		ok200(w, items)
	case parts[3] == "scripts" && len(parts) == 6 && parts[5] == "routes" && r.Method == http.MethodGet:
		items := []any{}
		var zoneIDs []string
		for id := range f.routes {
			zoneIDs = append(zoneIDs, id)
		}
		sort.Strings(zoneIDs)
		for _, id := range zoneIDs {
			for _, rt := range f.routes[id] {
				if rt.Script == parts[4] {
					items = append(items, map[string]any{"id": rt.ID, "pattern": rt.Pattern, "script": rt.Script, "zone_name": ""})
				}
			}
		}
		ok200(w, items)
	case parts[3] == "domains" && len(parts) == 4 && r.Method == http.MethodGet:
		items := []any{}
		for _, d := range s.domains {
			name := ""
			if z := f.zone(d.ZoneID); z != nil {
				name = z.Name
			}
			items = append(items, domainJSON(d, name))
		}
		ok200(w, items)
	case parts[3] == "domains" && len(parts) == 4 && r.Method == http.MethodPut:
		f.attachDomain(w, r, accountID, s)
	case parts[3] == "domains" && len(parts) == 5 && r.Method == http.MethodDelete:
		for i, d := range s.domains {
			if d.ID != parts[4] {
				continue
			}
			if f.workerHook(w, r) {
				return true
			}
			s.domains = append(s.domains[:i], s.domains[i+1:]...)
			if z := f.zone(d.ZoneID); z != nil {
				for j, rec := range z.Records {
					if rec.ID == d.recordID {
						z.Records = append(z.Records[:j], z.Records[j+1:]...)
						break
					}
				}
			}
			if f.afterHook(w) {
				return true
			}
			// Measured: the API answers 204 with no body.
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		fail(w, http.StatusNotFound, 100114, "Domain not found")
	default:
		unknown()
	}
	return true
}

func (f *Fake) attachDomain(w http.ResponseWriter, r *http.Request, accountID string, s *workerState) {
	body, ok := f.readR2Body(w, r)
	if !ok {
		return
	}
	for k := range body {
		switch k {
		case "hostname", "service", "zone_id", "environment":
		default:
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path+" with "+k)
			fail(w, http.StatusBadRequest, 10000, "unknown field")
			return
		}
	}
	host, _ := body["hostname"].(string)
	service, _ := body["service"].(string)
	zoneID, _ := body["zone_id"].(string)
	if env, _ := body["environment"].(string); env != "production" {
		f.unknown = append(f.unknown, r.Method+" "+r.URL.Path+" with environment "+env)
		fail(w, http.StatusBadRequest, 10000, "unknown environment")
		return
	}
	z := f.zone(zoneID)
	if z == nil || host == "" {
		fail(w, http.StatusBadRequest, 100100, "invalid request")
		return
	}
	wk := s.workers[service]
	if wk == nil || !wk.Deployed {
		fail(w, http.StatusBadRequest, 100124, "Cannot attach custom domain: Worker '"+service+"' has no deployments. Please create a deployment using the version and deployment APIs.")
		return
	}
	for _, d := range s.domains {
		if d.Hostname != host {
			continue
		}
		if d.Service == service {
			ok200(w, domainJSON(d, z.Name))
			return
		}
		fail(w, http.StatusConflict, 100116, "Hostname '"+host+"' already in use by other custom domain. Either delete it, try a different hostname, or use the option 'override_existing_origin' to override.")
		return
	}
	for _, rec := range z.Records {
		if rec.Name == host && (rec.Type == "A" || rec.Type == "CNAME") {
			fail(w, http.StatusConflict, 100117, "Hostname '"+host+"' already has externally managed DNS records (A, CNAME, etc). Delete them first or try a different hostname.")
			return
		}
	}
	if f.workerHook(w, r) {
		return
	}
	d := f.attach(accountID, z, host, service)
	if f.afterHook(w) {
		return
	}
	ok200(w, domainJSON(d, z.Name))
}

func (f *Fake) serveZoneRoutes(w http.ResponseWriter, r *http.Request, parts []string) {
	z := f.zone(parts[1])
	if z == nil {
		fail(w, http.StatusNotFound, 7003, "Could not route to /zones/"+parts[1])
		return
	}
	routes := f.routesOf(z.ID)
	switch {
	case len(parts) == 4 && r.Method == http.MethodGet:
		items := []any{}
		for _, rt := range routes {
			items = append(items, routeJSON(rt))
		}
		ok200(w, items)
	case len(parts) == 4 && r.Method == http.MethodPost:
		body, ok := f.readR2Body(w, r)
		if !ok {
			return
		}
		pattern, _ := body["pattern"].(string)
		script, _ := body["script"].(string)
		if len(body) != 2 || pattern == "" || script == "" {
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			fail(w, http.StatusBadRequest, 10000, "unknown request")
			return
		}
		for _, rt := range routes {
			if rt.Pattern == pattern {
				fail(w, http.StatusConflict, 10020, "A route with the same pattern already exists (used by Worker: "+rt.Script+"). Either delete the existing route or try a different pattern.")
				return
			}
		}
		if wk := f.workerState(z.AccountID).workers[script]; wk == nil || !wk.Deployed {
			fail(w, http.StatusBadRequest, 10019, "Cannot configure a route for a Worker which does not exist. Please ensure this Worker exists and try again.")
			return
		}
		if f.workerHook(w, r) {
			return
		}
		rt := &fakeRoute{ID: f.id("route"), Pattern: pattern, Script: script}
		f.routes[z.ID] = append(routes, rt)
		if f.afterHook(w) {
			return
		}
		ok200(w, routeJSON(rt))
	case len(parts) == 5 && r.Method == http.MethodDelete:
		for i, rt := range routes {
			if rt.ID == parts[4] {
				if f.workerHook(w, r) {
					return
				}
				f.routes[z.ID] = append(routes[:i:i], routes[i+1:]...)
				if f.afterHook(w) {
					return
				}
				ok200(w, map[string]any{"id": rt.ID})
				return
			}
		}
		fail(w, http.StatusNotFound, 10005, "Route not found")
	default:
		f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
		fail(w, http.StatusNotFound, 7000, "No route for that URI")
	}
}

// workerHook runs WorkerHook before a write, as hook does for Access.
func (f *Fake) workerHook(w http.ResponseWriter, r *http.Request) bool {
	f.pendingAfter = 0
	if f.WorkerHook == nil {
		return false
	}
	status, code, applyFirst := f.WorkerHook(r.Method, r.URL.Path)
	if status == 0 {
		return false
	}
	if applyFirst {
		f.pendingAfter, f.pendingCode = status, code
		return false
	}
	fail(w, status, code, "injected failure")
	return true
}

// DeleteWorker deletes a stored Worker, as someone else would between a
// plan and its apply.
func (f *Fake) DeleteWorker(accountID, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.workerState(accountID).workers, name)
}

// DeleteRoute deletes a zone's routes of a pattern.
func (f *Fake) DeleteRoute(z *Zone, pattern string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kept []*fakeRoute
	for _, r := range f.routesOf(z.ID) {
		if r.Pattern != pattern {
			kept = append(kept, r)
		}
	}
	f.routes[z.ID] = kept
}

// DeleteCustomDomain detaches a custom domain, with its record, without
// a request.
func (f *Fake) DeleteCustomDomain(accountID, hostname string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.workerState(accountID)
	for i, d := range s.domains {
		if d.Hostname != hostname {
			continue
		}
		s.domains = append(s.domains[:i], s.domains[i+1:]...)
		if z := f.zone(d.ZoneID); z != nil {
			for j, rec := range z.Records {
				if rec.ID == d.recordID {
					z.Records = append(z.Records[:j], z.Records[j+1:]...)
					break
				}
			}
		}
		return
	}
}
