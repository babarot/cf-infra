package infra

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/tunnel"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/worker"
)

// fetchRow is the line printed when a target has been fetched and planned.
func fetchRow(t *Target, width int) string {
	name := t.Label() + strings.Repeat(" ", width-len(t.Label()))
	took := fmt.Sprintf("%4.1fs", t.elapsed.Seconds())
	switch {
	case t.Err != nil:
		first, _, _ := strings.Cut(describe(t.Err), "\n")
		return fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconError), ui.Bold.Render(name), ui.Dim.Render(took), ui.Dim.Render(first))
	case t.HasChanges() && (t.Access != nil && t.Access.Create || t.Bucket != nil && t.Bucket.Create || t.Database != nil && t.Database.Create || t.Worker != nil && t.Worker.Create || t.Tunnel != nil && t.Tunnel.Create):
		return fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconAdd), name, ui.Dim.Render(took), "will be created")
	case t.HasChanges():
		c, u, d := t.Counts()
		return fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconChange), name, ui.Dim.Render(took), plural(c+u+d, "change"))
	}
	return fmt.Sprintf("%s%s %s  %s  %s", ui.IndentRoot, ui.Icon(ui.IconSuccess), ui.Dim.Render(name), ui.Dim.Render(took), ui.Dim.Render("up to date"))
}

func (e *Engine) printPlan(res *PlanResult) {
	p := e.Printer
	changed := res.Changed()
	if len(changed) == 0 {
		if len(res.Failed()) > 0 {
			p.Message("\nNo changes computed. Some targets were skipped due to errors above.")
		} else {
			p.Message("\nNo changes. Infrastructure is up-to-date.")
		}
		p.Message(ui.Dim.Render(fmt.Sprintf("Cloudflare API: %s", plural(int(e.Client.Requests()), "request"))))
		return
	}
	p.Separator()
	for _, t := range changed {
		if t.Access != nil {
			p.Block(accessBlock(t))
		} else if t.Tunnel != nil {
			p.Block(tunnelBlock(t))
		} else if t.Bucket != nil {
			p.Block(bucketBlock(t))
		} else if t.Database != nil {
			p.Block(databaseBlock(t))
		} else if t.Worker != nil {
			p.Block(workerBlock(t))
		} else {
			p.Block(zoneBlock(t, p.Width()))
		}
	}
	c, u, d := res.Counts()
	var b strings.Builder
	fmt.Fprintf(&b, "Plan: %s %s to create   %s %s to update   %s %s to destroy\n",
		ui.Icon(ui.IconAdd), ui.Bold.Render(fmt.Sprint(c)),
		ui.Icon(ui.IconChange), ui.Bold.Render(fmt.Sprint(u)),
		ui.Icon(ui.IconRemove), ui.Bold.Render(fmt.Sprint(d)))
	b.WriteString("      " + ui.Dim.Render("in "+plural(len(changed), "target")))
	if up := len(res.Targets) - len(changed) - len(res.Failed()); up > 0 {
		b.WriteString(ui.Dim.Render(fmt.Sprintf(" · %d up to date", up)))
	}
	if f := len(res.Failed()); f > 0 {
		b.WriteString(ui.Dim.Render(" · ") + ui.Red.Render(fmt.Sprintf("%d skipped", f)))
	}
	b.WriteString("\n" + ui.Dim.Render(fmt.Sprintf("Cloudflare API: %s", plural(int(e.Client.Requests()), "request"))))
	p.Summary(b.String())
}

