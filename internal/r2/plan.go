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
	Lines         []Line
	Errors        []string
}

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
	return p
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
	return p != nil && len(p.Errors) == 0 && (p.Create || p.CORS != nil || p.Lifecycle != nil || p.ManagedDomain != nil)
}

// Counts returns how many things the plan creates, updates and deletes: a
// new bucket is one creation; otherwise r2.dev is an update, each rule
// added or removed a creation or deletion, a lifecycle rule changed in
// place an update, and a new order of CORS rules one update.
func (p *Plan) Counts() (create, update, del int) {
	if !p.HasChanges() {
		return
	}
	if p.Create {
		return 1, 0, 0
	}
	for _, l := range p.Lines {
		c, u, d := l.counts()
		create, update, del = create+c, update+u, del+d
	}
	return
}

func (l Line) counts() (create, update, del int) {
	if len(l.Rules) == 0 {
		return 0, 1, 0
	}
	reordered := false
	for _, r := range l.Rules {
		switch r.Op {
		case "+":
			create++
		case "-":
			del++
		case "~":
			if r.ID != "" {
				update++
			} else {
				reordered = true
			}
		}
	}
	if reordered {
		update++
	}
	return
}

// Changes returns how many changes the write of key (cors, lifecycle or
// managed_domain.enabled) carries.
func (p *Plan) Changes(key string) int {
	for _, l := range p.Lines {
		if l.Key == key {
			c, u, d := l.counts()
			return c + u + d
		}
	}
	return 0
}
