package r2

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/babarot/cf-infra/internal/manifest"
)

// State is a bucket's configuration as plan read it, or as a new bucket
// has it. Only what the manifest writes is read; the rest stays nil.
type State struct {
	// CORS is nil when the bucket has no CORS configuration.
	CORS      []any
	Lifecycle []any
	// ManagedDomain says whether r2.dev is enabled; nil when not read.
	ManagedDomain *bool
	// CustomDomains is what plan read of the custom domains, when the
	// manifest writes them.
	CustomDomains []CustomDomain
}

// Predicted is the state of a bucket right after its creation, as
// measured: no CORS, the default lifecycle rule only, r2.dev disabled.
func Predicted() State {
	off := false
	return State{Lifecycle: []any{defaultRule()}, ManagedDomain: &off}
}

// Line is one line of a planned change. A field has Op "+" or "~", Old
// and New; a collection has Rules.
type Line struct {
	Op       string
	Key      string
	Old, New string
	// Note is shown after the line.
	Note  string
	Rules []RuleLine
}

// RuleLine is one rule of a collection: "=" kept, "+" added, "-" removed,
// "~" changed in place (a lifecycle rule of the same id) or moved (a CORS
// rule in a new order).
type RuleLine struct {
	Op string
	// ID names a lifecycle rule; empty for CORS rules.
	ID       string
	Old, New string
	Note     string
}

// Plan is the planned change of one bucket.
type Plan struct {
	Name         string
	Jurisdiction string
	Create       bool
	// LocationHint is sent with the creation; empty for none.
	LocationHint string
	// Before is what plan read, or Predicted for a bucket it creates. Each
	// write compares it with a read made just before sending.
	Before State
	// CORS, Lifecycle and ManagedDomain are what to send, in the API's
	// form; nil when nothing is sent. An empty CORS deletes the
	// configuration.
	CORS          *[]any
	Lifecycle     *[]any
	ManagedDomain *bool
	// Domains are the custom domains to delete, change and attach, in the
	// order the plan shows them.
	Domains []DomainChange
	Lines   []Line
	Errors  []string
}

// Zone is the zone a custom domain is attached in.
type Zone struct {
	ID, Name string
}

// DomainInfo is what plan found for a custom domain it would attach: its
// zone, or why it cannot be attached.
type DomainInfo struct {
	Zone Zone
	// Err says why the zone or the hostname's records cannot be read.
	Err string
	// Collision describes what the hostname has that the attach would
	// collide with; "" for nothing.
	Collision string
}

// DomainChange is a custom domain plan attaches ("+"), changes ("~") or
// detaches ("-"). Enabled and MinTLS are what is sent; nil for what is
// not.
type DomainChange struct {
	Op      string
	Domain  string
	Zone    Zone
	Enabled *bool
	MinTLS  *string
	// Old is the custom domain as read, for a change or a detach.
	Old CustomDomain
}

// DomainStep names the write of a custom domain.
func DomainStep(domain string) string { return "custom_domain " + domain }

// Input is what Build compares.
type Input struct {
	Name         string
	Jurisdiction string
	Spec         manifest.R2BucketSpec
	// Bucket is the bucket as read; nil when it does not exist in the
	// jurisdiction and plan creates it.
	Bucket *Bucket
	// Remote holds what was read of the bucket's configuration: the
	// collections the manifest writes, and r2.dev.
	Remote State
	// AuthoritativeDomains says the custom domains not written are
	// detached.
	AuthoritativeDomains bool
	// DomainInfo holds, for each custom domain the bucket does not have,
	// what plan found of its zone and records.
	DomainInfo map[string]DomainInfo
}

