package cffake

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The R2 behavior below was measured against the real API:
//   - a bucket is named by its jurisdiction and name, and the same name can
//     exist in several jurisdictions; every call names the jurisdiction in
//     the cf-r2-jurisdiction header, and none means default;
//   - fedramp answers Access Denied (10003) to everything on this account;
//   - a bucket that does not exist in the jurisdiction read is 10006;
//   - the list holds names and creation dates only;
//   - a location reads back in upper case; a bucket in eu without a hint is
//     in EEUR;
//   - a new bucket has one lifecycle rule, "Default Multipart Abort Rule";
//   - a bucket without CORS answers 10059; PUT replaces the CORS rules
//     whole and keeps their order; DELETE removes them;
//   - PUT replaces the lifecycle rules whole, sorts them by id, returns a
//     date with milliseconds (.000Z), and rejects a rule without
//     conditions (10040);
//   - r2.dev is switched with {"enabled": bool};
//   - a custom domain is attached with POST domains/custom, which adds a
//     read-only, proxied CNAME to public.r2.dev with meta.r2_bucket (the
//     name, prefixed with "eu_" for a bucket in eu), and
//     answers with the fields sent; a hostname that is a custom domain
//     already is refused (409, 10052), and one with an A, AAAA or CNAME
//     record (409, 10056); PUT domains/custom/{domain} changes the fields
//     sent; DELETE removes the domain and its record, and answers 200 even
//     for a domain the bucket does not have.

// R2Bucket is a bucket in the fake, in the API's JSON shapes.
type R2Bucket struct {
	Name         string
	Jurisdiction string
	Location     string
	// CORS is nil when the bucket has no CORS configuration.
	CORS          []any
	Lifecycle     []any
	ManagedDomain bool
	// CustomDomains are the custom domains attached to the bucket.
	CustomDomains []R2CustomDomain
	id            string
	created       string
}

// R2CustomDomain is a bucket's custom domain. MinTLS is empty when none
// was set.
type R2CustomDomain struct {
	Domain   string
	Enabled  bool
	MinTLS   string
	ZoneID   string
	recordID string
}

// AddR2CustomDomain attaches a custom domain to a bucket as the API does,
// with its read-only CNAME in the zone.
func (f *Fake) AddR2CustomDomain(accountID, key string, z *Zone, domain string, enabled bool, minTLS string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.r2Buckets(accountID)[key]
	f.attachR2(b, z, domain, enabled, minTLS)
}

func (f *Fake) attachR2(b *R2Bucket, z *Zone, domain string, enabled bool, minTLS string) {
	recID := f.id("rec")
	meta := b.Name
	if b.Jurisdiction != "" && b.Jurisdiction != "default" {
		meta = b.Jurisdiction + "_" + b.Name
	}
	z.Records = append(z.Records, Record{ID: recID, Type: "CNAME", Name: domain, Content: "public.r2.dev", TTL: 1, Proxied: true, Meta: Meta{ReadOnly: true, R2Bucket: meta}})
	b.CustomDomains = append(b.CustomDomains, R2CustomDomain{Domain: domain, Enabled: enabled, MinTLS: minTLS, ZoneID: z.ID, recordID: recID})
}

// r2DomainInUse reports whether a hostname is a custom domain of any bucket.
func (f *Fake) r2DomainInUse(domain string) bool {
	for _, buckets := range f.r2 {
		for _, b := range buckets {
			for _, d := range b.CustomDomains {
				if d.Domain == domain {
					return true
				}
			}
		}
	}
	return false
}

func (b *R2Bucket) copy() R2Bucket {
	c := *b
	c.CORS = copyList(b.CORS)
	c.Lifecycle = copyList(b.Lifecycle)
	c.CustomDomains = append([]R2CustomDomain(nil), b.CustomDomains...)
	return c
}

func copyList(l []any) []any {
	if l == nil {
		return nil
	}
	b, _ := json.Marshal(l)
	var out []any
	_ = json.Unmarshal(b, &out)
	return out
}

func (f *Fake) r2Buckets(accountID string) map[string]*R2Bucket {
	if f.r2 == nil {
		f.r2 = map[string]map[string]*R2Bucket{}
	}
	m := f.r2[accountID]
	if m == nil {
		m = map[string]*R2Bucket{}
		f.r2[accountID] = m
	}
	return m
}

func r2Key(jurisdiction, name string) string { return jurisdiction + "/" + name }

