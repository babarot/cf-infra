package infra

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"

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