// zoneBlock renders a zone's planned changes.
func zoneBlock(t *Target, width int) []string {
	c, u, d := t.Counts()
	var right []string
	if c > 0 {
		right = append(right, fmt.Sprintf("%d to create", c))
	}
	if u > 0 {
		right = append(right, fmt.Sprintf("%d to update", u))
	}
	if d > 0 {
		right = append(right, fmt.Sprintf("%d to destroy", d))
	}
	lines := []string{ui.Header(ui.IconChange, t.Kind, t.Name, strings.Join(right, " · "))}
	if t.Settings.HasChanges() {
		lines = append(lines, ui.IndentItem+ui.Icon(ui.IconChange)+" "+ui.Bold.Render("settings"))
		w := 0
		for _, ch := range t.Settings.Changes {
			w = max(w, len(ch.ID))
		}
		for _, ch := range t.Settings.Changes {
			lines = append(lines, fmt.Sprintf("%s%s %-*s  %s %s %s", ui.IndentSub, ui.Icon(ui.IconChange), w, ch.ID,
				ui.Dim.Render(ch.Old), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(ch.New)))
		}
	}
	if t.DNS.HasChanges() {
		lines = append(lines, ui.IndentItem+ui.Icon(ui.IconChange)+" "+ui.Bold.Render("records"))
	}
	for _, s := range t.DNS.RRsets {
		head := ui.IndentSub + ui.Icon(string(s.Op)) + " " + ui.Bold.Render(s.Type+" "+s.Name)
		if s.Whole {
			head += ui.Dim.Render("  not in manifests; reconcile: authoritative")
		}
		lines = append(lines, head)
		for _, l := range s.Lines {
			lines = append(lines, recordLines(l, width)...)
		}
		for _, w := range s.Warnings {
			lines = append(lines, ui.IndentSub2+ui.Yellow.Render(ui.IconWarning+" "+w))
		}
	}
	for _, n := range t.DNS.Notes {
		lines = append(lines, ui.IndentItem+ui.Dim.Render(n))
	}
	return lines
}

func recordLines(l dns.Line, width int) []string {
	ind := ui.IndentSub2
	content := showContent(l.Type, l.Content, l.Tunnel)
	switch l.Op {
	case dns.OpKeep:
		return []string{ind + "  " + ui.Dim.Render(content)}
	case dns.OpDelete:
		return []string{ind + ui.Icon(ui.IconRemove) + " " + ui.Red.Render(content)}
	case dns.OpCreate:
		s := ind + ui.Icon(ui.IconAdd) + " " + ui.Green.Render(content)
		var extra []string
		for _, f := range l.Fields {
			extra = append(extra, f.Name+" "+f.New)
		}
		if len(extra) > 0 {
			s += ui.Dim.Render("  " + strings.Join(extra, "  "))
		}
		return []string{s}
	}
	var out []string
	if l.OldContent != "" {
		old := showContent(l.Type, l.OldContent, "")
		first := ind + ui.Icon(ui.IconChange) + " " + ui.Dim.Render(old) + " " + ui.Dim.Render(ui.IconArrow) + " " + ui.Bold.Render(content)
		plain := len(ind) + 2 + utf8.RuneCountInString(old) + 3 + utf8.RuneCountInString(content)
		if width > 0 && plain > width {
			out = append(out, ind+ui.Icon(ui.IconChange)+" "+ui.Dim.Render(old),
				ind+"  "+ui.Dim.Render(ui.IconArrow)+" "+ui.Bold.Render(content))
		} else {
			out = append(out, first)
		}
		if len(l.Fields) > 0 {
			out = append(out, ind+"  "+fieldChanges(l.Fields))
		}
	} else {
		out = append(out, ind+ui.Icon(ui.IconChange)+" "+content+"  "+fieldChanges(l.Fields))
	}
	for _, im := range l.Implied {
		out = append(out, fmt.Sprintf("%s    %s %s  %s %s %s  %s", ind, ui.Cyan.Render(ui.IconImplied), im.Field,
			ui.Dim.Render(im.Old), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(im.New), ui.Dim.Render(im.Reason)))
	}
	return out
}

func fieldChanges(fs []dns.FieldChange) string {
	parts := make([]string, len(fs))
	for i, f := range fs {
		parts[i] = f.Name + " " + ui.Dim.Render(f.Old) + " " + ui.Dim.Render(ui.IconArrow) + " " + ui.Bold.Render(f.New)
	}
	return strings.Join(parts, "  ")
}