// newR2Bucket is a bucket as the API creates it.
func (f *Fake) newR2Bucket(jurisdiction, name, location string) *R2Bucket {
	return &R2Bucket{
		Name: name, Jurisdiction: jurisdiction, Location: location,
		Lifecycle: []any{map[string]any{
			"id": "Default Multipart Abort Rule", "enabled": true, "conditions": map[string]any{},
			"abortMultipartUploadsTransition": map[string]any{"condition": map[string]any{"maxAge": float64(604800), "type": "Age"}},
		}},
		id: f.id("bucket"), created: f.stamp(),
	}
}

// AddR2Bucket adds a bucket as the API creates it, with the default
// lifecycle rule, and returns its key for the other R2 helpers. location
// is stored as given.
func (f *Fake) AddR2Bucket(accountID, jurisdiction, name, location string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.r2Buckets(accountID)[r2Key(jurisdiction, name)] = f.newR2Bucket(jurisdiction, name, location)
	return r2Key(jurisdiction, name)
}

// UpdateR2Bucket changes a stored bucket as given, without checks, as a
// change made in the dashboard would.
func (f *Fake) UpdateR2Bucket(accountID, key string, change func(b *R2Bucket)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.r2Buckets(accountID)[key]; b != nil {
		change(b)
	}
}

// R2Bucket returns a copy of a stored bucket.
func (f *Fake) R2Bucket(accountID, key string) (R2Bucket, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.r2Buckets(accountID)[key]
	if b == nil {
		return R2Bucket{}, false
	}
	return b.copy(), true
}

