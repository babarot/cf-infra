package infra

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/worker"
)

// checkWorkersDev applies ADR-011's rule on workers.dev and preview URLs,
// which reach a Worker without passing Access. A plan that adds a route or
// custom domain to an exposed Worker for a hostname Access protects, or an
// Access application that starts protecting a hostname an exposed Worker
// answers for, is a plan error; an exposure plan does not change is a
// warning. Protection is judged on the applications' domains after apply,
// remote and in the manifests together.
func (e *Engine) checkWorkersDev(ctx context.Context, res *PlanResult, wr *workerReader) {
	for _, t := range res.Targets {
		if t.workerDoc != nil && t.Err == nil && t.Worker != nil && !t.Worker.Create {
			e.checkWorker(ctx, res, t, wr)
		}
	}
	for _, t := range res.Targets {
		if t.app != nil && t.Err == nil && t.Access.HasChanges() {
			e.checkApplication(ctx, res, t, wr)
		}
	}
}

// protection is a hostname an Access application protects, perhaps with a
// path, and the application.
type protection struct {
	domain string
	app    string
}

// protections are the account's protected hostnames after apply.
func protections(ctx context.Context, res *PlanResult, accountID string, wr *workerReader) ([]protection, error) {
	apps, err := wr.applications(ctx, accountID)
	if err != nil {
		return nil, err
	}
	var out []protection
	for _, a := range apps {
		for _, h := range access.Hostnames(a.Raw) {
			out = append(out, protection{domain: h, app: a.Name})
		}
	}
	for _, t := range res.Targets {
		if t.app != nil && t.account.ID == accountID {
			for _, d := range appDomains(t) {
				out = append(out, protection{domain: d, app: t.Name})
			}
		}
	}
	return out, nil
}

// protectedBy returns the applications that protect a route pattern or a
// custom domain (a hostname with no path, which is the whole hostname).
func protectedBy(ps []protection, pattern string) []string {
	host, path := manifest.PatternHost(pattern)
	if path == "" {
		path = "/*"
	}
	var names []string
	for _, p := range ps {
		ah, ap, _ := strings.Cut(p.domain, "/")
		if hostMatches(host, ah) && pathsOverlap(path, ap) && !slices.Contains(names, p.app) {
			names = append(names, p.app)
		}
	}
	sort.Strings(names)
	return names
}

// pathsOverlap reports whether a route's path and an Access application's
// path (without its leading slash; empty for the whole hostname) can match
// the same request. A route path ending in "*" is a prefix, otherwise
// exact; an application's path covers what starts with it. A wildcard
// elsewhere cannot be judged, which counts as overlapping, so that a
// bypass is never ruled out on a guess.
func pathsOverlap(route, app string) bool {
	if app == "" {
		return true
	}
	app = "/" + app
	if strings.Contains(strings.TrimSuffix(route, "*"), "*") || strings.Contains(strings.TrimSuffix(app, "*"), "*") {
		return true
	}
	app = strings.TrimSuffix(app, "*")
	if prefix, ok := strings.CutSuffix(route, "*"); ok {
		return strings.HasPrefix(app, prefix) || strings.HasPrefix(prefix, app)
	}
	return strings.HasPrefix(route, app)
}