// Build compares a manifest with the bucket.
func Build(in Input) *Plan {
	p := &Plan{Name: in.Name, Jurisdiction: in.Jurisdiction}
	s := in.Spec
	if in.Bucket == nil {
		p.Create = true
		p.Before = Predicted()
		if s.LocationHint != nil {
			p.LocationHint = *s.LocationHint
		}
		if in.Jurisdiction != Default {
			p.Lines = append(p.Lines, Line{Op: "+", Key: "jurisdiction", New: in.Jurisdiction})
		}
		if p.LocationHint != "" {
			p.Lines = append(p.Lines, Line{Op: "+", Key: "location_hint", New: p.LocationHint})
		}
	} else {
		p.Before = in.Remote
		if j := in.Bucket.Jurisdiction; j != "" && j != in.Jurisdiction {
			p.Errors = append(p.Errors, fmt.Sprintf("bucket %s was read in jurisdiction %s, but the API says it is in %s", in.Name, in.Jurisdiction, j))
		}
		if s.LocationHint != nil && !strings.EqualFold(*s.LocationHint, in.Bucket.Location) {
			// A bucket is not always placed where its hint says, and its
			// location cannot change: the manifest follows the bucket.
			p.Errors = append(p.Errors, fmt.Sprintf("location_hint is %s, but bucket %s is in %s, and a bucket's location cannot change; set location_hint to %s",
				*s.LocationHint, in.Name, in.Bucket.Location, strings.ToLower(in.Bucket.Location)))
		}
	}
	if s.ManagedDomain != nil && s.ManagedDomain.Enabled != nil {
		want := *s.ManagedDomain.Enabled
		if p.Before.ManagedDomain == nil || *p.Before.ManagedDomain != want {
			p.ManagedDomain = &want
			l := Line{Op: "~", Key: "managed_domain.enabled", New: strconv.FormatBool(want)}
			if p.Before.ManagedDomain != nil {
				l.Old = strconv.FormatBool(*p.Before.ManagedDomain)
			}
			if p.Create {
				l.Op = "+"
			}
			p.Lines = append(p.Lines, l)
		}
	}
	if s.CORS != nil {
		p.planCORS(CORSRules(*s.CORS))
	}
	if s.Lifecycle != nil {
		p.planLifecycle(LifecycleRules(*s.Lifecycle))
	}
	if s.CustomDomains != nil {
		p.planDomains(*s.CustomDomains, in)
	}
	return p
}

// planDomains compares the written custom domains with the bucket's, each
// by its domain. Enabled and min_tls are compared only when written; a new
// one is attached enabled unless the manifest says otherwise, and the plan
// shows it.
func (p *Plan) planDomains(want []manifest.R2CustomDomain, in Input) {
	remote := map[string]CustomDomain{}
	for _, d := range p.Before.CustomDomains {
		remote[d.Domain] = d
	}
	written := map[string]bool{}
	var changes, attaches []DomainChange
	for _, w := range want {
		written[w.Domain] = true
		if r, ok := remote[w.Domain]; ok {
			c := DomainChange{Op: "~", Domain: w.Domain, Old: r}
			if w.Enabled != nil && *w.Enabled != r.Enabled {
				c.Enabled = w.Enabled
			}
			if w.MinTLS != nil && *w.MinTLS != r.MinTLS {
				c.MinTLS = w.MinTLS
			}
			if c.Enabled != nil || c.MinTLS != nil {
				changes = append(changes, c)
			}
			continue
		}
		info, ok := in.DomainInfo[w.Domain]
		switch {
		case !ok:
			p.Errors = append(p.Errors, fmt.Sprintf("custom domain %s was not looked up", w.Domain))
			continue
		case info.Err != "":
			p.Errors = append(p.Errors, info.Err)
			continue
		case info.Collision != "":
			p.Errors = append(p.Errors, fmt.Sprintf("custom domain %s cannot be attached: the hostname has %s, and cf-infra never asks the API to override a record or take a hostname from another bucket", w.Domain, info.Collision))
			continue
		}
		enabled := true
		if w.Enabled != nil {
			enabled = *w.Enabled
		}
		attaches = append(attaches, DomainChange{Op: "+", Domain: w.Domain, Zone: info.Zone, Enabled: &enabled, MinTLS: w.MinTLS})
	}
	var detaches []DomainChange
	if in.AuthoritativeDomains {
		for _, d := range p.Before.CustomDomains {
			if !written[d.Domain] {
				detaches = append(detaches, DomainChange{Op: "-", Domain: d.Domain, Zone: Zone{ID: d.ZoneID, Name: d.ZoneName}, Old: d})
			}
		}
	}
	p.Domains = append(append(append(p.Domains, detaches...), changes...), attaches...)
}

