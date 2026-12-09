// Package cffake is a fake Cloudflare API served over HTTP, for tests.
//
// It holds state in the API's JSON shapes and reproduces the API behavior
// cf-infra depends on, as measured against the real API. It does not import cf-infra's rules (normalization,
// conflict checks, Predict): sharing them would let a wrong belief pass in
// both places (ADR-005). Requests it does not know are recorded, and tests
// check that there were none.
package cffake

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Fake is the fake API.
type Fake struct {
	mu       sync.Mutex
	zones    []*Zone
	tunnels  map[string][]Tunnel // by account ID
	nextID   int
	unknown  []string
	requests []string
	// BatchHook, when set, answers a batch request before the fake runs it:
	// a non-zero status is returned as is with code, and the batch is not
	// applied. applyFirst runs the batch first and then fails, as a server
	// that applied the batch and lost the response would.
	BatchHook func() (status, code int, applyFirst bool)
	// SettingHook, when set, answers a zone setting PATCH the same way.
	SettingHook func(id string) (status, code int, applyFirst bool)
	// AccessHook, when set, answers an Access POST or PUT the same way.
	AccessHook func(method, path string) (status, code int, applyFirst bool)
	// TokensStatus, when set, answers the service token list with it.
	TokensStatus int
	// R2Hook, when set, answers an R2 write the same way as AccessHook.
	R2Hook func(method, path string) (status, code int, applyFirst bool)
	// R2ReadHook, when set, answers an R2 read with status and code when
	// status is not zero. path is what follows r2/buckets/ (empty for the
	// list); jurisdiction is the one the request names.
	R2ReadHook func(path, jurisdiction string) (status, code int)
	// D1Hook, when set, answers a D1 write the same way as AccessHook.
	D1Hook func(method, path string) (status, code int, applyFirst bool)
	// D1HookMessage, when set, is the message of D1Hook's failures, such as
	// one that names an ID, as some API messages do.
	D1HookMessage string
	// D1ReadHook, when set, answers a D1 read with status and code when
	// status is not zero. path is what follows d1/database/ (empty for the
	// list).
	D1ReadHook func(path string) (status, code int)
	// D1Limit is how many databases an account can hold; zero means 10,
	// the Free plan's limit.
	D1Limit int
	// WorkerHook, when set, answers a Workers, route or custom domain
	// write the same way as AccessHook.
	WorkerHook func(method, path string) (status, code int, applyFirst bool)
	// WorkerReadHook, when set, answers a Workers, route or custom domain
	// read with status and code when status is not zero. path is the
	// request path without its leading slash.
	WorkerReadHook func(path string) (status, code int)
	// ResponseHook, when set, may change the result of a successful write
	// response before it is sent: the write is stored as the fake runs
	// it, and the response says otherwise, as one that does not match what
	// was sent would. path is the request path without its leading slash;
	// result is the decoded result, changed in place, and may be a map or
	// a list. It stands in for an API that answers with something other
	// than what it stored, which tests use to check that every write is
	// read back.
	ResponseHook func(method, path string, result any)

	accessByAccount map[string]*Access
	tunnelConfigs   map[string]*tunnelConfig
	r2              map[string]map[string]*R2Bucket   // by account ID, then jurisdiction/name
	d1              map[string]map[string]*D1Database // by account ID, then name
	workers         map[string]*workerState           // by account ID
	routes          map[string][]*fakeRoute           // by zone ID
	bodies          []map[string]any
	clock           int
	pendingAfter    int
	pendingCode     int

	server *httptest.Server
}

// Zone is a zone and its records.
type Zone struct {
	ID          string
	Name        string
	AccountID   string
	AccountName string
	Plan        string
	Records     []Record
	// Settings are the zone's settings by ID, set to what a new Free zone
	// reads by AddZone.
	Settings map[string]Setting

	// staleTotal is the total_count the records list reports after a
	// write: the count before it. The real API reports a count that lags
	// the records by seconds; the fake keeps it
	// stale until the next write, so code that trusts it fails here too.
	staleTotal *int
}