func (e *Engine) checkWorker(ctx context.Context, res *PlanResult, t *Target, wr *workerReader) {
	patterns, hostnames := t.Worker.AddedHosts()
	added := append(append([]string{}, patterns...), hostnames...)
	w := t.workerState
	exposed, ok := w.Exposed()
	if !ok {
		if len(added) > 0 {
			t.Err = fmt.Errorf("the workers.dev and preview settings of Worker %s cannot be read, so whether they reach it without passing Access is not known; its routes and custom domains are not added", t.workerDoc.Metadata.Name)
		} else {
			t.Warnings = append(t.Warnings, "the workers.dev and preview settings cannot be read, so whether they reach the Worker without passing Access was not checked")
		}
		return
	}
	if !exposed {
		return
	}
	what, is := exposureName(w)
	ps, err := protections(ctx, res, t.account.ID, wr)
	if err != nil {
		if len(added) > 0 {
			t.Err = fmt.Errorf("%s %s enabled, and the account's Access applications cannot be read (%s), so whether Access protects the routes and custom domains this plan adds is not known; they are not added", what, is, describe(err))
		} else {
			t.Warnings = append(t.Warnings, fmt.Sprintf("%s %s enabled, and the account's Access applications cannot be read (%s), so whether Access protects the Worker's hostnames was not checked", what, is, describe(err)))
		}
		return
	}
	var errs []string
	for _, a := range added {
		if names := protectedBy(ps, a); len(names) > 0 {
			errs = append(errs, fmt.Sprintf("%s is protected by the Access application %s", a, strings.Join(names, ", ")))
		}
	}
	if len(errs) > 0 {
		t.Err = fmt.Errorf("%s of Worker %s %s enabled, and this plan adds hostnames that Access protects (%s); the %s address reaches the Worker without passing Access. Disable %s in the application's configuration and deploy, or remove these routes and custom domains from the manifest",
			what, t.workerDoc.Metadata.Name, is, strings.Join(errs, "; "), what, what)
		return
	}
	if len(added) > 0 {
		// Apply reads the Access applications again before adding them, in
		// case one came to protect them after plan (ADR-005).
		t.workerAccessCheck = func(ctx context.Context) error {
			ps, err := protections(ctx, res, t.account.ID, newWorkerReader(e.Client))
			if err != nil {
				return fmt.Errorf("the account's Access applications could not be read again before sending (%s); nothing was sent", describe(err))
			}
			for _, a := range added {
				if names := protectedBy(ps, a); len(names) > 0 {
					return fmt.Errorf("after plan, the Access application %s came to protect %s, which %s of the Worker would reach without passing Access; nothing was sent; run plan again", strings.Join(names, ", "), a, what)
				}
			}
			return nil
		}
	}
	if !t.workerHostsRead {
		t.Warnings = append(t.Warnings, fmt.Sprintf("%s %s enabled, and the Worker's routes or custom domains cannot be read, so whether Access protects one of them was not checked", what, is))
		return
	}
	hosts := append(append([]string{}, t.Worker.HadRoutes...), t.Worker.HadDomains...)
	var prot, open []string
	for _, h := range hosts {
		if names := protectedBy(ps, h); len(names) > 0 {
			prot = append(prot, fmt.Sprintf("%s (Access application %s)", h, strings.Join(names, ", ")))
		} else {
			open = append(open, h)
		}
	}
	switch {
	case len(prot) > 0:
		t.Warnings = append(t.Warnings, fmt.Sprintf("%s %s enabled, and Access protects %s; the %s address reaches the Worker without passing Access", what, is, strings.Join(prot, ", "), what))
	case len(open) > 0:
		t.Warnings = append(t.Warnings, fmt.Sprintf("%s %s enabled, so the Worker is also reachable at its %s address", what, is, what))
	}
}

// exposureName names what reaches a Worker without passing Access, with
// the verb that agrees with it.
func exposureName(w *worker.Worker) (string, string) {
	switch {
	case *w.WorkersDev && *w.Previews:
		return "workers.dev and preview URLs", "are"
	case *w.WorkersDev:
		return "workers.dev", "is"
	}
	return "preview URLs", "are"
}

// checkApplication errs an Access application that starts protecting a
// hostname (it is created, or its domain moves there) while a Worker
// exposed on workers.dev or preview URLs answers for that hostname, now or
// after this plan: protection added in front of such a Worker would not
// hold. Access is applied before Workers, so the Worker's routes and custom
// domains as they are now count too, in case a later deletion fails. What
// cannot be read is a warning, since an application plan does not need the
// Workers permissions otherwise. When the check ran, apply runs it again
// just before sending the application (ADR-005).
func (e *Engine) checkApplication(ctx context.Context, res *PlanResult, t *Target, wr *workerReader) {
	if t.app.Spec.Domain == nil {
		return
	}
	domain := *t.app.Spec.Domain
	if !t.Access.Create && slices.Contains(t.Access.Domains, domain) {
		return
	}
	bad, notChecked := exposedWorkers(ctx, res, t, domain, wr)
	switch {
	case len(bad) > 0:
		t.Err = fmt.Errorf("this plan makes the Access application protect %s, but %s answers for it, and its workers.dev or preview address reaches it without passing Access, so the protection would not hold. Disable workers.dev and preview URLs in the application's configuration and deploy, or remove the Access application from the manifest. The zone's records and the Workers that depend on this application are left out of the plan with it",
			domain, strings.Join(bad, ", "))
	case notChecked != "":
		t.Warnings = append(t.Warnings, fmt.Sprintf("%s, so whether workers.dev or preview URLs reach a Worker on %s without passing Access was not checked", notChecked, domain))
	default:
		t.accessRecheck = func(ctx context.Context) error {
			bad, notChecked := exposedWorkers(ctx, res, t, domain, newWorkerReader(e.Client))
			switch {
			case len(bad) > 0:
				return fmt.Errorf("after plan, %s came to answer for %s with workers.dev or preview URLs enabled, which reach it without passing Access; nothing was sent; run plan again", strings.Join(bad, ", "), domain)
			case notChecked != "":
				return fmt.Errorf("whether workers.dev or preview URLs reach a Worker on %s could not be read again before sending (%s); nothing was sent", domain, notChecked)
			}
			return nil
		}
	}
}