// planCORS compares the rules as an ordered list: the API keeps the order
// sent.
func (p *Plan) planCORS(want []any) {
	remote := p.Before.CORS
	if keys := unknownKeys(remote, corsSchema); len(keys) > 0 {
		p.Errors = append(p.Errors, unknownError("cors", keys))
		return
	}
	if sameRules(want, remote, false) {
		return
	}
	p.CORS = &want
	l := Line{Op: "~", Key: "cors", Note: "ordered, declared as a whole"}
	if p.Create {
		l.Op = "+"
	}
	if len(want) == 0 {
		l.Note = "the CORS configuration is deleted"
	}
	rc := canonical(remote, false)
	wc := canonical(want, false)
	used := make([]bool, len(rc))
	moved := false
	for i, w := range wc {
		op := "+"
		for j, r := range rc {
			if !used[j] && sameRules([]any{w}, []any{r}, false) {
				used[j] = true
				op = "="
				moved = moved || i != j
				break
			}
		}
		l.Rules = append(l.Rules, RuleLine{Op: op, New: show(w)})
	}
	added := false
	for _, r := range l.Rules {
		added = added || r.Op == "+"
	}
	for j, r := range rc {
		if !used[j] {
			l.Rules = append(l.Rules, RuleLine{Op: "-", Old: show(r)})
			added = true
		}
	}
	// The same rules in another order are a change.
	if !added && moved {
		for i := range l.Rules {
			l.Rules[i].Op = "~"
		}
	}
	p.Lines = append(p.Lines, l)
}

// planLifecycle compares the rules by id: the API sorts them by id, so
// their order is not compared, and the plan shows them in id order.
func (p *Plan) planLifecycle(want []any) {
	remote := p.Before.Lifecycle
	if keys := unknownKeys(remote, lifecycleSchema); len(keys) > 0 {
		p.Errors = append(p.Errors, unknownError("lifecycle", keys))
		return
	}
	if sameRules(want, remote, true) {
		return
	}
	p.Lifecycle = &want
	l := Line{Op: "~", Key: "lifecycle", Note: "declared as a whole, by id"}
	if p.Create {
		l.Op = "+"
	}
	byID := func(rules []any) map[string]any {
		m := map[string]any{}
		for _, r := range canonical(rules, true) {
			m[ruleID(r)] = r
		}
		return m
	}
	rm, wm := byID(remote), byID(want)
	ids := map[string]bool{}
	for id := range rm {
		ids[id] = true
	}
	for id := range wm {
		ids[id] = true
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	for _, id := range sorted {
		r, inRemote := rm[id]
		w, inWant := wm[id]
		switch {
		case inRemote && inWant && sameRules([]any{r}, []any{w}, true):
			p.addRule(&l, RuleLine{Op: "=", ID: id, New: showRule(w)})
		case inRemote && inWant:
			p.addRule(&l, RuleLine{Op: "~", ID: id, Old: showRule(r), New: showRule(w)})
		case inWant:
			p.addRule(&l, RuleLine{Op: "+", ID: id, New: showRule(w)})
		default:
			rl := RuleLine{Op: "-", ID: id, Old: showRule(r)}
			if p.Create && id == DefaultRuleID {
				rl.Note = "the API gives a new bucket this rule; the manifest's lifecycle does not keep it"
			}
			p.addRule(&l, rl)
		}
	}
	p.Lines = append(p.Lines, l)
}

func (p *Plan) addRule(l *Line, r RuleLine) { l.Rules = append(l.Rules, r) }

// showRule shows a lifecycle rule without its id, which names it.
func showRule(v any) string {
	m, _ := v.(map[string]any)
	rest := map[string]any{}
	for k, x := range m {
		if k != "id" {
			rest[k] = x
		}
	}
	return show(rest)
}

// unknownError says why a collection the manifest writes cannot be
// planned: sending it whole would drop fields cf-infra does not know,
// without the plan showing them.
func unknownError(key string, fields []string) string {
	return fmt.Sprintf("the bucket's %s rules have fields cf-infra does not know (%s); sending the manifest's rules would drop them, so change them in the dashboard first or leave %s out of the manifest",
		key, strings.Join(fields, ", "), key)
}

// HasChanges reports whether the bucket is created or changed.
func (p *Plan) HasChanges() bool {
	return p != nil && len(p.Errors) == 0 && (p.Create || p.CORS != nil || p.Lifecycle != nil || p.ManagedDomain != nil || len(p.Domains) > 0)
}

// Counts counts the bucket, not its rules: a new bucket is one creation,
// and any change to an existing bucket is one update, however many rules
// it adds, changes or removes. A removed rule is not counted as a
// destruction, which would read as if a bucket were destroyed; the plan's
// lines still show each rule.
func (p *Plan) Counts() (create, update, del int) {
	switch {
	case !p.HasChanges():
		return 0, 0, 0
	case p.Create:
		return 1, 0, 0
	}
	return 0, 1, 0
}
