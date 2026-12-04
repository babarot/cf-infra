package dns

import (
	"fmt"
	"sort"

	"github.com/babarot/cf-infra/internal/manifest"
)

// MaxBatch is the most operations one DNS batch accepts. A zone whose
// changes do not fit is an error rather than split, so that a zone is
// applied whole or not at all (ADR-003).
const MaxBatch = 200

// Desired is one record a manifest writes, with names and content in their
// stored form and Tunnel references resolved.
type Desired struct {
	Type     string
	Name     string
	Content  string
	TTL      *int
	Proxied  *bool
	Comment  *string
	Priority *int
	// Tunnel is the name of the Tunnel the record points to, for display.
	Tunnel string
}

// Input is what planning a zone needs.
type Input struct {
	Zone    string // the zone's name
	Mode    string // manifest.Additive or manifest.Authoritative
	Ignore  []manifest.IgnoreRule
	Desired []Desired
	Remote  []Record
}

// Plan is the planned change of one zone's records.
type Plan struct {
	Zone   string
	RRsets []RRsetChange
	Batch  Batch
	// Predicted is the zone's records after the batch, from Predict.
	Predicted []Record
	// Errors leave the zone out of the plan: Cloudflare would reject the
	// batch, or a rule would be broken.
	Errors []string
	Notes  []string
}

// HasChanges reports whether the plan sends anything.
func (p *Plan) HasChanges() bool { return p != nil && p.Batch.Len() > 0 }

// Counts returns how many records the plan creates, updates and deletes.
func (p *Plan) Counts() (create, update, del int) {
	return len(p.Batch.Posts), len(p.Batch.Patches), len(p.Batch.Deletes)
}

// RRsetChange is the change of the records of one type and name, for
// display.
type RRsetChange struct {
	Type string
	// Name is relative to the zone, "@" for the apex.
	Name string
	Op   Op
	// Whole is set when the set is deleted because the manifest does not
	// write it and the zone's records are authoritative.
	Whole    bool
	Lines    []Line
	Warnings []string
}

// Op is what happens to a record or a set.
type Op byte

const (
	OpCreate Op = '+'
	OpUpdate Op = '~'
	OpDelete Op = '-'
	OpKeep   Op = '='
)

// Line is one record of a set, for display.
type Line struct {
	Op      Op
	Type    string
	Content string
	// OldContent is set when the content changes in place.
	OldContent string
	// Fields are the other fields that change, or, for a created record,
	// that are written.
	Fields  []FieldChange
	Implied []Implied
	Tunnel  string
}

// FieldChange is one field of a record. Old is empty for a created record.
type FieldChange struct {
	Name     string
	Old, New string
}

// Implied is a change the API makes on its own as a consequence of a
// requested one. The plan shows it before it is applied (ADR-001).
type Implied struct {
	Field    string
	Old, New string
	Reason   string
}

type rrKey struct{ Type, Name string }

// Build plans a zone. It never fails: problems are in Plan.Errors.
func Build(in Input) *Plan {
	p := &Plan{Zone: in.Zone}

	ignored, readOnly, unsupported := 0, 0, 0
	remoteSets := map[rrKey][]Record{}
	var remoteOrder []rrKey
	for _, r := range in.Remote {
		if r.ReadOnly {
			readOnly++
			continue
		}
		if isIgnored(in, r) {
			ignored++
			continue
		}
		// Types a manifest cannot write are not compared: authoritative
		// would delete them with no way to keep them.
		if !manifest.SupportedType(r.Type) {
			unsupported++
			continue
		}
		k := rrKey{r.Type, r.Name}
		if _, ok := remoteSets[k]; !ok {
			remoteOrder = append(remoteOrder, k)
		}
		remoteSets[k] = append(remoteSets[k], r)
	}

	desiredSets := map[rrKey][]Desired{}
	var desiredOrder []rrKey
	for _, d := range in.Desired {
		k := rrKey{d.Type, d.Name}
		if _, ok := desiredSets[k]; !ok {
			desiredOrder = append(desiredOrder, k)
		}
		desiredSets[k] = append(desiredSets[k], d)
	}

	var b Batch
	for _, k := range desiredOrder {
		ch, errs := planSet(in.Zone, k, desiredSets[k], remoteSets[k], &b)
		p.Errors = append(p.Errors, errs...)
		if ch != nil {
			p.RRsets = append(p.RRsets, *ch)
		}
	}
	if in.Mode == manifest.Authoritative {
		sort.SliceStable(remoteOrder, func(i, j int) bool {
			if remoteOrder[i].Name != remoteOrder[j].Name {
				return remoteOrder[i].Name < remoteOrder[j].Name
			}
			return remoteOrder[i].Type < remoteOrder[j].Type
		})
		for _, k := range remoteOrder {
			if _, ok := desiredSets[k]; ok || !manifest.DeletedByAuthoritative(k.Type) {
				continue
			}
			ch := RRsetChange{Type: k.Type, Name: manifest.RelativeName(in.Zone, k.Name), Op: OpDelete, Whole: true}
			for _, r := range remoteSets[k] {
				b.Deletes = append(b.Deletes, r.ID)
				ch.Lines = append(ch.Lines, Line{Op: OpDelete, Type: r.Type, Content: r.Content})
			}
			p.RRsets = append(p.RRsets, ch)
		}
		if ignored > 0 {
			p.Notes = append(p.Notes, fmt.Sprintf("%d %s left alone by ignore", ignored, plural(ignored, "record")))
		}
		if unsupported > 0 {
			p.Notes = append(p.Notes, fmt.Sprintf("%d %s of types cf-infra does not manage %s not compared", unsupported, plural(unsupported, "record"), map[bool]string{true: "is", false: "are"}[unsupported == 1]))
		}
		if readOnly > 0 {
			p.Notes = append(p.Notes, fmt.Sprintf("%d read-only %s not compared", readOnly, pluralVerb(readOnly)))
		}
	}

	p.Batch = b
	p.Predicted = Predict(in.Remote, b)
	if b.Len() > MaxBatch {
		p.Errors = append(p.Errors, fmt.Sprintf("the zone needs %d changes; one DNS batch takes at most %d", b.Len(), MaxBatch))
	}
	p.check(in)
	return p
}

