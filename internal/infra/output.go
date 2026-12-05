package infra

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/d1"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/tunnel"
	"github.com/babarot/cf-infra/internal/worker"
	"github.com/babarot/cf-infra/internal/write"
)

// Output formats. Markdown is for plan only.
const (
	OutputText     = "text"
	OutputJSON     = "json"
	OutputMarkdown = "markdown"
)

// ValidateOutput returns an error unless format is text or one of formats.
func ValidateOutput(format string, formats ...string) error {
	if format == "" || format == OutputText || slices.Contains(formats, format) {
		return nil
	}
	return fmt.Errorf("invalid output format %q (use %s)", format, strings.Join(append([]string{OutputText}, formats...), ", "))
}

// documentFormatVersion is raised only when a field is removed or changes
// meaning; adding fields keeps it.
const documentFormatVersion = 1

// Document is the machine-readable result of plan or apply. It is the
// output's own shape, converted from each kind's plan, so that the plans
// can change without changing it.
type Document struct {
	FormatVersion int           `json:"format_version"`
	Command       string        `json:"command"`
	Summary       Summary       `json:"summary"`
	Changes       []ChangeEntry `json:"changes"`
	// Warnings are about a planned change; Notes say what plan did not
	// compare. Neither stops apply.
	Warnings []Message `json:"warnings"`
	Notes    []Message `json:"notes"`
	// Errors are targets left out of the plan.
	Errors []Message `json:"errors"`
	API    *APIUsage `json:"api,omitempty"`

	// targets holds the target of each change, so apply's results are
	// matched by target, not by a label two accounts can share.
	targets []*Target
}

// Summary counts what the changes create, update and delete, as the text
// output does. Applied, Failed and Skipped count changes, and are set only
// by apply. A bucket or a database counts as one change, as in Create and
// Update, though each of its writes has an entry with its own status: it
// is applied when all its writes were, and failed otherwise, with each
// write that did not succeed in the document's errors.
type Summary struct {
	Create  int  `json:"create"`
	Update  int  `json:"update"`
	Delete  int  `json:"delete"`
	Applied *int `json:"applied,omitempty"`
	Failed  *int `json:"failed,omitempty"`
	Skipped *int `json:"skipped,omitempty"`
}

