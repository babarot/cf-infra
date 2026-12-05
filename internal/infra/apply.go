package infra

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/d1"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/tunnel"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/worker"
	"github.com/babarot/cf-infra/internal/write"
	"github.com/babarot/cf-infra/internal/zonesetting"
)

// ErrApplyFailed says some write did not succeed; the outcome has been
// printed.
var ErrApplyFailed = errors.New("apply had errors")

// Op is one write apply sent and its outcome: a zone setting, or a zone's
// DNS batch.
type Op struct {
	// Name is the setting's ID, or "records" for the DNS batch.
	Name string
	// Changes is how many planned changes the write carries.
	Changes int
	Outcome write.Outcome
}

// ApplyResult is the outcome of each target apply ran: the writes it sent,
// in order. Writes after one that did not succeed are not sent.
type ApplyResult struct {
	Target *Target
	Ops    []Op
	// Blocked names the target this one depends on that did not succeed;
	// the target was not run (ADR-006).
	Blocked *Target
}

// Stopped returns the write that did not succeed, if any.
func (r ApplyResult) Stopped() (Op, bool) {
	if r.Blocked != nil {
		return Op{Name: "not run", Outcome: write.Outcome{Result: write.Failed}}, true
	}
	for _, op := range r.Ops {
		if op.Outcome.Result != write.Succeeded {
			return op, true
		}
	}
	return Op{}, false
}

// stepWrites returns, for a bucket, a database, a Worker or a Tunnel it
// creates, how many writes apply sends for it when each succeeds; ok is
// false for other targets. Such a target is one change, however many
// writes carry it.
func (t *Target) stepWrites() (n int, ok bool) {
	switch {
	case t.Bucket != nil:
		return t.Bucket.Writes(), true
	case t.Database != nil:
		return t.Database.Writes(), true
	case t.Worker != nil:
		return t.Worker.Writes(), true
	case t.Tunnel != nil && t.Tunnel.Create:
		return t.Tunnel.Writes(), true
	}
	return 0, false
}

// allWritesApplied reports whether a target applied as a sequence of
// writes (see stepWrites) counts as one change applied: every write it plans was sent, and applied says each
// result counts. A write that was not sent, after one that did not
// succeed, is not applied.
func (r ApplyResult) allWritesApplied(applied func(write.Result) bool) bool {
	n, _ := r.Target.stepWrites()
	if r.Blocked != nil || len(r.Ops) != n {
		return false
	}
	for _, op := range r.Ops {
		if !applied(op.Outcome.Result) {
			return false
		}
	}
	return true
}

// ConfirmTitle is the question apply asks.
func (r *PlanResult) ConfirmTitle() string {
	c, u, d := r.Counts()
	return fmt.Sprintf("Apply %s to %s?", plural(c+u+d, "change"), plural(len(r.Changed()), "target"))
}

