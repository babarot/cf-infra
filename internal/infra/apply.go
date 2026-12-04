package infra

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/write"
)

// ErrApplyFailed says some write did not succeed; the outcome has been
// printed.
var ErrApplyFailed = errors.New("apply had errors")

// ApplyResult is the outcome of each target apply ran.
type ApplyResult struct {
	Target  *Target
	Outcome write.Outcome
}

// ConfirmTitle is the question apply asks.
func (r *PlanResult) ConfirmTitle() string {
	c, u, d := r.Counts()
	return fmt.Sprintf("Apply %s to %s?", plural(c+u+d, "change"), plural(len(r.Changed()), "target"))
}

// Apply runs the planned changes of res, one target at a time in apply
// order. It does not read state again and re-plan (ADR-001): it runs what
// the plan showed.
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
		out := dns.Apply(ctx, e.Client, t.zone.ID, t.DNS)
		took := e.now().Sub(began).Seconds()
		results = append(results, ApplyResult{Target: t, Outcome: out})
		c, u, d := t.DNS.Counts()
		n := c + u + d
		label := t.Label()
		switch out.Result {
		case write.Succeeded:
			applied += n
			p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconSuccess), label, ui.Dim.Render(fmt.Sprintf("%.1fs", took)), "records: "+plural(n, "change")+" applied"))
		case write.Mismatched:
			applied += n
			p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconWarning), ui.Bold.Render(label), ui.Dim.Render(fmt.Sprintf("%.1fs", took)), ui.Yellow.Render("records: applied with a different result")))
			detail := strings.Join(out.Mismatches, "\n")
			if out.Err != nil {
				detail = out.Err.Error()
			}
			p.ErrorReport(label, detail+"\nRun plan to see the records as they are.")
			failed++
		case write.Unknown:
			p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconError), ui.Bold.Render(label), ui.Dim.Render(fmt.Sprintf("%.1fs", took)), ui.Red.Render("records: unknown")))
			p.ErrorReport(label, describe(out.Err)+"\nThe batch may or may not have been applied. Run plan to see the records as they are.")
			failed++
		default:
			p.Progress(fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconError), ui.Bold.Render(label), ui.Dim.Render(fmt.Sprintf("%.1fs", took)), ui.Red.Render("records: failed")))
			p.ErrorReport(label, describe(out.Err)+"\nNothing in the zone was changed.")
			failed++
		}
	}
	msg := fmt.Sprintf("Apply complete! %s applied.", plural(applied, "change"))
	if failed > 0 {
		msg = fmt.Sprintf("%s %d applied, %d failed", ui.Red.Render("Apply finished with errors:"), applied, failed)
	}
	p.Summary(msg + "\n" + ui.Dim.Render(fmt.Sprintf("Cloudflare API: %s", plural(int(e.Client.Requests()), "request"))))
	if failed > 0 || len(res.Failed()) > 0 {
		return results, ErrApplyFailed
	}
	return results, nil
}