// exposedWorkers returns the Workers exposed on workers.dev or preview
// URLs that answer for an application's domain, or why that cannot be
// told.
func exposedWorkers(ctx context.Context, res *PlanResult, t *Target, domain string, wr *workerReader) (bad []string, notChecked string) {
	host, _, _ := strings.Cut(domain, "/")
	// What cannot be read is noted and the rest still read, so that an
	// exposure already found is not lost to a later failed read.
	note := func(why string) {
		if notChecked == "" {
			notChecked = why
		}
	}
	ps := []protection{{domain: domain, app: t.Name}}
	scripts := map[string]bool{}
	// Workers in the manifests that this plan adds a route or custom domain
	// for on this hostname.
	for _, o := range res.Targets {
		if o.workerDoc == nil || o.Err != nil || o.Worker == nil || o.account.ID != t.account.ID {
			continue
		}
		patterns, hostnames := o.Worker.AddedHosts()
		for _, a := range append(patterns, hostnames...) {
			if len(protectedBy(ps, a)) > 0 {
				scripts[o.workerDoc.Metadata.Name] = true
			}
		}
	}
	zones, err := wr.zonesFor(ctx, t.account.ID, host)
	if err != nil {
		note(fmt.Sprintf("zones cannot be listed (%s)", describe(err)))
	}
	if err == nil && len(zones) == 0 {
		note(fmt.Sprintf("no zone of the account that the token can see holds %s, so its routes cannot be read", host))
	}
	for _, z := range zones {
		routes, err := wr.zoneRoutes(ctx, z.ID)
		if err != nil {
			note(fmt.Sprintf("the routes of zone %s cannot be read (%s)", z.Name, describeWith(err, worker.RoutesReadPermission)))
			continue
		}
		for _, r := range routes {
			if r.Script != "" && len(protectedBy(ps, r.Pattern)) > 0 {
				scripts[r.Script] = true
			}
		}
	}
	domains, err := wr.domains(ctx, t.account.ID)
	if err != nil {
		note(fmt.Sprintf("the account's custom domains cannot be read (%s)", describeWith(err, worker.ReadPermission)))
	}
	for _, d := range domains {
		if len(protectedBy(ps, d.Hostname)) > 0 {
			scripts[d.Service] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(scripts)) {
		w, err := wr.lookup(ctx, t.account.ID, name)
		if err != nil {
			note(fmt.Sprintf("Worker %s cannot be read (%s)", name, describeWith(err, worker.ReadPermission)))
			continue
		}
		if w == nil {
			continue
		}
		exposed, ok := w.Exposed()
		if !ok {
			note(fmt.Sprintf("the workers.dev and preview settings of Worker %s cannot be read", name))
			continue
		}
		if exposed {
			what, _ := exposureName(w)
			bad = append(bad, fmt.Sprintf("Worker %s (%s enabled)", name, what))
		}
	}
	return bad, notChecked
}

// exposure warns when r2.dev reaches a bucket that an Access application
// protects through one of its custom domains: the r2.dev address does not
// pass Access (ADR-011). The custom domains and the applications are taken
// as they will be after apply: the ones the bucket has and the plan
// attaches, and the remote applications with the manifests' domains. What
// cannot be read is reported as not checked, never taken as unprotected.
func (e *Engine) exposure(ctx context.Context, res *PlanResult, t *Target, wr *workerReader) []string {
	p := t.Bucket
	m := t.bucketDoc.Metadata
	current := p.Before.CustomDomains
	if !p.Create && t.bucketDoc.Spec.CustomDomains == nil {
		var err error
		if current, err = r2.FetchCustomDomains(ctx, e.Client, t.account.ID, m.BucketJurisdiction(), m.Name); err != nil {
			return []string{fmt.Sprintf("r2.dev is enabled, and the bucket's custom domains cannot be read (%s), so whether Access protects one of them was not checked", describeWith(err, r2.ReadPermission))}
		}
	}
	detached := map[string]bool{}
	var domains []string
	for _, d := range p.Domains {
		switch d.Op {
		case "-":
			detached[d.Domain] = true
		case "+":
			domains = append(domains, d.Domain)
		}
	}
	for _, d := range current {
		if !detached[d.Domain] {
			domains = append(domains, d.Domain)
		}
	}
	if len(domains) == 0 {
		return nil
	}
	sort.Strings(domains)
	ps, err := protections(ctx, res, t.account.ID, wr)
	if err != nil {
		return []string{fmt.Sprintf("r2.dev is enabled, and the account's Access applications cannot be read (%s), so whether Access protects the bucket's custom domains (%s) was not checked", describe(err), strings.Join(domains, ", "))}
	}
	var out []string
	for _, d := range domains {
		if names := protectedBy(ps, d); len(names) > 0 {
			out = append(out, fmt.Sprintf("r2.dev is enabled, and the custom domain %s is protected by the Access application %s; the r2.dev address reaches the bucket without passing Access", d, strings.Join(names, ", ")))
		}
	}
	return out
}