// Apply runs the planned changes of res, one target at a time in apply
// order. It does not read state again and re-plan (ADR-001): it runs what
// the plan showed. A zone's settings go first, one write each, then its DNS
// batch; the first write that does not succeed stops the zone.
func (e *Engine) Apply(ctx context.Context, res *PlanResult) ([]ApplyResult, error) {
	p := e.Printer
	p.Separator()
	var results []ApplyResult
	applied, failed := 0, 0
	// bad holds the targets that did not succeed, and the targets that
	// depend on one, changed or not: a target that does not change still
	// passes its dependency on (an application between a failed policy and
	// a zone).
	bad := map[*Target]*Target{}
	ids := policyIDs(res)
	// tunnelIDs maps each account's ID to the IDs of the Tunnels this
	// apply created, by name, for the records that name them.
	tunnelIDs := map[string]map[string]string{}
	for _, t := range res.Targets {
		if t.Err != nil {
			continue
		}
		var blocked *Target
		for _, d := range t.deps {
			if cause, ok := bad[d]; ok {
				blocked = cause
				break
			}
		}
		if !t.HasChanges() {
			if blocked != nil {
				bad[t] = blocked
			}
			continue
		}
		if ctx.Err() != nil {
			return results, context.Canceled
		}
		if blocked != nil {
			bad[t] = blocked
			results = append(results, ApplyResult{Target: t, Blocked: blocked})
			p.Progress(fmt.Sprintf("%s%s %s  %s", ui.IndentRoot, ui.Icon(ui.IconError), ui.Bold.Render(t.Label()), ui.Red.Render("not run: "+blocked.Label()+", which it depends on, did not succeed")))
			failed++
			continue
		}
		began := e.now()
		var r ApplyResult
		if t.Access != nil {
			r = e.applyAccess(ctx, t, ids)
		} else if t.Tunnel != nil && t.Tunnel.Create {
			r = e.createTunnel(ctx, t, tunnelIDs)
		} else if t.Tunnel != nil {
			c, u, d := t.Tunnel.Counts()
			r = ApplyResult{Target: t, Ops: []Op{{Name: "ingress", Changes: c + u + d, Outcome: tunnel.Apply(ctx, e.Client, t.account.ID, t.Tunnel)}}}
		} else if t.Bucket != nil {
			r = ApplyResult{Target: t}
			for _, s := range r2.Apply(ctx, e.Client, t.account.ID, t.Bucket, e.bucketHostCheck(t)) {
				r.Ops = append(r.Ops, Op{Name: s.Name, Outcome: s.Outcome})
			}
		} else if t.Database != nil {
			r = ApplyResult{Target: t}
			for _, s := range d1.Apply(ctx, e.Client, t.account.ID, t.Database) {
				r.Ops = append(r.Ops, Op{Name: s.Name, Outcome: s.Outcome})
			}
		} else if t.Worker != nil {
			r = ApplyResult{Target: t}
			for _, s := range worker.Apply(ctx, e.Client, t.account.ID, t.Worker, e.hostCheck(t)) {
				r.Ops = append(r.Ops, Op{Name: s.Name, Outcome: s.Outcome})
			}
		} else {
			r = e.applyZone(ctx, t, tunnelIDs[t.zone.AccountID])
		}
		took := e.now().Sub(began).Seconds()
		results = append(results, r)
		if _, ok := t.stepWrites(); ok {
			if r.allWritesApplied(write.Result.Applied) {
				applied++
			}
		} else {
			for _, op := range r.Ops {
				if op.Outcome.Result.Applied() {
					applied += op.Changes
				}
			}
		}
		switch {
		case t.Tunnel != nil && t.Tunnel.Create:
			e.reportSteps(t, r, took, true, "Tunnel", tunnel.WritePermission)
		case t.Access != nil || t.Tunnel != nil:
			e.reportAccess(t, r, took)
		case t.Bucket != nil:
			e.reportSteps(t, r, took, t.Bucket.Create, "bucket", r2.WritePermission)
		case t.Database != nil:
			e.reportSteps(t, r, took, t.Database.Create, "database", d1.WritePermission)
		case t.Worker != nil:
			e.reportSteps(t, r, took, t.Worker.Create, "Worker", worker.WritePermission)
		default:
			e.reportZone(t, r, took)
		}
		if _, stopped := r.Stopped(); stopped {
			failed++
			bad[t] = t
		}
	}
	msg := fmt.Sprintf("Apply complete! %s applied.", plural(applied, "change"))
	if failed > 0 {
		msg = fmt.Sprintf("%s %s applied, %s failed", ui.Red.Render("Apply finished with errors:"), plural(applied, "change"), plural(failed, "target"))
	}
	p.Summary(msg + "\n" + ui.Dim.Render(fmt.Sprintf("Cloudflare API: %s", plural(int(e.Client.Requests()), "request"))))
	if failed > 0 || len(res.Failed()) > 0 {
		return results, ErrApplyFailed
	}
	return results, nil
}

// createTunnel creates a Tunnel and sends its ingress. Just before
// creating, it reads the account's Tunnels again: one of the same name
// made after plan stops it (ADR-005). The new Tunnel's ID goes into ids.
func (e *Engine) createTunnel(ctx context.Context, t *Target, ids map[string]map[string]string) ApplyResult {
	r := ApplyResult{Target: t}
	list, err := resolve.Tunnels(ctx, e.Client, t.account.ID)
	switch {
	case err != nil:
		r.Ops = append(r.Ops, Op{Name: "create", Outcome: write.Outcome{Result: write.Failed, Err: fmt.Errorf("the account's Tunnels could not be read again before sending: %w", err)}})
		return r
	case hasTunnel(list, t.Name):
		r.Ops = append(r.Ops, Op{Name: "create", Outcome: write.Outcome{Result: write.Failed, Err: fmt.Errorf("tunnel %s was made after plan; nothing was sent; run plan again", t.Name)}})
		return r
	}
	id, out := tunnel.Create(ctx, e.Client, t.account.ID, t.Name)
	r.Ops = append(r.Ops, Op{Name: "create", Outcome: out})
	if out.Result != write.Succeeded {
		return r
	}
	if ids[t.account.ID] == nil {
		ids[t.account.ID] = map[string]string{}
	}
	ids[t.account.ID][t.Name] = id
	if t.Tunnel.IngressChanges() {
		p := *t.Tunnel
		p.ID = id
		r.Ops = append(r.Ops, Op{Name: "ingress", Outcome: tunnel.Apply(ctx, e.Client, t.account.ID, &p)})
	}
	return r
}