// showContent is how a record's content reads in the plan: TXT quoted, and
// a Tunnel's CNAME with the Tunnel's name.
func showContent(t, content, tunnelName string) string {
	switch {
	case tunnelName != "":
		if _, ok := manifest.PendingTunnelName(content); ok {
			return fmt.Sprintf("tunnel %s (created by this apply)", tunnelName)
		}
		return fmt.Sprintf("tunnel %s (%s)", tunnelName, content)
	case t == "TXT" && !strings.HasPrefix(content, `"`):
		return `"` + content + `"`
	}
	return content
}

// accessBlock renders a policy's or an application's planned change.
func accessBlock(t *Target) []string {
	a := t.Access
	right := "will be created"
	icon := ui.IconAdd
	if !a.Create {
		icon = ui.IconChange
		c, u, d := t.Counts()
		var parts []string
		if c > 0 {
			parts = append(parts, fmt.Sprintf("%d to create", c))
		}
		if u > 0 {
			parts = append(parts, fmt.Sprintf("%d to update", u))
		}
		if d > 0 {
			parts = append(parts, fmt.Sprintf("%d to destroy", d))
		}
		right = strings.Join(parts, " · ")
	}
	lines := []string{ui.Header(icon, t.Kind, t.Name, right)}
	w := 0
	for _, l := range a.Lines {
		if len(l.Children) == 0 && l.Op != ui.IconImplied {
			w = max(w, utf8.RuneCountInString(l.Key))
		}
	}
	for _, l := range a.Lines {
		switch {
		case len(l.Children) > 0:
			lines = append(lines, ui.IndentItem+ui.Icon(l.Op)+" "+ui.Bold.Render(l.Key))
			cw := 0
			for _, c := range l.Children {
				cw = max(cw, utf8.RuneCountInString(c.Key))
			}
			for _, c := range l.Children {
				color := ui.Green
				if c.Op == ui.IconRemove {
					color = ui.Red
				}
				lines = append(lines, fmt.Sprintf("%s%s %-*s  %s", ui.IndentSub, ui.Icon(c.Op), cw, c.Key, color.Render(c.Value)))
			}
		case l.Op == ui.IconImplied:
			lines = append(lines, fmt.Sprintf("%s    %s %s  %s %s %s  %s", ui.IndentItem, ui.Cyan.Render(ui.IconImplied), l.Key,
				ui.Dim.Render(l.Old), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(l.New), ui.Dim.Render(l.Value)))
		case l.Op == ui.IconAdd:
			lines = append(lines, fmt.Sprintf("%s%s %-*s  %s", ui.IndentItem, ui.Icon(l.Op), w, l.Key, l.Value))
		default:
			lines = append(lines, fmt.Sprintf("%s%s %-*s  %s %s %s", ui.IndentItem, ui.Icon(l.Op), w, l.Key,
				ui.Dim.Render(l.Old), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(l.New)))
		}
	}
	if len(t.Reach) > 0 {
		var names []string
		for _, r := range t.Reach {
			switch {
			case !r.InManifests:
				names = append(names, ui.Yellow.Render(r.Name+" (not in manifests)"))
			case r.Note != "":
				names = append(names, r.Name+ui.Dim.Render(" ("+r.Note+")"))
			default:
				names = append(names, r.Name)
			}
		}
		lines = append(lines, ui.IndentItem+ui.Dim.Render(fmt.Sprintf("used by %s: ", plural(len(t.Reach), "application")))+strings.Join(names, ui.Dim.Render(", ")))
	}
	for _, n := range a.Notes {
		lines = append(lines, ui.IndentItem+ui.Dim.Render(n))
	}
	return lines
}

