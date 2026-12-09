package cffake

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
)

// Access holds an account's Access objects in the API's JSON shapes.
type Access struct {
	policies []map[string]any
	apps     []map[string]any
	tokens   []map[string]any
}

func (f *Fake) access(accountID string) *Access {
	if f.accessByAccount == nil {
		f.accessByAccount = map[string]*Access{}
	}
	a := f.accessByAccount[accountID]
	if a == nil {
		a = &Access{}
		f.accessByAccount[accountID] = a
	}
	return a
}

func (f *Fake) stamp() string {
	f.clock++
	return fmt.Sprintf("2026-12-04T00:00:%02dZ", f.clock%60)
}

// AddPolicy stores a policy as given, with an ID and timestamps, and
// returns its ID.
func (f *Fake) AddPolicy(accountID string, p map[string]any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p = copyMap(p)
	id := f.id("pol")
	p["id"] = id
	if _, ok := p["reusable"]; !ok {
		p["reusable"] = true
	}
	p["created_at"], p["updated_at"] = f.stamp(), f.stamp()
	f.access(accountID).policies = append(f.access(accountID).policies, p)
	return id
}

// AddApp stores an application with the defaults the API gives, and
// returns its ID. policies is a list of {id, precedence}.
func (f *Fake) AddApp(accountID string, app map[string]any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	app = withAppDefaults(copyMap(app))
	// Every application the API returns has a type.
	if _, ok := app["type"]; !ok {
		app["type"] = "self_hosted"
	}
	id := f.id("app")
	app["id"] = id
	app["aud"] = f.id("aud")
	app["created_at"], app["updated_at"] = f.stamp(), f.stamp()
	f.access(accountID).apps = append(f.access(accountID).apps, app)
	return id
}

// AddServiceToken adds a service token and returns its ID.
func (f *Fake) AddServiceToken(accountID, name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.id("tok")
	f.access(accountID).tokens = append(f.access(accountID).tokens, map[string]any{"id": id, "name": name})
	return id
}

// Policies returns copies of an account's policies.
func (f *Fake) Policies(accountID string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, p := range f.access(accountID).policies {
		out = append(out, copyMap(p))
	}
	return out
}

// Apps returns copies of an account's applications, policies as stored
// ({id, precedence}).
func (f *Fake) Apps(accountID string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, a := range f.access(accountID).apps {
		out = append(out, copyMap(a))
	}
	return out
}

// SetAppField changes a stored application's field, as a change made in
// the dashboard would.
func (f *Fake) SetAppField(accountID, id, key string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.access(accountID).apps {
		if a["id"] == id {
			a[key] = v
			a["updated_at"] = f.stamp()
		}
	}
}

// withAppDefaults fills what the API fills on a self-hosted application
// and rebuilds destinations from the domain when they are missing.
func withAppDefaults(a map[string]any) map[string]any {
	defaults := map[string]any{
		"session_duration": "24h", "app_launcher_visible": true, "auto_redirect_to_identity": false,
		"allowed_idps": []any{}, "enable_binding_cookie": false, "http_only_cookie_attribute": true,
		"options_preflight_bypass": false, "tags": []any{}, "policies": []any{},
	}
	for k, v := range defaults {
		if _, ok := a[k]; !ok {
			a[k] = v
		}
	}
	domain, _ := a["domain"].(string)
	if _, ok := a["destinations"]; !ok {
		a["destinations"] = []any{map[string]any{"type": "public", "uri": domain}}
	}
	if _, ok := a["self_hosted_domains"]; !ok {
		a["self_hosted_domains"] = []any{domain}
	}
	return a
}