// Record is a DNS record as the API stores it.
type Record struct {
	ID       string  `json:"id"`
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Content  string  `json:"content"`
	TTL      int     `json:"ttl"`
	Proxied  bool    `json:"proxied"`
	Comment  *string `json:"comment"`
	Priority *int    `json:"priority,omitempty"`
	Meta     Meta    `json:"meta"`
}

// Setting is a zone setting. Values are strings: every setting cf-infra
// manages has a string value.
type Setting struct {
	Value    string
	Editable bool
	// Raw, when set, is what a read shows as the value instead of Value:
	// a setting whose value is not a string, as some of the API's are.
	Raw any
}

// Meta is a record's meta.
type Meta struct {
	ReadOnly bool   `json:"read_only,omitempty"`
	R2Bucket string `json:"r2_bucket,omitempty"`
}

// Tunnel is a Tunnel.
type Tunnel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ConfigSrc string `json:"config_src"`
}

// New starts a fake. It is closed when the test ends, and the test fails
// if any request was unknown.
func New(t testing.TB) *Fake {
	f := NewDetached()
	f.server = httptest.NewServer(f.Handler())
	t.Cleanup(func() {
		f.server.Close()
		if u := f.Unknown(); len(u) > 0 {
			t.Errorf("the fake got requests it does not know: %v", u)
		}
	})
	return f
}

// NewDetached returns a fake that no test owns, for a program that serves
// it on a server of its own, such as the one the demo recordings run.
func NewDetached() *Fake {
	return &Fake{tunnels: map[string][]Tunnel{}}
}

// Handler serves the fake's API.
func (f *Fake) Handler() http.Handler { return http.HandlerFunc(f.serve) }

// URL is the base URL to point the client at.
func (f *Fake) URL() string { return f.server.URL + "/" }

// AddZone adds a zone and returns it.
func (f *Fake) AddZone(name, accountName string) *Zone {
	f.mu.Lock()
	defer f.mu.Unlock()
	z := &Zone{ID: f.id("zone"), Name: name, AccountID: "acc-" + accountName, AccountName: accountName, Plan: "free", Settings: map[string]Setting{}}
	for id, v := range newZoneSettings {
		z.Settings[id] = Setting{Value: v, Editable: true}
	}
	f.zones = append(f.zones, z)
	return z
}

// AddTunnel adds a Tunnel to an account.
func (f *Fake) AddTunnel(accountID, name string) Tunnel {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := Tunnel{ID: f.id("tunnel"), Name: name, ConfigSrc: "cloudflare"}
	f.tunnels[accountID] = append(f.tunnels[accountID], t)
	return t
}

// AddRecord stores r in the zone as given (no normalization) and returns
// its ID.
func (f *Fake) AddRecord(z *Zone, r Record) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.ID == "" {
		r.ID = f.id("rec")
	}
	if r.TTL == 0 {
		r.TTL = 1
	}
	z.Records = append(z.Records, r)
	return r.ID
}

// Records returns a copy of the zone's records, sorted by type, name and
// content.
func (f *Fake) Records(z *Zone) []Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]Record(nil), z.Records...)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Content < b.Content
	})
	return out
}

// Unknown returns the requests the fake did not know.
func (f *Fake) Unknown() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unknown...)
}

// Writes returns the write requests the fake received, as "METHOD path".
func (f *Fake) Writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *Fake) id(prefix string) string {
	f.nextID++
	return fmt.Sprintf("%s%04d", prefix, f.nextID)
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ResponseHook != nil && r.Method != http.MethodGet {
		rec := httptest.NewRecorder()
		f.route(rec, r)
		f.rewrite(w, r, rec)
		return
	}
	f.route(w, r)
}