// tunnelBlock renders a Tunnel's new ingress: every rule in order, with the
// rules removed after them.
func tunnelBlock(t *Target) []string {
	c, u, d := t.Counts()
	var parts []string
	if c > 0 {
		parts = append(parts, fmt.Sprintf("%d to create", c))
	}
	if u > 0 {
		parts = append(parts, "reordered")
	}
	if d > 0 {
		parts = append(parts, fmt.Sprintf("%d to destroy", d))
	}
	header := ui.Header(ui.IconChange, t.Kind, t.Name, strings.Join(parts, " · "))
	if t.Tunnel.Create {
		header = ui.Header(ui.IconAdd, t.Kind, t.Name, "will be created")
	}
	lines := []string{header}
	if t.Tunnel.Create {
		lines = append(lines, ui.IndentItem+ui.Icon(ui.IconAdd)+" "+ui.Green.Render("config_src: "+tunnel.ConfigSource))
	}
	if len(t.Tunnel.Lines) > 0 {
		icon := ui.IconChange
		if t.Tunnel.Create {
			icon = ui.IconAdd
		}
		lines = append(lines, ui.IndentItem+ui.Icon(icon)+" "+ui.Bold.Render("ingress")+ui.Dim.Render("  ordered, declared as a whole"))
	}
	w := 0
	for _, l := range t.Tunnel.Lines {
		w = max(w, utf8.RuneCountInString(l.Rule.Show()))
	}
	for _, l := range t.Tunnel.Lines {
		text := fmt.Sprintf("%-*s  %s %s", w, l.Rule.Show(), ui.IconArrow, l.Rule.Service)
		switch l.Op {
		case "=":
			lines = append(lines, ui.IndentSub+"  "+ui.Dim.Render(text))
		case "+":
			lines = append(lines, ui.IndentSub+ui.Icon(ui.IconAdd)+" "+ui.Green.Render(text))
		case "-":
			lines = append(lines, ui.IndentSub+ui.Icon(ui.IconRemove)+" "+ui.Red.Render(text))
		default:
			lines = append(lines, ui.IndentSub+ui.Icon(ui.IconChange)+" "+text)
		}
	}
	for _, n := range t.Tunnel.Notes {
		lines = append(lines, ui.IndentItem+ui.Dim.Render(n))
	}
	for _, warn := range t.Warnings {
		lines = append(lines, ui.IndentItem+ui.Yellow.Render(ui.IconWarning+" "+warn))
	}
	return lines
}

// bucketBlock renders a bucket's creation or change: its fields, then each
// collection with every rule, kept rules faint, since a collection is
// declared as a whole.
func bucketBlock(t *Target) []string {
	b := t.Bucket
	icon, right := ui.IconAdd, "will be created"
	if !b.Create {
		icon = ui.IconChange
		c, u, d := t.Counts()
		var parts []string
		if c > 0 {
			parts = append(parts, fmt.Sprintf("%d to create", c))
		}
		if u > 0 {
			parts = append(parts, fmt.Sprintf("%d to update", u))
		}
		if d > 0 {
			parts = append(parts, fmt.Sprintf("%d to destroy", d))
		}
		right = strings.Join(parts, " · ")
	}
	lines := []string{ui.Header(icon, t.Kind, t.Name, right)}
	w := 0
	for _, l := range b.Lines {
		if len(l.Rules) == 0 {
			w = max(w, utf8.RuneCountInString(l.Key))
		}
	}
	for _, l := range b.Lines {
		switch {
		case l.Rules != nil:
			head := ui.IndentItem + ui.Icon(l.Op) + " " + ui.Bold.Render(l.Key)
			if l.Note != "" {
				head += ui.Dim.Render("  " + l.Note)
			}
			lines = append(lines, head)
			for _, r := range l.Rules {
				lines = append(lines, ruleLines(r)...)
			}
		case l.Op == ui.IconAdd:
			lines = append(lines, fmt.Sprintf("%s%s %-*s  %s", ui.IndentItem, ui.Icon(l.Op), w, l.Key, l.New))
		default:
			lines = append(lines, fmt.Sprintf("%s%s %-*s  %s %s %s", ui.IndentItem, ui.Icon(l.Op), w, l.Key,
				ui.Dim.Render(l.Old), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(l.New)))
		}
	}
	if len(b.Domains) > 0 {
		lines = append(lines, ui.IndentItem+ui.Icon(ui.IconChange)+" "+ui.Bold.Render("custom_domains"))
		for _, d := range b.Domains {
			switch d.Op {
			case "+":
				lines = append(lines, ui.IndentSub+ui.Icon(ui.IconAdd)+" "+ui.Green.Render(d.Domain)+ui.Dim.Render("  zone "+d.Zone.Name+"  "+bucketDomainFields(d)))
			case "~":
				lines = append(lines, ui.IndentSub+ui.Icon(ui.IconChange)+" "+d.Domain)
				if d.Enabled != nil {
					lines = append(lines, fmt.Sprintf("%senabled  %s %s %s", ui.IndentSub2, ui.Dim.Render(fmt.Sprint(d.Old.Enabled)), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(fmt.Sprint(*d.Enabled))))
				}
				if d.MinTLS != nil {
					lines = append(lines, fmt.Sprintf("%smin_tls  %s %s %s", ui.IndentSub2, ui.Dim.Render(orNone(d.Old.MinTLS)), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(*d.MinTLS)))
				}
				continue
			default:
				lines = append(lines, ui.IndentSub+ui.Icon(ui.IconRemove)+" "+ui.Red.Render(d.Domain)+ui.Dim.Render("  not in manifests; reconcile: authoritative"))
			}
			for _, x := range bucketDomainImplied(d) {
				lines = append(lines, ui.IndentSub2+ui.Dim.Render(x))
			}
		}
	}
	for _, warn := range t.Warnings {
		lines = append(lines, ui.IndentItem+ui.Yellow.Render(ui.IconWarning+" "+warn))
	}
	return lines
}