func (f *Fake) serveAccess(w http.ResponseWriter, r *http.Request, parts []string) bool {
	// accounts/{id}/access/{policies|apps|service_tokens}[/{id}]
	if len(parts) < 4 || parts[0] != "accounts" || parts[2] != "access" {
		return false
	}
	acc := f.access(parts[1])
	kind := parts[3]
	if kind == "service_tokens" && len(parts) == 4 && r.Method == http.MethodGet {
		if f.TokensStatus != 0 {
			fail(w, f.TokensStatus, 10000, "Authentication error")
			return true
		}
		var items []any
		for _, t := range acc.tokens {
			items = append(items, t)
		}
		page(w, r, items, len(items))
		return true
	}
	var list *[]map[string]any
	switch kind {
	case "policies":
		list = &acc.policies
	case "apps":
		list = &acc.apps
	default:
		return false
	}
	render := func(o map[string]any) map[string]any {
		if kind == "apps" {
			return f.expandApp(acc, o)
		}
		return f.withAppCount(acc, o)
	}
	if len(parts) == 4 {
		switch r.Method {
		case http.MethodGet:
			var items []any
			for _, o := range *list {
				items = append(items, render(o))
			}
			page(w, r, items, len(items))
		case http.MethodPost:
			body, ok := f.readBody(w, r)
			if !ok {
				return true
			}
			if f.hook(w, r) {
				return true
			}
			o := copyMap(body)
			if kind == "policies" {
				// A new policy is reusable, with empty exclude and
				// require.
				o["reusable"] = true
				for _, k := range []string{"exclude", "require"} {
					if _, ok := o[k]; !ok {
						o[k] = []any{}
					}
				}
			} else {
				o = withAppDefaults(o)
				o["aud"] = f.id("aud")
			}
			o["id"] = f.id(map[string]string{"policies": "pol", "apps": "app"}[kind])
			o["created_at"], o["updated_at"] = f.stamp(), f.stamp()
			*list = append(*list, o)
			if f.afterHook(w) {
				return true
			}
			ok200(w, render(o))
		default:
			f.unknown = append(f.unknown, r.Method+" "+r.URL.String())
			fail(w, http.StatusMethodNotAllowed, 10405, "Method not allowed")
		}
		return true
	}
	if len(parts) != 5 {
		return false
	}
	idx := -1
	for i, o := range *list {
		if o["id"] == parts[4] {
			idx = i
		}
	}
	if idx < 0 {
		fail(w, http.StatusNotFound, 12128, "not found")
		return true
	}
	switch r.Method {
	case http.MethodGet:
		ok200(w, render((*list)[idx]))
	case http.MethodPut:
		body, ok := f.readBody(w, r)
		if !ok {
			return true
		}
		old := (*list)[idx]
		o := copyMap(body)
		if kind == "apps" {
			// The old hostname in destinations is refused when the
			// domain changes.
			if d, ok := o["destinations"].([]any); ok && o["domain"] != old["domain"] {
				for _, x := range d {
					if m, _ := x.(map[string]any); m["uri"] == old["domain"] {
						fail(w, http.StatusBadRequest, 12130, "domain not included in destinations")
						return true
					}
				}
			}
			// A PUT replaces the object; fields left out go back to
			// their defaults.
			o = withAppDefaults(o)
			o["aud"] = old["aud"]
		}
		if f.hook(w, r) {
			return true
		}
		// Fields left out of a policy are gone.
		o["id"], o["created_at"], o["updated_at"] = old["id"], old["created_at"], f.stamp()
		if kind == "policies" {
			o["reusable"] = true
		}
		(*list)[idx] = o
		if f.afterHook(w) {
			return true
		}
		ok200(w, render(o))
	default:
		// There is no PATCH.
		f.unknown = append(f.unknown, r.Method+" "+r.URL.String())
		fail(w, http.StatusMethodNotAllowed, 10405, "Method not allowed")
	}
	return true
}

// hook runs AccessHook before a write: a status that does not apply first
// fails the request with nothing changed.
func (f *Fake) hook(w http.ResponseWriter, r *http.Request) bool {
	f.pendingAfter = 0
	if f.AccessHook == nil {
		return false
	}
	status, code, applyFirst := f.AccessHook(r.Method, r.URL.Path)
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

func (f *Fake) afterHook(w http.ResponseWriter) bool {
	if f.pendingAfter == 0 {
		return false
	}
	fail(w, f.pendingAfter, f.pendingCode, "injected failure after the change")
	f.pendingAfter = 0
	return true
}

// expandApp returns an application as the API reads it: policies with
// their contents, in precedence order.
func (f *Fake) expandApp(acc *Access, a map[string]any) map[string]any {
	out := copyMap(a)
	refs, _ := a["policies"].([]any)
	var expanded []map[string]any
	for _, x := range refs {
		m, _ := x.(map[string]any)
		e := map[string]any{"id": m["id"], "precedence": m["precedence"]}
		for _, p := range acc.policies {
			if p["id"] == m["id"] {
				for k, v := range p {
					if _, ok := e[k]; !ok {
						e[k] = v
					}
				}
			}
		}
		expanded = append(expanded, e)
	}
	sort.SliceStable(expanded, func(i, j int) bool {
		a, _ := expanded[i]["precedence"].(float64)
		b, _ := expanded[j]["precedence"].(float64)
		return a < b
	})
	list := make([]any, len(expanded))
	for i, e := range expanded {
		list[i] = e
	}
	out["policies"] = list
	return out
}

func (f *Fake) withAppCount(acc *Access, p map[string]any) map[string]any {
	out := copyMap(p)
	n := 0
	for _, a := range acc.apps {
		refs, _ := a["policies"].([]any)
		for _, x := range refs {
			if m, _ := x.(map[string]any); m["id"] == p["id"] {
				n++
			}
		}
	}
	out["app_count"] = float64(n)
	return out
}

func (f *Fake) readBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	raw, _ := io.ReadAll(r.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		fail(w, http.StatusBadRequest, 10001, "invalid JSON")
		return nil, false
	}
	f.bodies = append(f.bodies, copyMap(m))
	return m, true
}

// AccessBodies returns the bodies of the Access writes the fake received.
func (f *Fake) AccessBodies() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.bodies...)
}

func ok200(w http.ResponseWriter, v any) {
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": v})
}

func copyMap(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// DeleteApp removes an application, as a deletion in the dashboard would.
func (f *Fake) DeleteApp(accountID, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc := f.access(accountID)
	acc.apps = slices.DeleteFunc(acc.apps, func(a map[string]any) bool { return a["id"] == id })
}

// DeletePolicy removes a policy, as a deletion in the dashboard would.
func (f *Fake) DeletePolicy(accountID, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc := f.access(accountID)
	acc.policies = slices.DeleteFunc(acc.policies, func(p map[string]any) bool { return p["id"] == id })
}