// R2BucketKeys returns the keys of an account's buckets, sorted.
func (f *Fake) R2BucketKeys(accountID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for k := range f.r2Buckets(accountID) {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// serveR2 answers accounts/{id}/r2/buckets and what is under it.
func (f *Fake) serveR2(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) < 4 || parts[0] != "accounts" || parts[2] != "r2" || parts[3] != "buckets" {
		return false
	}
	accountID := parts[1]
	j := r.Header.Get("cf-r2-jurisdiction")
	if j == "" {
		j = "default"
	}
	rest := strings.Join(parts[4:], "/")
	if r.Method == http.MethodGet && f.R2ReadHook != nil {
		if status, code := f.R2ReadHook(rest, j); status != 0 {
			fail(w, status, code, "injected failure")
			return true
		}
	}
	switch j {
	case "default", "eu":
	case "fedramp":
		fail(w, http.StatusForbidden, 10003, "Access Denied")
		return true
	default:
		fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
		return true
	}
	buckets := f.r2Buckets(accountID)
	if len(parts) == 4 {
		switch r.Method {
		case http.MethodGet:
			f.listR2(w, r, buckets, j)
		case http.MethodPost:
			f.createR2(w, r, buckets, j)
		default:
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			fail(w, http.StatusMethodNotAllowed, 10405, "Method not allowed")
		}
		return true
	}
	b := buckets[r2Key(j, parts[4])]
	if b == nil {
		fail(w, http.StatusNotFound, 10006, "The specified bucket does not exist.")
		return true
	}
	sub := strings.Join(parts[5:], "/")
	switch {
	case sub == "" && r.Method == http.MethodGet:
		ok200(w, bucketJSON(b))
	case sub == "cors" && r.Method == http.MethodGet:
		if b.CORS == nil {
			fail(w, http.StatusNotFound, 10059, "The CORS configuration does not exist.")
			return true
		}
		ok200(w, map[string]any{"rules": copyList(b.CORS)})
	case sub == "cors" && r.Method == http.MethodPut:
		body, ok := f.readR2Body(w, r)
		if !ok {
			return true
		}
		rules, isList := body["rules"].([]any)
		if !isList {
			fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
			return true
		}
		if f.r2Hook(w, r) {
			return true
		}
		b.CORS = copyList(rules)
		if f.afterHook(w) {
			return true
		}
		ok200(w, map[string]any{})
	case sub == "cors" && r.Method == http.MethodDelete:
		if f.r2Hook(w, r) {
			return true
		}
		b.CORS = nil
		if f.afterHook(w) {
			return true
		}
		ok200(w, map[string]any{})
	case sub == "lifecycle" && r.Method == http.MethodGet:
		ok200(w, map[string]any{"rules": copyList(b.Lifecycle)})
	case sub == "lifecycle" && r.Method == http.MethodPut:
		body, ok := f.readR2Body(w, r)
		if !ok {
			return true
		}
		rules, isList := body["rules"].([]any)
		if !isList {
			fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
			return true
		}
		for _, x := range rules {
			m, _ := x.(map[string]any)
			if _, has := m["conditions"]; !has {
				fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
				return true
			}
		}
		if f.r2Hook(w, r) {
			return true
		}
		stored := copyList(rules)
		for _, x := range stored {
			withMillis(x)
		}
		sort.SliceStable(stored, func(i, k int) bool { return fakeRuleID(stored[i]) < fakeRuleID(stored[k]) })
		b.Lifecycle = stored
		if f.afterHook(w) {
			return true
		}
		ok200(w, map[string]any{})
	case sub == "domains/managed" && r.Method == http.MethodGet:
		ok200(w, managedJSON(b))
	case sub == "domains/managed" && r.Method == http.MethodPut:
		body, ok := f.readR2Body(w, r)
		if !ok {
			return true
		}
		enabled, isBool := body["enabled"].(bool)
		if !isBool {
			fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
			return true
		}
		if f.r2Hook(w, r) {
			return true
		}
		b.ManagedDomain = enabled
		if f.afterHook(w) {
			return true
		}
		ok200(w, managedJSON(b))
	case sub == "domains/custom" && r.Method == http.MethodGet:
		domains := []any{}
		for _, d := range b.CustomDomains {
			m := map[string]any{"domain": d.Domain, "enabled": d.Enabled,
				"status": map[string]any{"ownership": "pending", "ssl": "pending"}, "zoneId": d.ZoneID}
			if z := f.zone(d.ZoneID); z != nil {
				m["zoneName"] = z.Name
			}
			if d.MinTLS != "" {
				m["minTLS"] = d.MinTLS
			}
			domains = append(domains, m)
		}
		ok200(w, map[string]any{"domains": domains})
	case sub == "domains/custom" && r.Method == http.MethodPost:
		body, ok := f.readR2Body(w, r)
		if !ok {
			return true
		}
		domain, _ := body["domain"].(string)
		zoneID, _ := body["zoneId"].(string)
		enabled, isBool := body["enabled"].(bool)
		minTLS, _ := body["minTLS"].(string)
		z := f.zone(zoneID)
		if domain == "" || z == nil || !isBool {
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
			return true
		}
		if f.r2DomainInUse(domain) {
			fail(w, http.StatusConflict, 10052, "Domain already in use.")
			return true
		}
		for _, rec := range z.Records {
			if rec.Name == domain && (rec.Type == "A" || rec.Type == "AAAA" || rec.Type == "CNAME") {
				fail(w, http.StatusConflict, 10056, "DNS record for this domain already exists on zone.")
				return true
			}
		}
		if f.r2Hook(w, r) {
			return true
		}
		f.attachR2(b, z, domain, enabled, minTLS)
		if f.afterHook(w) {
			return true
		}
		resp := map[string]any{"domain": domain, "enabled": enabled, "zoneId": zoneID}
		if minTLS != "" {
			resp["minTLS"] = minTLS
		}
		ok200(w, resp)
	case strings.HasPrefix(sub, "domains/custom/") && r.Method == http.MethodPut:
		domain := strings.TrimPrefix(sub, "domains/custom/")
		i := slices.IndexFunc(b.CustomDomains, func(d R2CustomDomain) bool { return d.Domain == domain })
		if i < 0 {
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			fail(w, http.StatusNotFound, 10007, "not found")
			return true
		}
		body, ok := f.readR2Body(w, r)
		if !ok {
			return true
		}
		if f.r2Hook(w, r) {
			return true
		}
		resp := map[string]any{"domain": domain}
		if v, isBool := body["enabled"].(bool); isBool {
			b.CustomDomains[i].Enabled = v
			resp["enabled"] = v
		}
		if v, isString := body["minTLS"].(string); isString {
			b.CustomDomains[i].MinTLS = v
			resp["minTLS"] = v
		}
		if f.afterHook(w) {
			return true
		}
		ok200(w, resp)
	case strings.HasPrefix(sub, "domains/custom/") && r.Method == http.MethodDelete:
		domain := strings.TrimPrefix(sub, "domains/custom/")
		if f.r2Hook(w, r) {
			return true
		}
		if i := slices.IndexFunc(b.CustomDomains, func(d R2CustomDomain) bool { return d.Domain == domain }); i >= 0 {
			d := b.CustomDomains[i]
			b.CustomDomains = append(b.CustomDomains[:i], b.CustomDomains[i+1:]...)
			if z := f.zone(d.ZoneID); z != nil {
				z.Records = slices.DeleteFunc(z.Records, func(rec Record) bool { return rec.ID == d.recordID })
			}
		}
		if f.afterHook(w) {
			return true
		}
		ok200(w, map[string]any{"domain": domain})
	default:
		// Buckets are never deleted by cf-infra, so DELETE is unknown here.
		f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
		fail(w, http.StatusMethodNotAllowed, 10405, "Method not allowed")
	}
	return true
}

func bucketJSON(b *R2Bucket) map[string]any {
	return map[string]any{"name": b.Name, "creation_date": b.created, "location": b.Location, "jurisdiction": b.Jurisdiction, "storage_class": "Standard"}
}

func managedJSON(b *R2Bucket) map[string]any {
	return map[string]any{"bucketId": b.id, "domain": "pub-" + b.id + ".r2.dev", "enabled": b.ManagedDomain}
}

// listR2 answers the bucket list of a jurisdiction: names and creation
// dates, in pages chained by a cursor.
func (f *Fake) listR2(w http.ResponseWriter, r *http.Request, buckets map[string]*R2Bucket, j string) {
	var names []string
	for _, b := range buckets {
		if b.Jurisdiction == j {
			names = append(names, b.Name)
		}
	}
	sort.Strings(names)
	per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if per < 1 {
		per = 20
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	start = min(max(start, 0), len(names))
	end := min(start+per, len(names))
	items := []any{}
	for _, n := range names[start:end] {
		items = append(items, map[string]any{"name": n, "creation_date": buckets[r2Key(j, n)].created})
	}
	info := map[string]any{"per_page": per}
	if end < len(names) {
		info["cursor"] = strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "errors": []any{}, "messages": []any{},
		"result": map[string]any{"buckets": items}, "result_info": info})
}

// fakeLocations are the location hints the API accepted.
var fakeLocations = map[string]bool{"apac": true, "eeur": true, "enam": true, "weur": true, "wnam": true, "oc": true}

func (f *Fake) createR2(w http.ResponseWriter, r *http.Request, buckets map[string]*R2Bucket, j string) {
	body, ok := f.readR2Body(w, r)
	if !ok {
		return
	}
	name, _ := body["name"].(string)
	if name == "" {
		fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
		return
	}
	if buckets[r2Key(j, name)] != nil {
		fail(w, http.StatusConflict, 10004, "The bucket you tried to create already exists, and you own it.")
		return
	}
	location := "ENAM"
	if j == "eu" {
		location = "EEUR"
	}
	if h, has := body["locationHint"]; has {
		s, _ := h.(string)
		if !fakeLocations[strings.ToLower(s)] {
			fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
			return
		}
		location = strings.ToUpper(s)
	}
	if f.r2Hook(w, r) {
		return
	}
	b := f.newR2Bucket(j, name, location)
	buckets[r2Key(j, name)] = b
	if f.afterHook(w) {
		return
	}
	ok200(w, bucketJSON(b))
}

// r2Hook runs R2Hook before a write, as hook does for Access.
func (f *Fake) r2Hook(w http.ResponseWriter, r *http.Request) bool {
	f.pendingAfter = 0
	if f.R2Hook == nil {
		return false
	}
	status, code, applyFirst := f.R2Hook(r.Method, r.URL.Path)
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

func (f *Fake) readR2Body(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	raw, _ := io.ReadAll(r.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		fail(w, http.StatusBadRequest, 10040, "The JSON you provided was not well formed.")
		return nil, false
	}
	return m, true
}

// withMillis rewrites every date under a rule the way the API returns it:
// UTC with milliseconds.
func withMillis(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if s, ok := child.(string); ok && k == "date" {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
					x[k] = t.UTC().Format("2006-01-02T15:04:05.000Z")
				}
				continue
			}
			withMillis(child)
		}
	case []any:
		for _, item := range x {
			withMillis(item)
		}
	}
}

func fakeRuleID(v any) string {
	m, _ := v.(map[string]any)
	id, _ := m["id"].(string)
	return id
}

// UpdateR2BucketInHook changes a stored bucket as UpdateR2Bucket does, for
// a hook that runs while the fake is locked (ResponseHook, R2Hook), where
// UpdateR2Bucket would wait for itself.
func (f *Fake) UpdateR2BucketInHook(accountID, key string, change func(b *R2Bucket)) {
	if b := f.r2Buckets(accountID)[key]; b != nil {
		change(b)
	}
}