// bucketDomainFields shows what a custom domain is attached with.
func bucketDomainFields(d r2.DomainChange) string {
	s := fmt.Sprintf("enabled=%v", *d.Enabled)
	if d.MinTLS != nil {
		s += " min_tls=" + *d.MinTLS
	}
	return s
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// bucketDomainImplied says what the API does on its own when a bucket's
// custom domain is attached or detached: the read-only CNAME record and
// the certificate.
func bucketDomainImplied(d r2.DomainChange) []string {
	if d.Op == "+" {
		return []string{
			"implied: + CNAME " + d.Domain + " public.r2.dev (proxied, read-only), made by the API",
			"implied: + certificate for " + d.Domain + ", issued by the API",
		}
	}
	return []string{
		"implied: - CNAME " + d.Domain + " public.r2.dev (read-only), deleted by the API",
		"implied: - certificate for " + d.Domain + ", removed by the API",
	}
}

// databaseBlock renders a database's creation, with the values it is
// created with, or its change.
func databaseBlock(t *Target) []string {
	db := t.Database
	icon, right := ui.IconAdd, "will be created"
	if !db.Create {
		icon, right = ui.IconChange, "1 to update"
	}
	lines := []string{ui.Header(icon, t.Kind, t.Name, right)}
	w := 0
	for _, l := range db.Lines {
		w = max(w, utf8.RuneCountInString(l.Key))
	}
	for _, l := range db.Lines {
		if l.Op == ui.IconAdd {
			lines = append(lines, fmt.Sprintf("%s%s %-*s  %s", ui.IndentItem, ui.Icon(l.Op), w, l.Key, l.New))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s%s %-*s  %s %s %s", ui.IndentItem, ui.Icon(l.Op), w, l.Key,
			ui.Dim.Render(l.Old), ui.Dim.Render(ui.IconArrow), ui.Bold.Render(l.New)))
	}
	return lines
}