// rewrite sends the recorded response, with its result passed through
// ResponseHook when the write succeeded.
func (f *Fake) rewrite(w http.ResponseWriter, r *http.Request, rec *httptest.ResponseRecorder) {
	body := rec.Body.Bytes()
	var env map[string]any
	if rec.Code < 300 && json.Unmarshal(body, &env) == nil && env["success"] == true {
		res := env["result"]
		f.ResponseHook(r.Method, strings.TrimPrefix(r.URL.Path, "/"), res)
		env["result"] = res
		body, _ = json.Marshal(env)
	}
	maps.Copy(w.Header(), rec.Header())
	w.WriteHeader(rec.Code)
	_, _ = w.Write(body)
}

func (f *Fake) route(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if r.Method != http.MethodGet {
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	}
	if f.serveAccess(w, r, parts) || f.serveTunnelCreate(w, r, parts) || f.serveTunnelConfig(w, r, parts) || f.serveR2(w, r, parts) || f.serveD1(w, r, parts) || f.serveWorkers(w, r, parts) {
		return
	}
	switch {
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "accounts":
		seen := map[string]bool{}
		var items []any
		for _, z := range f.zones {
			if !seen[z.AccountID] {
				seen[z.AccountID] = true
				items = append(items, map[string]any{"id": z.AccountID, "name": z.AccountName})
			}
		}
		page(w, r, items, len(items))
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "zones":
		var items []any
		for _, z := range f.zones {
			items = append(items, map[string]any{
				"id": z.ID, "name": z.Name, "status": "active",
				"account": map[string]any{"id": z.AccountID, "name": z.AccountName},
				"plan":    map[string]any{"legacy_id": z.Plan},
			})
		}
		page(w, r, items, len(items))
	case len(parts) == 3 && parts[0] == "zones" && parts[2] == "dns_records" && r.Method == http.MethodGet:
		z := f.zone(parts[1])
		if z == nil {
			fail(w, http.StatusNotFound, 7003, "Could not route to /zones/"+parts[1])
			return
		}
		var items []any
		for _, rec := range z.Records {
			items = append(items, rec)
		}
		total := len(items)
		if z.staleTotal != nil {
			total = *z.staleTotal
		}
		page(w, r, items, total)
	case len(parts) == 4 && parts[0] == "zones" && parts[2] == "dns_records" && parts[3] == "batch" && r.Method == http.MethodPost:
		z := f.zone(parts[1])
		if z == nil {
			fail(w, http.StatusNotFound, 7003, "Could not route to /zones/"+parts[1])
			return
		}
		f.batch(w, r, z)
	case len(parts) == 3 && parts[0] == "zones" && parts[2] == "settings" && r.Method == http.MethodGet:
		z := f.zone(parts[1])
		if z == nil {
			fail(w, http.StatusNotFound, 7003, "Could not route to /zones/"+parts[1])
			return
		}
		// One response without result_info, as the API answers.
		var items []any
		for _, id := range sortedSettingIDs(z) {
			items = append(items, settingJSON(id, z.Settings[id]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": items})
	case len(parts) == 4 && parts[0] == "zones" && parts[2] == "settings" && r.Method == http.MethodPatch:
		z := f.zone(parts[1])
		if z == nil {
			fail(w, http.StatusNotFound, 7003, "Could not route to /zones/"+parts[1])
			return
		}
		f.patchSetting(w, r, z, parts[3])
	case len(parts) == 3 && parts[0] == "accounts" && parts[2] == "cfd_tunnel" && r.Method == http.MethodGet:
		var items []any
		for _, t := range f.tunnels[parts[1]] {
			items = append(items, t)
		}
		page(w, r, items, len(items))
	default:
		f.unknown = append(f.unknown, r.Method+" "+r.URL.String())
		fail(w, http.StatusNotFound, 7000, "No route for that URI")
	}
}

func (f *Fake) zone(id string) *Zone {
	for _, z := range f.zones {
		if z.ID == id {
			return z
		}
	}
	return nil
}

// page answers a list request with one page of items. total is what
// result_info reports as total_count; the DNS records list passes a stale
// one, as the real API does right after a write.
func page(w http.ResponseWriter, r *http.Request, items []any, total int) {
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if p < 1 {
		p = 1
	}
	if per < 1 {
		per = 20
	}
	start := min((p-1)*per, len(items))
	end := min(start+per, len(items))
	pageItems := items[start:end]
	if pageItems == nil {
		pageItems = []any{}
	}
	pages := (total + per - 1) / per
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "errors": []any{}, "messages": []any{},
		"result": pageItems,
		"result_info": map[string]any{
			"page": p, "per_page": per, "count": len(pageItems),
			"total_count": total, "total_pages": pages,
		},
	})
}

func fail(w http.ResponseWriter, status, code int, msg string) {
	writeJSON(w, status, map[string]any{
		"success": false, "messages": []any{}, "result": nil,
		"errors": []any{map[string]any{"code": code, "message": msg}},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ---- DNS batch ----

type fields struct {
	ID       string  `json:"id"`
	Type     *string `json:"type"`
	Name     *string `json:"name"`
	Content  *string `json:"content"`
	TTL      *int    `json:"ttl"`
	Proxied  *bool   `json:"proxied"`
	Comment  *string `json:"comment"`
	Priority *int    `json:"priority"`
}

type batchReq struct {
	Deletes []fields `json:"deletes"`
	Patches []fields `json:"patches"`
	Posts   []fields `json:"posts"`
	Puts    []fields `json:"puts"`
}

type apiErr struct {
	status, code int
	msg          string
}

// batchLimit is the most operations one batch accepts.
const batchLimit = 200

func (f *Fake) batch(w http.ResponseWriter, r *http.Request, z *Zone) {
	body, _ := io.ReadAll(r.Body)
	var req batchReq
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, 1004, "invalid batch body: "+err.Error())
		return
	}
	applyFirst := false
	if f.BatchHook != nil {
		status, code, first := f.BatchHook()
		if status != 0 && !first {
			fail(w, status, code, "injected failure")
			return
		}
		applyFirst = first && status != 0
		if applyFirst {
			defer fail(w, status, code, "injected failure after applying")
		}
	}
	if len(req.Puts) > 0 {
		f.unknown = append(f.unknown, "batch puts are not used by cf-infra")
	}
	if n := len(req.Deletes) + len(req.Patches) + len(req.Posts) + len(req.Puts); n > batchLimit {
		fail(w, http.StatusBadRequest, 1057, fmt.Sprintf("batch has %d operations, the limit is %d", n, batchLimit))
		return
	}
	// The batch runs on a copy, and is stored only if every operation and
	// the resulting state are valid: a batch is atomic.
	state := append([]Record(nil), z.Records...)
	var res struct {
		Deletes []Record `json:"deletes"`
		Patches []Record `json:"patches"`
		Posts   []Record `json:"posts"`
	}
	find := func(id string) int {
		for i, rec := range state {
			if rec.ID == id {
				return i
			}
		}
		return -1
	}
	reject := func(e apiErr) {
		if !applyFirst {
			fail(w, e.status, e.code, e.msg)
		}
	}
	for _, d := range req.Deletes {
		i := find(d.ID)
		if i < 0 {
			reject(apiErr{http.StatusBadRequest, 81044, "Record does not exist."})
			return
		}
		res.Deletes = append(res.Deletes, state[i])
		state = append(state[:i], state[i+1:]...)
	}
	for _, p := range req.Patches {
		i := find(p.ID)
		if i < 0 {
			reject(apiErr{http.StatusBadRequest, 81044, "Record does not exist."})
			return
		}
		rec, e := update(z, state[i], p)
		if e != nil {
			reject(*e)
			return
		}
		state[i] = rec
		res.Patches = append(res.Patches, rec)
	}
	for _, p := range req.Posts {
		if p.Type == nil || p.Name == nil || p.Content == nil {
			reject(apiErr{http.StatusBadRequest, 9000, "type, name and content are required"})
			return
		}
		rec, e := update(z, Record{ID: f.id("rec"), Type: *p.Type, TTL: 1}, p)
		if e != nil {
			reject(*e)
			return
		}
		state = append(state, rec)
		res.Posts = append(res.Posts, rec)
	}
	if e := checkState(state); e != nil {
		reject(*e)
		return
	}
	before := len(z.Records)
	z.staleTotal = &before
	z.Records = state
	if !applyFirst {
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": res})
	}
}

// update applies the fields of a patch or post to rec, the way the API
// stores them.
func update(z *Zone, rec Record, p fields) (Record, *apiErr) {
	if p.Type != nil && *p.Type != rec.Type {
		return rec, &apiErr{http.StatusBadRequest, 9000, "changing a record's type is not supported by the fake"}
	}
	if rec.Meta.ReadOnly {
		return rec, &apiErr{http.StatusBadRequest, 9000, "the record is read only"}
	}
	if p.Name != nil {
		rec.Name = storedName(z.Name, *p.Name)
	}
	if p.Content != nil {
		c, ok := storedContent(rec.Type, *p.Content)
		if !ok {
			return rec, &apiErr{http.StatusBadRequest, 9005, "Content for " + rec.Type + " record is invalid."}
		}
		rec.Content = c
	}
	if p.TTL != nil {
		rec.TTL = *p.TTL
	}
	if p.Proxied != nil {
		rec.Proxied = *p.Proxied
	}
	if p.Comment != nil {
		c := *p.Comment
		rec.Comment = &c
	}
	if p.Priority != nil {
		v := *p.Priority
		rec.Priority = &v
	}
	if rec.Type == "MX" && rec.Priority == nil {
		return rec, &apiErr{http.StatusBadRequest, 9000, "MX records need a priority"}
	}
	// A proxied record's TTL is stored as automatic, whatever is sent,
	// without an error.
	if rec.Proxied {
		rec.TTL = 1
	}
	return rec, nil
}

// storedName: lowercase, no trailing dot, relative names completed with the
// zone.
func storedName(zone, name string) string {
	n := strings.TrimSuffix(strings.ToLower(name), ".")
	if n == "@" || n == zone {
		return zone
	}
	if strings.HasSuffix(n, "."+zone) {
		return n
	}
	return n + "." + zone
}

// storedContent: IP addresses checked and IPv6 compressed, hostnames
// lowercase without a trailing dot, TXT as sent.
func storedContent(t, c string) (string, bool) {
	switch t {
	case "A", "AAAA":
		a, err := netip.ParseAddr(c)
		if err != nil || (t == "A") != a.Is4() {
			return "", false
		}
		return a.String(), true
	case "CNAME", "MX", "NS":
		// A hostname has no colon: a stand-in content that apply failed
		// to replace is rejected, so that a test sending one fails.
		return strings.TrimSuffix(strings.ToLower(c), "."), c != "" && !strings.Contains(c, ":")
	}
	return c, true
}

// checkState rejects what the API rejects in the state a batch produces: a
// CNAME beside an A, AAAA or another CNAME (81053, 81054), and an identical
// record (81058).
func checkState(state []Record) *apiErr {
	byName := map[string][]Record{}
	for _, r := range state {
		byName[r.Name] = append(byName[r.Name], r)
	}
	for name, rs := range byName {
		seen := map[string]bool{}
		cname, other := 0, false
		for _, r := range rs {
			key := r.Type + "\x00" + r.Content
			if r.Priority != nil {
				key += "\x00" + strconv.Itoa(*r.Priority)
			}
			if seen[key] {
				return &apiErr{http.StatusBadRequest, 81058, "An identical record already exists."}
			}
			seen[key] = true
			switch r.Type {
			case "CNAME":
				cname++
			case "A", "AAAA":
				other = true
			}
		}
		if cname > 1 || (cname == 1 && other) {
			return &apiErr{http.StatusBadRequest, 81053, "An A, AAAA, or CNAME record with that host already exists: " + name}
		}
	}
	return nil
}

// ---- zone settings ----

// newZoneSettings are the values a new Free zone read for the settings the
// fake models. A zone has more settings; the fake keeps those
// cf-infra manages and two it does not, to check they are left alone.
var newZoneSettings = map[string]string{
	"always_online": "off", "always_use_https": "off", "automatic_https_rewrites": "on",
	"browser_check": "on", "email_obfuscation": "on", "http3": "on", "ipv6": "on",
	"min_tls_version": "1.0", "opportunistic_encryption": "on", "security_level": "medium",
	"ssl": "full", "tls_1_3": "on",
	"rocket_loader": "off", "brotli": "on",
}

// freeValues are the values a Free zone accepted for each setting.
// The fake keeps its own copy rather than cf-infra's list (ADR-005).
var freeValues = map[string][]string{
	"min_tls_version": {"1.0", "1.1", "1.2", "1.3"},
	"security_level":  {"essentially_off", "low", "medium", "high", "under_attack"},
	"ssl":             {"off", "flexible", "full", "strict"},
	"tls_1_3":         {"on", "off", "zrt"},
}

// enterpriseOnly are values a Free zone refused, with the code and message
// the API answered.
var enterpriseOnly = map[string]map[string]apiErr{
	"security_level": {"off": {400, 1017, "Security level of off is only available to Enterprise customers"}},
	"ssl":            {"origin_pull": {400, 1053, "Sorry, this SSL option is only for Enterprise customers"}},
}

func sortedSettingIDs(z *Zone) []string {
	ids := make([]string, 0, len(z.Settings))
	for id := range z.Settings {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func settingJSON(id string, s Setting) map[string]any {
	var v any = s.Value
	if s.Raw != nil {
		v = s.Raw
	}
	return map[string]any{"id": id, "value": v, "editable": s.Editable, "modified_on": nil}
}

func (f *Fake) patchSetting(w http.ResponseWriter, r *http.Request, z *Zone, id string) {
	s, ok := z.Settings[id]
	if !ok {
		fail(w, http.StatusNotFound, 1006, "Unrecognized zone setting name")
		return
	}
	var body struct {
		Value *string `json:"value"`
	}
	raw, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(raw, &body); err != nil || body.Value == nil {
		fail(w, http.StatusBadRequest, 1007, "Invalid value for zone setting "+id)
		return
	}
	v := *body.Value
	if e, ok := enterpriseOnly[id][v]; ok {
		fail(w, e.status, e.code, e.msg)
		return
	}
	allowed := freeValues[id]
	if allowed == nil {
		allowed = []string{"on", "off"}
	}
	valid := false
	for _, a := range allowed {
		valid = valid || a == v
	}
	if !valid || !s.Editable {
		fail(w, http.StatusBadRequest, 1007, "Invalid value for zone setting "+id)
		return
	}
	var applyFirst bool
	status, code := 0, 0
	if f.SettingHook != nil {
		status, code, applyFirst = f.SettingHook(id)
	}
	if status != 0 && !applyFirst {
		fail(w, status, code, "injected failure")
		return
	}
	s.Value = v
	z.Settings[id] = s
	if status != 0 {
		fail(w, status, code, "injected failure after the change")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": settingJSON(id, s)})
}

// Setting returns a zone setting's value.
func (f *Fake) Setting(z *Zone, id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return z.Settings[id].Value
}

// SetSetting sets a zone setting as given, without checks.
func (f *Fake) SetSetting(z *Zone, id, value string, editable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	z.Settings[id] = Setting{Value: value, Editable: editable}
}
