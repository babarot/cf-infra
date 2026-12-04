package infra

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/ui"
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
}

// Stopped returns the write that did not succeed, if any.
func (r ApplyResult) Stopped() (Op, bool) {
	for _, op := range r.Ops {
		if op.Outcome.Result != write.Succeeded {
			return op, true
		}
	}
	return Op{}, false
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
	for _, t := range res.Changed() {
		if ctx.Err() != nil {
			return results, context.Canceled
		}
		began := e.now()
		r := e.applyZone(ctx, t)
		took := e.now().Sub(began).Seconds()
		results = append(results, r)
		for _, op := range r.Ops {
			if op.Outcome.Result.Applied() {
				applied += op.Changes
			}
		}
		e.reportZone(t, r, took)
		if _, stopped := r.Stopped(); stopped {
			failed++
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

func (e *Engine) applyZone(ctx context.Context, t *Target) ApplyResult {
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
		r.Ops = append(r.Ops, Op{Name: "records", Changes: c + u + d, Outcome: dns.Apply(ctx, e.Client, t.zone.ID, t.DNS)})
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
			detail = stop.Outcome.Err.Error()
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