// ChangeEntry is one planned change: the records of one type and name, a
// zone setting, an Access policy or application, a Tunnel's ingress, a
// write to an R2 bucket or D1 database, a bucket's custom domain, or a
// Worker's creation, route or custom domain.
// Before and After are the values the plan shows, not API payloads.
type ChangeEntry struct {
	// Target is the manifest target, such as "Zone example.com".
	Target string `json:"target"`
	// Account is the Cloudflare account the target is in.
	Account string `json:"account,omitempty"`
	// Resource is dns_records, zone_setting, access_policy,
	// access_application, tunnel, tunnel_ingress, r2_bucket, r2_custom_domain,
	// d1_database, worker, worker_route or worker_custom_domain.
	Resource string   `json:"resource"`
	Action   string   `json:"action"`
	Name     string   `json:"name"`
	Field    string   `json:"field,omitempty"`
	Before   any      `json:"before,omitempty"`
	After    any      `json:"after,omitempty"`
	Details  []Detail `json:"details,omitempty"`
	// UsedBy lists, for a policy, every application that uses it,
	// including applications no manifest writes (ADR-002).
	UsedBy []UsedBy `json:"used_by,omitempty"`

	// Apply only: applied, failed, unknown, mismatched or skipped.
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Detail is a part of a change: one record of a set, a field, a rule. An
// action of "implied" is a change the API makes on its own, shown before
// it happens (ADR-001); "keep" is a value that stays, shown where order or
// the whole set matters.
type Detail struct {
	Field   string   `json:"field"`
	Action  string   `json:"action"`
	Before  any      `json:"before,omitempty"`
	After   any      `json:"after,omitempty"`
	Details []Detail `json:"details,omitempty"`
}

// UsedBy is an application that uses a policy.
type UsedBy struct {
	Name        string `json:"name"`
	InManifests bool   `json:"in_manifests"`
	// Note says how this plan changes the use, if it does.
	Note string `json:"note,omitempty"`
}

// Message is a warning, a note or an error, with its target.
type Message struct {
	Target  string `json:"target,omitempty"`
	Message string `json:"message"`
}

// APIUsage is the run's Cloudflare API usage.
type APIUsage struct {
	Requests int64 `json:"requests"`
}

// Write prints the document as indented JSON.
func (d Document) Write(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(d)
}

// PlanDocument converts a plan.
func (e *Engine) PlanDocument(r *PlanResult) Document {
	d := Document{FormatVersion: documentFormatVersion, Command: "plan",
		Changes: []ChangeEntry{}, Warnings: []Message{}, Notes: []Message{}, Errors: []Message{}}
	d.Summary.Create, d.Summary.Update, d.Summary.Delete = r.Counts()
	for _, t := range r.Targets {
		label := t.Label()
		if t.Err != nil {
			d.Errors = append(d.Errors, Message{Target: label, Message: describe(t.Err)})
			continue
		}
		if !t.HasChanges() {
			// A target's own warnings hold whether it changes or not.
			for _, w := range t.Warnings {
				d.Warnings = append(d.Warnings, Message{Target: label, Message: w})
			}
			continue
		}
		changes, warnings, notes := targetChanges(t)
		for i := range changes {
			changes[i].Account = targetAccount(t)
			if t.Kind == "AccessPolicy" {
				for _, r := range t.Reach {
					changes[i].UsedBy = append(changes[i].UsedBy, UsedBy{Name: r.Name, InManifests: r.InManifests, Note: r.Note}) //nolint:staticcheck // fields copied one by one, so Reach can change without changing the document
				}
			}
			d.targets = append(d.targets, t)
		}
		d.Changes = append(d.Changes, changes...)
		for _, w := range warnings {
			d.Warnings = append(d.Warnings, Message{Target: label, Message: w})
		}
		for _, n := range notes {
			d.Notes = append(d.Notes, Message{Target: label, Message: n})
		}
	}
	d.API = &APIUsage{Requests: e.Client.Requests()}
	return d
}

// ApplyDocument converts a plan and what apply did with it. Each change
// gets the status of the write that carried it; a change whose write was
// not sent, because an earlier one stopped the target or a target it
// depends on did not succeed, is skipped.
func (e *Engine) ApplyDocument(r *PlanResult, results []ApplyResult) Document {
	d := e.PlanDocument(r)
	d.Command = "apply"
	byTarget := map[*Target]ApplyResult{}
	for _, res := range results {
		byTarget[res.Target] = res
	}
	applied, failed, skipped := 0, 0, 0
	// A bucket or a database is one change in the plan's counts, however
	// many writes carry it; the summary counts it once, as the text does,
	// as applied only when all its writes were.
	counted := map[*Target]bool{}
	for i := range d.Changes {
		c := &d.Changes[i]
		t := d.targets[i]
		res, ok := byTarget[t]
		switch {
		case !ok:
			c.Status = "skipped"
		case res.Blocked != nil:
			c.Status, c.Error = "skipped", fmt.Sprintf("not run: %s, which it depends on, did not succeed", res.Blocked.Label())
		default:
			c.Status, c.Error = opStatus(res.Ops, opName(*c))
		}
		if _, steps := t.stepWrites(); steps {
			if counted[t] {
				continue
			}
			counted[t] = true
			// The change is applied only when every write was. A write
			// applied with a different result counts as failed, as an entry
			// of another kind does.
			switch {
			case !ok || res.Blocked != nil:
				skipped++
			case res.allWritesApplied(func(r write.Result) bool { return r == write.Succeeded }):
				applied++
			default:
				failed++
			}
			// Each write that did not succeed is an error of the document,
			// so that the summary and the errors show a target that was
			// partly applied.
			for _, op := range res.Ops {
				if op.Outcome.Result == write.Succeeded {
					continue
				}
				status, msg := opStatus([]Op{op}, op.Name)
				d.Errors = append(d.Errors, Message{Target: t.Label(), Message: strings.TrimSuffix(op.Name+": "+status+": "+msg, ": ")})
			}
			continue
		}
		switch c.Status {
		case "applied":
			applied++
		case "skipped":
			skipped++
		default:
			failed++
		}
	}
	d.Summary.Applied, d.Summary.Failed, d.Summary.Skipped = &applied, &failed, &skipped
	d.API = &APIUsage{Requests: e.Client.Requests()}
	return d
}

// opName is the write that carries a change: a zone setting is written on
// its own, the records of a zone in one batch, a bucket's creation, each
// of its collections, r2.dev and each custom domain in one request each, a database's creation
// and its read replication in one request each, and an Access object or a
// Tunnel's ingress in one request.
func opName(c ChangeEntry) string {
	switch c.Resource {
	case "zone_setting":
		return c.Name
	case "dns_records":
		return "records"
	case "r2_bucket":
		switch c.Field {
		case "":
			return "create"
		case "managed_domain.enabled":
			return "managed_domain"
		}
		return c.Field
	case "d1_database":
		if c.Field == "" {
			return "create"
		}
		return "read_replication"
	case "worker", "tunnel":
		return "create"
	case "tunnel_ingress":
		return "ingress"
	case "worker_route":
		return worker.RouteStep(c.Name)
	case "worker_custom_domain":
		return worker.DomainStep(c.Name)
	case "r2_custom_domain":
		return r2.DomainStep(c.Name)
	}
	return ""
}

// opStatus finds the write named name ("" for a target with one write) and
// says how it went; a write never sent after one that stopped is skipped.
func opStatus(ops []Op, name string) (string, string) {
	for _, op := range ops {
		if name != "" && op.Name != name {
			continue
		}
		o := op.Outcome
		msg := ""
		if o.Err != nil {
			msg = describe(o.Err)
		}
		if len(o.Mismatches) > 0 {
			msg = strings.TrimPrefix(msg+"; "+strings.Join(o.Mismatches, "; "), "; ")
		}
		switch o.Result {
		case write.Succeeded:
			return "applied", ""
		case write.Failed:
			return "failed", msg
		case write.Mismatched:
			return "mismatched", msg
		default:
			return "unknown", msg
		}
	}
	return "skipped", "not sent: an earlier write of this target did not succeed"
}

// targetChanges converts one target's plan.
func targetChanges(t *Target) (changes []ChangeEntry, warnings, notes []string) {
	label := t.Label()
	if t.Settings != nil {
		for _, ch := range t.Settings.Changes {
			changes = append(changes, ChangeEntry{Target: label, Resource: "zone_setting", Action: "update", Name: ch.ID, Before: ch.Old, After: ch.New})
		}
	}
	if t.DNS != nil && t.DNS.HasChanges() {
		for _, rr := range t.DNS.RRsets {
			changes = append(changes, rrsetEntry(label, rr))
			warnings = append(warnings, rr.Warnings...)
		}
		notes = append(notes, t.DNS.Notes...)
	}
	if t.Access != nil {
		changes = append(changes, accessEntry(label, t.Kind, t.Access))
		warnings = append(warnings, t.Access.Notes...)
	}
	if t.Tunnel != nil {
		if t.Tunnel.Create {
			changes = append(changes, ChangeEntry{Target: label, Resource: "tunnel", Action: "create", Name: t.Tunnel.Name,
				Details: []Detail{{Field: "config_src", Action: "create", After: tunnel.ConfigSource}}})
		}
		if t.Tunnel.IngressChanges() {
			changes = append(changes, ingressEntry(label, t.Tunnel))
		}
		warnings = append(warnings, t.Tunnel.Notes...)
	}
	if t.Bucket != nil {
		changes = append(changes, bucketEntries(label, t.Bucket)...)
	}
	if t.Database != nil {
		changes = append(changes, databaseEntries(label, t.Database)...)
	}
	if t.Worker != nil {
		changes = append(changes, workerEntries(label, t.Worker)...)
	}
	warnings = append(warnings, t.Warnings...)
	return changes, warnings, notes
}

func action(op dns.Op) string {
	switch op {
	case dns.OpCreate:
		return "create"
	case dns.OpDelete:
		return "delete"
	case dns.OpKeep:
		return "keep"
	}
	return "update"
}

func rrsetEntry(label string, rr dns.RRsetChange) ChangeEntry {
	c := ChangeEntry{Target: label, Resource: "dns_records", Action: action(rr.Op), Name: rr.Name, Field: rr.Type}
	for _, l := range rr.Lines {
		// One detail per record; its content is the value, and the
		// fields written or changed with it are its details.
		d := Detail{Field: "record", Action: action(l.Op)}
		switch l.Op {
		case dns.OpDelete:
			d.Before = l.Content
		case dns.OpUpdate:
			if l.OldContent != "" {
				d.Before = l.OldContent
			}
			d.After = l.Content
		default:
			d.After = l.Content
		}
		if l.Tunnel != "" {
			d.Details = append(d.Details, Detail{Field: "tunnel", Action: d.Action, After: l.Tunnel})
		}
		if _, ok := manifest.PendingTunnelName(l.Content); ok {
			// The Tunnel is created by this apply: its address is not
			// known yet, and the stand-in content is not shown.
			d.After = nil
			d.Details = append(d.Details, Detail{Field: "tunnel_created", Action: d.Action, After: true})
		}
		for _, f := range l.Fields {
			fd := Detail{Field: f.Name, Action: "update", After: f.New}
			if f.Old != "" {
				fd.Before = f.Old
			}
			if l.Op == dns.OpCreate {
				fd.Action = "create"
			}
			d.Details = append(d.Details, fd)
		}
		for _, im := range l.Implied {
			d.Details = append(d.Details, Detail{Field: im.Field, Action: "implied", Before: im.Old, After: im.New})
		}
		c.Details = append(c.Details, d)
	}
	return c
}

func accessEntry(label, kind string, p *access.Plan) ChangeEntry {
	resource := "access_policy"
	if strings.HasSuffix(kind, "Application") {
		resource = "access_application"
	}
	c := ChangeEntry{Target: label, Resource: resource, Action: "update", Name: p.Name}
	if p.Create {
		c.Action = "create"
	}
	for _, l := range p.Lines {
		c.Details = append(c.Details, accessDetail(l))
	}
	return c
}

func accessDetail(l access.Line) Detail {
	d := Detail{Field: l.Key}
	switch l.Op {
	case "+":
		d.Action, d.After = "create", l.Value
	case "-":
		d.Action, d.Before = "delete", l.Value
	case "↳":
		d.Action, d.Before, d.After = "implied", l.Old, l.New
	default:
		d.Action = "update"
		if l.Old != "" || l.New != "" {
			d.Before, d.After = l.Old, l.New
		}
	}
	for _, ch := range l.Children {
		d.Details = append(d.Details, accessDetail(ch))
	}
	return d
}

func ingressEntry(label string, p *tunnel.Plan) ChangeEntry {
	c := ChangeEntry{Target: label, Resource: "tunnel_ingress", Action: "update", Name: p.Name, Field: "ingress"}
	if p.Create {
		c.Action = "create"
	}
	for _, l := range p.Lines {
		d := Detail{Field: l.Rule.Show()}
		switch l.Op {
		case "+":
			d.Action, d.After = "create", l.Rule.Service
		case "-":
			d.Action, d.Before = "delete", l.Rule.Service
		case "~":
			d.Action, d.After = "reorder", l.Rule.Service
		default:
			d.Action, d.After = "keep", l.Rule.Service
		}
		c.Details = append(c.Details, d)
	}
	return c
}

// targetAccount is the account a target is in, as plan resolved it.
func targetAccount(t *Target) string {
	if t.account.Name != "" {
		return t.account.Name
	}
	return t.zone.AccountName
}

// bucketEntries converts a bucket's plan: the creation, with the values it
// is created with, then one change per write (r2.dev, CORS, lifecycle),
// each collection with a detail per rule, then one change per custom
// domain.
func bucketEntries(label string, p *r2.Plan) []ChangeEntry {
	var out []ChangeEntry
	var create *ChangeEntry
	if p.Create {
		out = append(out, ChangeEntry{Target: label, Resource: "r2_bucket", Action: "create", Name: p.Name})
		create = &out[0]
		create.Details = append(create.Details, Detail{Field: "jurisdiction", Action: "create", After: p.Jurisdiction})
	}
	for _, l := range p.Lines {
		// The values a bucket is created with go with the creation.
		if create != nil && (l.Key == "jurisdiction" || l.Key == "location_hint") {
			if l.Key == "location_hint" {
				create.Details = append(create.Details, Detail{Field: l.Key, Action: "create", After: l.New})
			}
			continue
		}
		c := ChangeEntry{Target: label, Resource: "r2_bucket", Action: "update", Name: p.Name, Field: l.Key}
		if l.Rules == nil {
			if l.Old != "" {
				c.Before = l.Old
			}
			c.After = l.New
		}
		for _, r := range l.Rules {
			c.Details = append(c.Details, ruleDetail(r))
		}
		out = append(out, c)
	}
	for _, d := range p.Domains {
		c := ChangeEntry{Target: label, Resource: "r2_custom_domain", Name: d.Domain}
		record := "CNAME " + d.Domain + " public.r2.dev"
		switch d.Op {
		case "+":
			c.Action = "create"
			c.Details = []Detail{{Field: "zone", Action: "create", After: d.Zone.Name}, {Field: "enabled", Action: "create", After: *d.Enabled}}
			if d.MinTLS != nil {
				c.Details = append(c.Details, Detail{Field: "min_tls", Action: "create", After: *d.MinTLS})
			}
			c.Details = append(c.Details, Detail{Field: "dns_record", Action: "implied", After: record}, Detail{Field: "certificate", Action: "implied", After: d.Domain})
		case "~":
			c.Action = "update"
			if d.Enabled != nil {
				c.Details = append(c.Details, Detail{Field: "enabled", Action: "update", Before: d.Old.Enabled, After: *d.Enabled})
			}
			if d.MinTLS != nil {
				dt := Detail{Field: "min_tls", Action: "update", After: *d.MinTLS}
				if d.Old.MinTLS != "" {
					dt.Before = d.Old.MinTLS
				}
				c.Details = append(c.Details, dt)
			}
		default:
			c.Action = "delete"
			c.Details = []Detail{{Field: "dns_record", Action: "implied", Before: record}, {Field: "certificate", Action: "implied", Before: d.Domain}}
		}
		out = append(out, c)
	}
	return out
}

// databaseEntries converts a database's plan: the creation, with the
// values it is created with, then the read replication, a write of its
// own.
func databaseEntries(label string, p *d1.Plan) []ChangeEntry {
	var out []ChangeEntry
	if p.Create {
		c := ChangeEntry{Target: label, Resource: "d1_database", Action: "create", Name: p.Name}
		for _, l := range p.Lines {
			if l.Key == "jurisdiction" || l.Key == "primary_location_hint" {
				c.Details = append(c.Details, Detail{Field: l.Key, Action: "create", After: l.New})
			}
		}
		out = append(out, c)
	}
	for _, l := range p.Lines {
		if l.Key != "read_replication.mode" {
			continue
		}
		c := ChangeEntry{Target: label, Resource: "d1_database", Action: "update", Name: p.Name, Field: l.Key, After: l.New}
		if l.Old != "" {
			c.Before = l.Old
		}
		out = append(out, c)
	}
	return out
}

func ruleDetail(r r2.RuleLine) Detail {
	field := r.ID
	if field == "" {
		field = "rule"
	}
	d := Detail{Field: field}
	switch r.Op {
	case "+":
		d.Action, d.After = "create", r.New
	case "-":
		d.Action, d.Before = "delete", r.Old
	case "=":
		d.Action, d.After = "keep", r.New
	default:
		if r.ID == "" {
			d.Action, d.After = "reorder", r.New
		} else {
			d.Action, d.Before, d.After = "update", r.Old, r.New
		}
	}
	return d
}

// workerEntries converts a Worker's plan: its creation, then each route
// and custom domain, a write of its own, with what the API does on its own
// for a custom domain as implied details.
func workerEntries(label string, p *worker.Plan) []ChangeEntry {
	var out []ChangeEntry
	if p.Create {
		out = append(out, ChangeEntry{Target: label, Resource: "worker", Action: "create", Name: p.Name})
	}
	for _, r := range p.Routes {
		c := ChangeEntry{Target: label, Resource: "worker_route", Action: "create", Name: r.Pattern}
		if r.Op == "-" {
			c.Action = "delete"
		} else {
			c.Details = []Detail{{Field: "zone", Action: "create", After: r.Zone.Name}}
		}
		out = append(out, c)
	}
	for _, d := range p.Domains {
		c := ChangeEntry{Target: label, Resource: "worker_custom_domain", Action: "create", Name: d.Hostname}
		if d.Op == "-" {
			c.Action = "delete"
			c.Details = []Detail{
				{Field: "dns_record", Action: "implied", Before: "AAAA " + d.Hostname + " 100::"},
				{Field: "certificate", Action: "implied", Before: d.Hostname},
			}
		} else {
			c.Details = []Detail{
				{Field: "dns_record", Action: "implied", After: "AAAA " + d.Hostname + " 100::"},
				{Field: "certificate", Action: "implied", After: d.Hostname},
			}
		}
		out = append(out, c)
	}
	return out
}