// ruleLines renders one rule of a bucket's collection: a lifecycle rule
// with its id first.
func ruleLines(r r2.RuleLine) []string {
	id := ""
	if r.ID != "" {
		id = r.ID + "  "
	}
	note := ""
	if r.Note != "" {
		note = ui.Dim.Render("  " + r.Note)
	}
	switch r.Op {
	case "=":
		return []string{ui.IndentSub + "  " + ui.Dim.Render(id+r.New)}
	case "+":
		return []string{ui.IndentSub + ui.Icon(ui.IconAdd) + " " + ui.Green.Render(id+r.New) + note}
	case "-":
		return []string{ui.IndentSub + ui.Icon(ui.IconRemove) + " " + ui.Red.Render(id+r.Old) + note}
	}
	if r.ID == "" {
		// A CORS rule in a new order.
		return []string{ui.IndentSub + ui.Icon(ui.IconChange) + " " + r.New}
	}
	return []string{
		ui.IndentSub + ui.Icon(ui.IconChange) + " " + ui.Bold.Render(r.ID),
		ui.IndentSub2 + ui.Icon(ui.IconRemove) + " " + ui.Red.Render(r.Old),
		ui.IndentSub2 + ui.Icon(ui.IconAdd) + " " + ui.Green.Render(r.New),
	}
}

// workerBlock renders a Worker's creation or change: the routes and
// custom domains it adds or deletes, with the DNS record and certificate
// the API makes or removes for a custom domain on its own (ADR-001).
func workerBlock(t *Target) []string {
	w := t.Worker
	icon, right := ui.IconAdd, "will be created"
	if !w.Create {
		icon, right = ui.IconChange, "1 to update"
	}
	lines := []string{ui.Header(icon, t.Kind, t.Name, right)}
	if len(w.Routes) > 0 {
		lines = append(lines, ui.IndentItem+ui.Icon(ui.IconChange)+" "+ui.Bold.Render("routes"))
		for _, r := range w.Routes {
			if r.Op == "+" {
				lines = append(lines, ui.IndentSub+ui.Icon(ui.IconAdd)+" "+ui.Green.Render(r.Pattern)+ui.Dim.Render("  zone "+r.Zone.Name))
				continue
			}
			lines = append(lines, ui.IndentSub+ui.Icon(ui.IconRemove)+" "+ui.Red.Render(r.Pattern)+ui.Dim.Render("  not in manifests; reconcile: authoritative"))
			lines = append(lines, ui.IndentSub2+ui.Dim.Render(routeDeleteNote))
		}
	}
	if len(w.Domains) > 0 {
		lines = append(lines, ui.IndentItem+ui.Icon(ui.IconChange)+" "+ui.Bold.Render("custom_domains"))
		for _, d := range w.Domains {
			if d.Op == "+" {
				lines = append(lines, ui.IndentSub+ui.Icon(ui.IconAdd)+" "+ui.Green.Render(d.Hostname))
			} else {
				lines = append(lines, ui.IndentSub+ui.Icon(ui.IconRemove)+" "+ui.Red.Render(d.Hostname)+ui.Dim.Render("  not in manifests; reconcile: authoritative"))
			}
			for _, x := range domainImplied(d) {
				lines = append(lines, ui.IndentSub2+ui.Dim.Render(x))
			}
		}
	}
	for _, warn := range t.Warnings {
		lines = append(lines, ui.IndentItem+ui.Yellow.Render(ui.IconWarning+" "+warn))
	}
	return lines
}

// routeDeleteNote is shown under a route an authoritative collection
// deletes: a route can be what stands in front of an origin.
const routeDeleteNote = "requests to this pattern no longer reach the Worker; if the Worker guards an origin, they reach the origin directly"

// domainImplied says what the API does on its own when a custom domain is
// attached or detached: the read-only AAAA record and the certificate.
func domainImplied(d worker.DomainChange) []string {
	if d.Op == "+" {
		return []string{
			"implied: + AAAA " + d.Hostname + " 100:: (proxied, read-only), made by the API",
			"implied: + certificate for " + d.Hostname + ", issued by the API",
		}
	}
	return []string{
		"implied: - AAAA " + d.Hostname + " 100:: (read-only), deleted by the API",
		"implied: - certificate for " + d.Hostname + ", removed by the API",
	}
}