// withTunnelIDs returns a copy of a zone's DNS plan with the content of
// each CNAME that names a Tunnel this apply created set to the Tunnel's
// address. Only the records plan marked are changed: the same text in
// another record is left alone. The plan itself is not changed.
func withTunnelIDs(p *dns.Plan, pending []pendingRecord, ids map[string]string) (*dns.Plan, error) {
	if len(pending) == 0 {
		return p, nil
	}
	tunnelOf := map[string]string{}
	for _, r := range pending {
		tunnelOf[r.Name] = r.Tunnel
	}
	fill := func(typ, name, content string) (string, bool, error) {
		tn, ok := tunnelOf[name]
		if typ != "CNAME" || !ok {
			return content, false, nil
		}
		if n, ok := manifest.PendingTunnelName(content); !ok || n != tn {
			return content, false, nil
		}
		id := ids[tn]
		if id == "" {
			return "", false, fmt.Errorf("CNAME %s names tunnel %s, which has no ID; the records were not sent", name, tn)
		}
		return manifest.TunnelTarget(id), true, nil
	}
	q := *p
	q.Batch.Posts = slices.Clone(p.Batch.Posts)
	q.Batch.Patches = slices.Clone(p.Batch.Patches)
	q.Predicted = slices.Clone(p.Predicted)
	nameOf := map[string]string{}
	for _, r := range p.Predicted {
		nameOf[r.ID] = r.Name
	}
	set := func(typ, name string, c **string) error {
		if *c == nil {
			return nil
		}
		v, changed, err := fill(typ, name, **c)
		if err != nil {
			return err
		}
		if changed {
			// A new pointer: the plan's own field is left as it was.
			*c = &v
		}
		return nil
	}
	for i := range q.Batch.Posts {
		f := &q.Batch.Posts[i]
		if err := set(f.Type, f.Name, &f.Content); err != nil {
			return nil, err
		}
	}
	for i := range q.Batch.Patches {
		f := &q.Batch.Patches[i]
		if err := set(f.Type, nameOf[f.ID], &f.Content); err != nil {
			return nil, err
		}
	}
	for i := range q.Predicted {
		r := &q.Predicted[i]
		v, _, err := fill(r.Type, r.Name, r.Content)
		if err != nil {
			return nil, err
		}
		r.Content = v
	}
	return &q, nil
}

func (e *Engine) applyZone(ctx context.Context, t *Target, tunnelIDs map[string]string) ApplyResult {
	r := ApplyResult{Target: t}
	for _, ch := range t.Settings.Changes {
		out := zonesetting.Apply(ctx, e.Client, t.zone.ID, ch)
		r.Ops = append(r.Ops, Op{Name: ch.ID, Changes: 1, Outcome: out})
		if out.Result != write.Succeeded {
			return r
		}
	}
	if t.DNS.HasChanges() {
		c, u, d := t.DNS.Counts()
		p, err := withTunnelIDs(t.DNS, t.pending, tunnelIDs)
		if err != nil {
			r.Ops = append(r.Ops, Op{Name: "records", Changes: c + u + d, Outcome: write.Outcome{Result: write.Failed, Err: err}})
			return r
		}
		r.Ops = append(r.Ops, Op{Name: "records", Changes: c + u + d, Outcome: dns.Apply(ctx, e.Client, t.zone.ID, p)})
	}
	return r
}