// planSet plans one type and name the manifest writes, appending its
// operations to b.
func planSet(zone string, k rrKey, desired []Desired, remote []Record, b *Batch) (*RRsetChange, []string) {
	ch := &RRsetChange{Type: k.Type, Name: manifest.RelativeName(zone, k.Name)}
	var errs []string
	var changes, keeps []Line

	// 1. Records with equal content are paired; their other fields are
	//    patched.
	//    Records whose priority matches too are paired first, so that two
	//    MX records with one host and different priorities are not swapped.
	used := make([]bool, len(remote))
	pair := make([]int, len(desired))
	for j := range pair {
		pair[j] = -1
	}
	for _, exact := range []bool{true, false} {
		for j, d := range desired {
			if pair[j] >= 0 || (exact && d.Priority == nil) {
				continue
			}
			for i, r := range remote {
				if !used[i] && r.Content == d.Content && (!exact || r.Priority == *d.Priority) {
					pair[j], used[i] = i, true
					break
				}
			}
		}
	}
	var unmatched []Desired
	for j, d := range desired {
		idx := pair[j]
		if idx < 0 {
			unmatched = append(unmatched, d)
			continue
		}
		r := remote[idx]
		f, fields, implied, err := diffFields(r, d)
		if err != "" {
			errs = append(errs, err)
			continue
		}
		if len(fields) == 0 {
			keeps = append(keeps, Line{Op: OpKeep, Type: r.Type, Content: r.Content, Tunnel: d.Tunnel})
			continue
		}
		b.Patches = append(b.Patches, Patch{ID: r.ID, Fields: f})
		changes = append(changes, Line{Op: OpUpdate, Type: r.Type, Content: r.Content, Fields: fields, Implied: implied, Tunnel: d.Tunnel})
	}
	var left []Record
	for i, r := range remote {
		if !used[i] {
			left = append(left, r)
		}
	}

	// 2. One record left on each side: its content changes in place, which
	//    keeps the record's ID and the fields the manifest does not write.
	if len(unmatched) == 1 && len(left) == 1 {
		d, r := unmatched[0], left[0]
		f, fields, implied, err := diffFields(r, d)
		if err != "" {
			errs = append(errs, err)
		} else {
			c := d.Content
			f.Content = &c
			b.Patches = append(b.Patches, Patch{ID: r.ID, Fields: f})
			changes = append(changes, Line{Op: OpUpdate, Type: r.Type, Content: d.Content, OldContent: r.Content, Fields: fields, Implied: implied, Tunnel: d.Tunnel})
		}
		unmatched, left = nil, nil
	}

	// 3. Otherwise the rest is deleted and created.
	var deletes, creates []Line
	for _, r := range left {
		b.Deletes = append(b.Deletes, r.ID)
		deletes = append(deletes, Line{Op: OpDelete, Type: r.Type, Content: r.Content})
	}
	for _, d := range unmatched {
		if d.TTL != nil && *d.TTL != AutoTTL && d.Proxied != nil && *d.Proxied {
			errs = append(errs, proxiedTTLError(zone, d))
			continue
		}
		f := Fields{Type: d.Type, Name: d.Name, TTL: d.TTL, Proxied: d.Proxied, Comment: d.Comment, Priority: d.Priority}
		c := d.Content
		f.Content = &c
		b.Posts = append(b.Posts, f)
		creates = append(creates, Line{Op: OpCreate, Type: d.Type, Content: d.Content, Fields: writtenFields(d), Tunnel: d.Tunnel})
	}

	ch.Lines = append(append(append(append(ch.Lines, changes...), deletes...), creates...), keeps...)
	switch {
	case len(changes)+len(deletes)+len(creates) == 0:
		return nil, errs
	case len(remote) == 0:
		ch.Op = OpCreate
	case len(desired) == 0:
		ch.Op = OpDelete
	default:
		ch.Op = OpUpdate
	}
	return ch, errs
}

