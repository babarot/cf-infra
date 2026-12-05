package infra

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/worker"
)

// workerName is how a Worker target is named: its account and name.
func workerName(account, name string) string {
	if account != "" {
		return account + "/" + name
	}
	return name
}

// planWorkers resolves the accounts of the Worker targets, reads each
// Worker by name and plans it. A name the Workers API does not know is
// planned as a creation: names are unique in an account, so the read by
// name establishes absence (ADR-011).
func (e *Engine) planWorkers(ctx context.Context, res *PlanResult, set *manifest.Set, accounts *accountCache, wr *workerReader) error {
	var targets []*Target
	for _, t := range res.Targets {
		if t.workerDoc != nil {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	list, err := accounts.get(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return context.Canceled
		}
		return fmt.Errorf("accounts cannot be listed: %s", describe(err))
	}
	for _, t := range targets {
		a, err := resolve.FindAccount(list, t.workerDoc.Metadata.Account)
		if err != nil {
			t.Err = err
			continue
		}
		t.account = a
		t.Name = workerName(a.Name, t.workerDoc.Metadata.Name)
	}
	for i, t := range targets {
		for _, o := range targets[i+1:] {
			if t.Err == nil && o.Err == nil && t.account.ID == o.account.ID && t.workerDoc.Metadata.Name == o.workerDoc.Metadata.Name {
				msg := fmt.Errorf("%s %s is written by two documents; a Worker is written by one", t.Kind, t.Name)
				t.Err, o.Err = msg, msg
			}
		}
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchConcurrency)
	for _, t := range targets {
		if t.Err != nil {
			continue
		}
		g.Go(func() error {
			began := e.now()
			e.planWorker(gctx, t, set, wr)
			t.elapsed = e.now().Sub(began)
			return nil
		})
	}
	_ = g.Wait()
	if ctx.Err() != nil {
		return context.Canceled
	}
	return nil
}

// planWorker reads a Worker, its routes and the account's custom domains,
// what plan needs of each route and custom domain it would add, and plans
// it.
func (e *Engine) planWorker(ctx context.Context, t *Target, set *manifest.Set, wr *workerReader) {
	m := t.workerDoc.Metadata
	spec := t.workerDoc.Spec
	acc := t.account.ID
	w, err := wr.lookup(ctx, acc, m.Name)
	if err != nil {
		t.Err = fmt.Errorf("the Worker cannot be read: %s", describeWith(err, worker.ReadPermission))
		return
	}
	in := worker.Input{
		Name: m.Name, Spec: spec, RoutesMode: t.workerDoc.RoutesMode(), DomainsMode: t.workerDoc.CustomDomainsMode(),
		Worker: w, RouteInfo: map[string]worker.RouteInfo{}, HostInfo: map[string]worker.HostInfo{},
		ZoneOf: func(host string) (worker.Zone, bool) {
			z, ok := wr.zoneOf(ctx, acc, host)
			return z, ok
		},
	}
	if w != nil {
		// The routes and custom domains are read whether the manifest writes
		// them or not: the check of workers.dev against Access needs every
		// hostname the Worker answers for.
		routes, routesErr := worker.ScriptRoutes(ctx, e.Client, acc, m.Name)
		domains, domainsErr := wr.domains(ctx, acc)
		switch {
		case routesErr != nil && spec.Routes != nil:
			t.Err = fmt.Errorf("the Worker's routes cannot be read: %s", describeWith(routesErr, worker.ReadPermission))
			return
		case domainsErr != nil && spec.CustomDomains != nil:
			t.Err = fmt.Errorf("the account's custom domains cannot be read: %s", describeWith(domainsErr, worker.ReadPermission))
			return
		}
		t.workerHostsRead = routesErr == nil && domainsErr == nil
		in.Routes, in.Domains = routes, domains
		have := map[string]bool{}
		for _, r := range routes {
			if r.Script == m.Name {
				have[r.Pattern] = true
			}
		}
		for _, r := range spec.RouteList() {
			if !have[r.Pattern] {
				in.RouteInfo[r.Pattern] = wr.routeInfo(ctx, acc, r.Pattern)
			}
		}
		own := map[string]bool{}
		for _, d := range domains {
			if d.Service == m.Name {
				own[d.Hostname] = true
			}
		}
		for _, d := range spec.CustomDomainList() {
			if !own[d.Hostname] {
				in.HostInfo[d.Hostname] = wr.hostInfo(ctx, acc, d.Hostname, set)
				continue
			}
			// A custom domain it has is still an error when a Zone manifest
			// writes a record of the hostname (ADR-011).
			if z, ok := wr.zoneOf(ctx, acc, d.Hostname); ok {
				if found := manifestRecords(set, z.Name, d.Hostname); len(found) > 0 {
					t.Err = fmt.Errorf("custom domain %s is also written as %s; a hostname is a custom domain or a record, not both", d.Hostname, strings.Join(found, " and "))
					return
				}
			}
		}
	}
	t.Worker = worker.Build(in)
	t.workerState = w
	if len(t.Worker.Errors) > 0 {
		t.Err = errors.New(strings.Join(t.Worker.Errors, "\n"))
		return
	}
	if len(t.Worker.Waiting) > 0 {
		t.Warnings = append(t.Warnings, fmt.Sprintf("%s wait: a Worker that was never deployed accepts no route or custom domain, so they are added by the plan after the application's first deploy",
			strings.Join(t.Worker.Waiting, ", ")))
	}
}

// workerReader reads, for plan, each Worker, each zone's routes and DNS
// records, and each account's zones, custom domains and Access
// applications once.
type workerReader struct {
	c     *cf.Client
	mu    sync.Mutex
	cache map[string]*readEntry
}

type readEntry struct {
	once sync.Once
	v    any
	err  error
}

func newWorkerReader(c *cf.Client) *workerReader {
	return &workerReader{c: c, cache: map[string]*readEntry{}}
}

func (wr *workerReader) get(key string, read func() (any, error)) (any, error) {
	wr.mu.Lock()
	e, ok := wr.cache[key]
	if !ok {
		e = &readEntry{}
		wr.cache[key] = e
	}
	wr.mu.Unlock()
	e.once.Do(func() { e.v, e.err = read() })
	return e.v, e.err
}

func (wr *workerReader) lookup(ctx context.Context, accountID, name string) (*worker.Worker, error) {
	v, err := wr.get("worker\x00"+accountID+"\x00"+name, func() (any, error) { return worker.Lookup(ctx, wr.c, accountID, name) })
	w, _ := v.(*worker.Worker)
	return w, err
}

func (wr *workerReader) domains(ctx context.Context, accountID string) ([]worker.Domain, error) {
	v, err := wr.get("domains\x00"+accountID, func() (any, error) { return worker.Domains(ctx, wr.c, accountID) })
	d, _ := v.([]worker.Domain)
	return d, err
}

func (wr *workerReader) zoneRoutes(ctx context.Context, zoneID string) ([]worker.Route, error) {
	v, err := wr.get("routes\x00"+zoneID, func() (any, error) { return worker.ZoneRoutes(ctx, wr.c, zoneID) })
	r, _ := v.([]worker.Route)
	return r, err
}

func (wr *workerReader) records(ctx context.Context, zoneID string) ([]dns.Record, error) {
	v, err := wr.get("records\x00"+zoneID, func() (any, error) { return dns.Fetch(ctx, wr.c, zoneID) })
	r, _ := v.([]dns.Record)
	return r, err
}

func (wr *workerReader) applications(ctx context.Context, accountID string) ([]access.Object, error) {
	v, err := wr.get("apps\x00"+accountID, func() (any, error) { return access.FetchApplications(ctx, wr.c, accountID) })
	a, _ := v.([]access.Object)
	return a, err
}

func (wr *workerReader) zones(ctx context.Context) ([]resolve.Zone, error) {
	v, err := wr.get("zones", func() (any, error) { return resolve.Zones(ctx, wr.c) })
	z, _ := v.([]resolve.Zone)
	return z, err
}

// zoneOf finds the zone of the account a hostname, perhaps a wildcard, is
// in: the longest zone name it ends with.
func (wr *workerReader) zoneOf(ctx context.Context, accountID, host string) (worker.Zone, bool) {
	zones, err := wr.zones(ctx)
	if err != nil {
		return worker.Zone{}, false
	}
	host = strings.TrimPrefix(strings.TrimPrefix(host, "*"), ".")
	var best resolve.Zone
	for _, z := range zones {
		if z.AccountID == accountID && (host == z.Name || strings.HasSuffix(host, "."+z.Name)) && len(z.Name) > len(best.Name) {
			best = z
		}
	}
	return worker.Zone{ID: best.ID, Name: best.Name}, best.ID != ""
}

// zonesFor returns the zones of the account a hostname's routes can be
// in: the zone holding it, and for a wildcard every zone under it too,
// since *.example.com covers the hostnames of sub.example.com.
func (wr *workerReader) zonesFor(ctx context.Context, accountID, host string) ([]worker.Zone, error) {
	zones, err := wr.zones(ctx)
	if err != nil {
		return nil, err
	}
	var out []worker.Zone
	if z, ok := wr.zoneOf(ctx, accountID, host); ok {
		out = append(out, z)
	}
	if base, ok := strings.CutPrefix(host, "*"); ok {
		base = strings.TrimPrefix(base, ".")
		for _, z := range zones {
			if z.AccountID == accountID && strings.HasSuffix(z.Name, "."+base) && !slices.ContainsFunc(out, func(x worker.Zone) bool { return x.ID == z.ID }) {
				out = append(out, worker.Zone{ID: z.ID, Name: z.Name})
			}
		}
	}
	return out, nil
}

// routeInfo finds the zone of a pattern the Worker does not have, and the
// route of that pattern if another Worker has it.
func (wr *workerReader) routeInfo(ctx context.Context, accountID, pattern string) worker.RouteInfo {
	host, _ := manifest.PatternHost(pattern)
	if _, err := wr.zones(ctx); err != nil {
		return worker.RouteInfo{Err: fmt.Sprintf("zones cannot be listed, so the zone of route %s is not known: %s", pattern, describe(err))}
	}
	z, ok := wr.zoneOf(ctx, accountID, host)
	if !ok {
		return worker.RouteInfo{Err: fmt.Sprintf("no zone of the account that the token can see holds the hostname of route %s", pattern)}
	}
	routes, err := wr.zoneRoutes(ctx, z.ID)
	if err != nil {
		return worker.RouteInfo{Err: fmt.Sprintf("the routes of zone %s cannot be read: %s", z.Name, describeWith(err, worker.RoutesReadPermission))}
	}
	info := worker.RouteInfo{Zone: z}
	for _, r := range routes {
		if r.Pattern == pattern {
			info.Taken, info.Owner = true, r.Script
		}
	}
	return info
}

// hostInfo finds the zone of a hostname a Worker or a bucket would attach
// as a custom domain, and the records it would collide with: an A, AAAA or CNAME, read-only ones
// included, since one of those belongs to another custom domain (of a
// bucket, which the Workers list does not show), and the API attaches
// next to an AAAA without refusing (as measured). A Zone manifest that
// writes such a record is a collision too.
func (wr *workerReader) hostInfo(ctx context.Context, accountID, hostname string, set *manifest.Set) worker.HostInfo {
	if _, err := wr.zones(ctx); err != nil {
		return worker.HostInfo{Err: fmt.Sprintf("zones cannot be listed, so the zone of custom domain %s is not known: %s", hostname, describe(err))}
	}
	z, ok := wr.zoneOf(ctx, accountID, hostname)
	if !ok {
		return worker.HostInfo{Err: fmt.Sprintf("no zone of the account that the token can see holds custom domain %s", hostname)}
	}
	info := worker.HostInfo{Zone: worker.Zone{ID: z.ID, Name: z.Name}}
	records, err := wr.records(ctx, z.ID)
	if err != nil {
		return worker.HostInfo{Err: fmt.Sprintf("the DNS records of zone %s cannot be read, so whether custom domain %s collides with one is not known: %s", z.Name, hostname, describe(err))}
	}
	var found []string
	for _, r := range records {
		if r.Name != hostname || !collides(r.Type) {
			continue
		}
		switch {
		case r.R2Bucket != "":
			found = append(found, "the custom domain of R2 bucket "+r2BucketOfRecord(r.R2Bucket))
		case r.ReadOnly:
			found = append(found, "a read-only "+r.Type+" record (made for another custom domain)")
		default:
			found = append(found, article(r.Type)+" "+r.Type+" record")
		}
	}
	found = append(found, manifestRecords(set, z.Name, hostname)...)
	info.Collision = strings.Join(slices.Compact(found), " and ")
	return info
}

// manifestRecords describes the A, AAAA and CNAME records of a hostname
// that a Zone manifest writes.
func manifestRecords(set *manifest.Set, zone, hostname string) []string {
	var found []string
	for _, zd := range set.Zones {
		if strings.TrimSuffix(strings.ToLower(zd.Metadata.Name), ".") != zone {
			continue
		}
		for _, r := range zd.Spec.RecordList() {
			if n, err := manifest.FQDN(zone, r.Name); err == nil && n == hostname && collides(r.Type) {
				found = append(found, article(r.Type)+" "+r.Type+" record written at "+zd.Source.String())
			}
		}
	}
	return found
}

// r2BucketOfRecord names the bucket a record's meta.r2_bucket points to:
// the name, prefixed with "<jurisdiction>_" outside the default
// jurisdiction, as measured ("eu_images"). A bucket name has no "_".
func r2BucketOfRecord(meta string) string {
	if j, name, ok := strings.Cut(meta, "_"); ok {
		return name + " in jurisdiction " + j
	}
	return meta
}

func article(recordType string) string {
	if recordType == "CNAME" {
		return "a"
	}
	return "an"
}

func collides(recordType string) bool {
	return recordType == "A" || recordType == "AAAA" || recordType == "CNAME"
}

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