// reportZone prints a target's line and, when a write did not succeed,
// what is known of the zone's state.
func (e *Engine) reportZone(t *Target, r ApplyResult, took float64) {
	p := e.Printer
	label := t.Label()
	var parts []string
	settings := 0
	for _, op := range r.Ops {
		if op.Name != "records" && op.Outcome.Result == write.Succeeded {
			settings++
		}
	}
	if settings > 0 {
		parts = append(parts, "settings: "+plural(settings, "change")+" applied")
	}
	stop, stopped := r.Stopped()
	if !stopped {
		if n := recordChanges(r); n > 0 {
			parts = append(parts, "records: "+plural(n, "change")+" applied")
		}
		p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconSuccess), label, ui.Dim.Render(fmt.Sprintf("%.1fs", took)), strings.Join(parts, ", ")))
		return
	}

	what := "records"
	if stop.Name != "records" {
		what = "setting " + stop.Name
	}
	icon, color := ui.IconError, ui.Red
	if stop.Outcome.Result == write.Mismatched {
		icon, color = ui.IconWarning, ui.Yellow
	}
	parts = append(parts, color.Render(what+": "+stop.Outcome.Result.String()))
	if stop.Name != "records" && t.DNS.HasChanges() {
		parts = append(parts, "records: not sent")
	}
	p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(icon), ui.Bold.Render(label), ui.Dim.Render(fmt.Sprintf("%.1fs", took)), strings.Join(parts, ", ")))

	var detail string
	switch stop.Outcome.Result {
	case write.Mismatched:
		detail = strings.Join(stop.Outcome.Mismatches, "\n")
		if stop.Outcome.Err != nil {
			detail = describe(stop.Outcome.Err)
		}
		detail += "\nIt was applied, but not as sent."
	case write.Unknown:
		detail = describe(stop.Outcome.Err) + "\nIt may or may not have been applied."
	default:
		detail = describe(stop.Outcome.Err) + "\nIt was not applied."
	}
	if settings > 0 {
		detail += fmt.Sprintf(" The %s before it %s applied.", plural(settings, "setting"), map[bool]string{true: "was", false: "were"}[settings == 1])
	}
	detail += " Run plan to see the zone as it is."
	p.ErrorReport(label, detail)
}

func recordChanges(r ApplyResult) int {
	for _, op := range r.Ops {
		if op.Name == "records" {
			return op.Changes
		}
	}
	return 0
}

// policyIDs maps each account's policy names to the IDs plan resolved.
// apply adds the policies it creates.
func policyIDs(res *PlanResult) map[string]map[string]string {
	ids := map[string]map[string]string{}
	for _, t := range res.Targets {
		if t.Access == nil || t.Err != nil {
			continue
		}
		m := ids[t.account.ID]
		if m == nil {
			m = map[string]string{}
			ids[t.account.ID] = m
		}
		maps.Copy(m, t.Access.PolicyIDs)
	}
	return ids
}

func (e *Engine) applyAccess(ctx context.Context, t *Target, ids map[string]map[string]string) ApplyResult {
	r := ApplyResult{Target: t}
	name := "update"
	if t.Access.Create {
		name = "create"
	}
	c, u, d := t.Access.Counts()
	if t.accessRecheck != nil {
		if err := t.accessRecheck(ctx); err != nil {
			r.Ops = append(r.Ops, Op{Name: name, Changes: c + u + d, Outcome: write.Outcome{Result: write.Failed, Err: err}})
			return r
		}
	}
	var out write.Outcome
	if t.policy != nil {
		var id string
		out, id = access.ApplyPolicy(ctx, e.Client, t.account.ID, t.Access)
		if id != "" && out.Result.Applied() {
			if ids[t.account.ID] == nil {
				ids[t.account.ID] = map[string]string{}
			}
			ids[t.account.ID][t.Name] = id
		}
	} else {
		out = access.ApplyApp(ctx, e.Client, t.account.ID, t.Access, ids[t.account.ID])
	}
	r.Ops = append(r.Ops, Op{Name: name, Changes: c + u + d, Outcome: out})
	return r
}

func (e *Engine) reportAccess(t *Target, r ApplyResult, took float64) {
	p := e.Printer
	label := t.Label()
	op := r.Ops[0]
	done := "updated"
	if t.Access != nil && t.Access.Create {
		done = "created"
	}
	timing := ui.Dim.Render(fmt.Sprintf("%.1fs", took))
	switch op.Outcome.Result {
	case write.Succeeded:
		p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconSuccess), label, timing, done))
		return
	case write.Mismatched:
		p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconWarning), ui.Bold.Render(label), timing, ui.Yellow.Render(done+" with a different result")))
		detail := strings.Join(op.Outcome.Mismatches, "\n")
		if op.Outcome.Err != nil {
			detail = describe(op.Outcome.Err)
		}
		p.ErrorReport(label, detail+"\nIt was applied, but not as sent. Targets that depend on it were not run.")
	case write.Unknown:
		p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconError), ui.Bold.Render(label), timing, ui.Red.Render("unknown")))
		p.ErrorReport(label, describe(op.Outcome.Err)+"\nIt may or may not have been applied. Targets that depend on it were not run. Run plan to see it as it is.")
	default:
		p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconError), ui.Bold.Render(label), timing, ui.Red.Render("failed")))
		p.ErrorReport(label, describe(op.Outcome.Err)+"\nIt was not applied. Targets that depend on it were not run.")
	}
}