// diffFields compares the fields d writes, other than content, with r. It
// returns the fields to send, how they show, what the API changes on its
// own as a result, and an error when the change breaks a rule.
func diffFields(r Record, d Desired) (Fields, []FieldChange, []Implied, string) {
	f := Fields{Type: r.Type}
	var shown []FieldChange
	proxied := r.Proxied
	if d.Proxied != nil {
		proxied = *d.Proxied
	}
	// A TTL other than automatic on a record that stays proxied would be
	// stored as automatic: the manifest would never converge. Turning the
	// proxy off is not cf-infra's to decide when the manifest does not
	// write proxied.
	if proxied && d.TTL != nil && *d.TTL != AutoTTL {
		return f, nil, nil, proxiedTTLError("", d)
	}
	if d.Proxied != nil && *d.Proxied != r.Proxied {
		v := *d.Proxied
		f.Proxied = &v
		shown = append(shown, FieldChange{Name: "proxied", Old: fmt.Sprint(r.Proxied), New: fmt.Sprint(v)})
	}
	if d.TTL != nil && *d.TTL != r.TTL {
		v := *d.TTL
		f.TTL = &v
		shown = append(shown, FieldChange{Name: "ttl", Old: ttlString(r.TTL), New: ttlString(v)})
	}
	if d.Comment != nil && *d.Comment != r.Comment {
		v := *d.Comment
		f.Comment = &v
		shown = append(shown, FieldChange{Name: "comment", Old: quoteOrEmpty(r.Comment), New: quoteOrEmpty(v)})
	}
	if d.Priority != nil && *d.Priority != r.Priority {
		v := *d.Priority
		f.Priority = &v
		shown = append(shown, FieldChange{Name: "priority", Old: fmt.Sprint(r.Priority), New: fmt.Sprint(v)})
	}
	var implied []Implied
	if len(shown) > 0 {
		after := apply(r, f)
		if f.TTL == nil && after.TTL != r.TTL {
			implied = append(implied, Implied{Field: "ttl", Old: ttlString(r.TTL), New: ttlString(after.TTL), Reason: "proxied records use automatic TTL"})
		}
	}
	return f, shown, implied, ""
}

// check applies the conflict rules to the state the plan produces, which
// holds records the manifest does not write too.
func (p *Plan) check(in Input) {
	var keys []manifest.RecordKey
	for _, r := range p.Predicted {
		keys = append(keys, manifest.RecordKey{Type: r.Type, Name: r.Name, Content: r.Content, Priority: r.Priority})
	}
	errs, warns := manifest.CheckConflicts(keys)
	touched := map[string]bool{}
	for _, ch := range p.RRsets {
		if ch.Op != OpDelete {
			n, _ := manifest.FQDN(in.Zone, ch.Name)
			touched[n] = true
		}
	}
	for _, e := range errs {
		if touched[e.Name] || writes(in, e.Name) {
			p.Errors = append(p.Errors, e.Message)
		}
	}
	// A warning shows under the last changed set at its name, so that a
	// state left as it was is not reported on every plan.
	for _, w := range warns {
		if !touched[w.Name] {
			continue
		}
		for i := len(p.RRsets) - 1; i >= 0; i-- {
			if n, _ := manifest.FQDN(in.Zone, p.RRsets[i].Name); n == w.Name && p.RRsets[i].Op != OpDelete {
				p.RRsets[i].Warnings = append(p.RRsets[i].Warnings, w.Message)
				break
			}
		}
	}
}

func writes(in Input, name string) bool {
	for _, d := range in.Desired {
		if d.Name == name {
			return true
		}
	}
	return false
}

func isIgnored(in Input, r Record) bool {
	for _, rule := range in.Ignore {
		if rule.Matches(in.Zone, r.Type, r.Name) {
			return true
		}
	}
	return false
}

func writtenFields(d Desired) []FieldChange {
	var out []FieldChange
	if d.Proxied != nil {
		out = append(out, FieldChange{Name: "proxied", New: fmt.Sprint(*d.Proxied)})
	}
	if d.TTL != nil {
		out = append(out, FieldChange{Name: "ttl", New: ttlString(*d.TTL)})
	}
	if d.Priority != nil {
		out = append(out, FieldChange{Name: "priority", New: fmt.Sprint(*d.Priority)})
	}
	if d.Comment != nil {
		out = append(out, FieldChange{Name: "comment", New: quoteOrEmpty(*d.Comment)})
	}
	return out
}

func proxiedTTLError(_ string, d Desired) string {
	return fmt.Sprintf("%s %s: ttl %d on a proxied record would be stored as automatic; write ttl: 1, or proxied: false", d.Type, d.Name, *d.TTL)
}

func ttlString(ttl int) string {
	if ttl == AutoTTL {
		return "auto"
	}
	return fmt.Sprint(ttl)
}

func quoteOrEmpty(s string) string { return fmt.Sprintf("%q", s) }

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func pluralVerb(n int) string {
	if n == 1 {
		return "record is"
	}
	return "records are"
}