// reportSteps prints the line of a target applied as a sequence of writes
// (see stepWrites) and, when a write did not succeed, which
// writes before it were applied. noun names the target in the advice to
// run plan; permission is the one its writes need.
func (e *Engine) reportSteps(t *Target, r ApplyResult, took float64, created bool, noun, permission string) {
	p := e.Printer
	label := t.Label()
	timing := ui.Dim.Render(fmt.Sprintf("%.1fs", took))
	var done []string
	for _, op := range r.Ops {
		if op.Outcome.Result == write.Succeeded {
			done = append(done, op.Name)
		}
	}
	stop, stopped := r.Stopped()
	if !stopped {
		what := "updated: " + strings.Join(done, ", ")
		if created {
			what = "created"
			if len(done) > 1 {
				what += ", then " + strings.Join(done[1:], ", ")
			}
		}
		p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconSuccess), label, timing, what))
		return
	}
	icon, color := ui.IconError, ui.Red
	if stop.Outcome.Result == write.Mismatched {
		icon, color = ui.IconWarning, ui.Yellow
	}
	p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(icon), ui.Bold.Render(label), timing, color.Render(stop.Name+": "+stop.Outcome.Result.String())))
	var detail string
	switch stop.Outcome.Result {
	case write.Mismatched:
		detail = strings.Join(stop.Outcome.Mismatches, "\n")
		if stop.Outcome.Err != nil {
			detail = describe(stop.Outcome.Err)
		}
		detail += "\nIt was applied, but not as sent."
	case write.Unknown:
		detail = describeWith(stop.Outcome.Err, permission) + "\nIt may or may not have been applied."
	default:
		detail = describeWith(stop.Outcome.Err, permission) + "\nIt was not applied."
	}
	if len(done) > 0 {
		detail += " Applied before it: " + strings.Join(done, ", ") + "."
	}
	detail += " The writes after it were not sent. Run plan to see the " + noun + " as it is."
	p.ErrorReport(label, detail)
}

// bucketHostCheck reads again, just before a bucket's custom domains are
// sent, the DNS records of the hostnames it attaches, which plan found
// free of a record the attach would collide with (ADR-005).
func (e *Engine) bucketHostCheck(t *Target) func(context.Context) error {
	return func(ctx context.Context) error {
		var hosts []hostInZone
		for _, d := range t.Bucket.Domains {
			if d.Op == "+" {
				hosts = append(hosts, hostInZone{host: d.Domain, zoneID: d.Zone.ID, zoneName: d.Zone.Name})
			}
		}
		return e.checkRecords(ctx, hosts)
	}
}

type hostInZone struct{ host, zoneID, zoneName string }

// checkRecords errs when a hostname has come to have a record a custom
// domain's attach would collide with.
func (e *Engine) checkRecords(ctx context.Context, hosts []hostInZone) error {
	records := map[string][]dns.Record{}
	for _, h := range hosts {
		list, ok := records[h.zoneID]
		if !ok {
			var err error
			if list, err = dns.Fetch(ctx, e.Client, h.zoneID); err != nil {
				return fmt.Errorf("the DNS records of zone %s could not be read again before sending: %w", h.zoneName, err)
			}
			records[h.zoneID] = list
		}
		for _, r := range list {
			if r.Name == h.host && collides(r.Type) {
				return fmt.Errorf("custom domain %s: the hostname has %s %s record, made after plan; the custom domains were not sent; run plan again", h.host, article(r.Type), r.Type)
			}
		}
	}
	return nil
}

// hostCheck reads again, just before a Worker is written, the Access
// applications when the Worker is exposed on workers.dev or preview URLs,
// and the DNS records of the hostnames its custom domains are attached
// to, which plan found free of a record the attach would collide with
// (ADR-005).
func (e *Engine) hostCheck(t *Target) func(context.Context) error {
	return func(ctx context.Context) error {
		if t.workerAccessCheck != nil {
			if err := t.workerAccessCheck(ctx); err != nil {
				return err
			}
		}
		var hosts []hostInZone
		for _, d := range t.Worker.Domains {
			if d.Op == "+" {
				hosts = append(hosts, hostInZone{host: d.Hostname, zoneID: d.Zone.ID, zoneName: d.Zone.Name})
			}
		}
		return e.checkRecords(ctx, hosts)
	}
}
