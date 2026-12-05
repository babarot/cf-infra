package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/write"
)

// Step is one write apply sent for a Worker and its outcome.
type Step struct {
	// Name is create, "route <pattern>" or "custom_domain <hostname>".
	Name    string
	Outcome write.Outcome
}

// RouteStep and DomainStep name the write of a route or custom domain.
func RouteStep(pattern string) string   { return "route " + pattern }
func DomainStep(hostname string) string { return "custom_domain " + hostname }

// Apply creates the Worker if the plan says so, then sends its route and
// custom domain changes, deletions first. Before the first of those, what
// plan read is read again, and checkHosts reads again what plan read of
// the hostnames it attaches (their DNS records); if anything changed,
// nothing is sent. The first write that does not succeed stops the Worker.
func Apply(ctx context.Context, c *cf.Client, accountID string, p *Plan, checkHosts func(context.Context) error) []Step {
	var steps []Step
	run := func(name string, f func() write.Outcome) bool {
		out := f()
		steps = append(steps, Step{Name: name, Outcome: out})
		return out.Result == write.Succeeded
	}
	if p.Create && !run("create", func() write.Outcome { return create(ctx, c, accountID, p.Name) }) {
		return steps
	}
	if len(p.Routes)+len(p.Domains) == 0 {
		return steps
	}
	if err := recheck(ctx, c, accountID, p, checkHosts); err != nil {
		name := ""
		if len(p.Routes) > 0 {
			name = RouteStep(p.Routes[0].Pattern)
		} else {
			name = DomainStep(p.Domains[0].Hostname)
		}
		steps = append(steps, Step{Name: name, Outcome: write.Outcome{Result: write.Failed, Err: err}})
		return steps
	}
	for _, r := range p.Routes {
		if !run(RouteStep(r.Pattern), func() write.Outcome { return applyRoute(ctx, c, p.Name, r) }) {
			return steps
		}
	}
	for _, d := range p.Domains {
		if !run(DomainStep(d.Hostname), func() write.Outcome { return applyDomain(ctx, c, accountID, p.Name, d) }) {
			return steps
		}
	}
	return steps
}

// create sends the creation of a Worker without code. It is not sent
// again: a second one could fail on the Worker the first made.
func create(ctx context.Context, c *cf.Client, accountID, name string) write.Outcome {
	now, err := Lookup(ctx, c, accountID, name)
	if err != nil {
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("whether the Worker exists could not be read again before creating it: %w", err)}
	}
	if now != nil {
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("a Worker of that name exists, made after plan; nothing was sent; run plan again")}
	}
	raw, err := c.Write(ctx, http.MethodPost, workersPath(accountID), map[string]any{"name": name}, cf.NonIdempotent)
	if err != nil {
		return write.FromError(err)
	}
	w, err := parseWorker(raw)
	if err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but the response cannot be read: %w", err)}
	}
	if w.Name != name {
		return write.Outcome{Result: write.Mismatched, Mismatches: []string{fmt.Sprintf("name came back as %s", w.Name)}}
	}
	return write.Outcome{Result: write.Succeeded}
}

// recheck reads again what plan read of the Worker and of what it adds.
func recheck(ctx context.Context, c *cf.Client, accountID string, p *Plan, checkHosts func(context.Context) error) error {
	changed := func(what string) error {
		return fmt.Errorf("%s changed after plan; nothing was sent; run plan again", what)
	}
	w, err := Lookup(ctx, c, accountID, p.Name)
	if err != nil {
		return fmt.Errorf("the Worker could not be read again before sending: %w", err)
	}
	if w == nil {
		return fmt.Errorf("the Worker no longer exists; nothing was sent; run plan again")
	}
	patterns, hostnames := p.AddedHosts()
	if len(patterns)+len(hostnames) > 0 && (!w.DeployedRead || !w.Deployed) {
		return fmt.Errorf("the Worker reads as never deployed, which the API does not accept a route or custom domain for; nothing was sent")
	}
	if !p.Create && (!sameBool(w.WorkersDev, p.WorkersDev) || !sameBool(w.Previews, p.Previews)) {
		return changed("the Worker's workers.dev or preview setting")
	}
	routes, err := ScriptRoutes(ctx, c, accountID, p.Name)
	if err != nil {
		return fmt.Errorf("the Worker's routes could not be read again before sending: %w", err)
	}
	var had []string
	for _, r := range routes {
		if r.Script == p.Name {
			had = append(had, r.Pattern)
		}
	}
	sort.Strings(had)
	if !slices.Equal(had, p.HadRoutes) {
		return changed("the Worker's routes")
	}
	domains, err := Domains(ctx, c, accountID)
	if err != nil {
		return fmt.Errorf("the custom domains could not be read again before sending: %w", err)
	}
	var own []string
	for _, d := range domains {
		if d.Service == p.Name {
			own = append(own, d.Hostname)
		}
		if slices.Contains(hostnames, d.Hostname) {
			return changed("custom domain " + d.Hostname)
		}
	}
	sort.Strings(own)
	if !slices.Equal(own, p.HadDomains) {
		return changed("the Worker's custom domains")
	}
	zoneRoutes := map[string][]Route{}
	for _, r := range p.Routes {
		if r.Op != "+" {
			continue
		}
		list, ok := zoneRoutes[r.Zone.ID]
		if !ok {
			if list, err = ZoneRoutes(ctx, c, r.Zone.ID); err != nil {
				return fmt.Errorf("the routes of zone %s could not be read again before sending: %w", r.Zone.Name, err)
			}
			zoneRoutes[r.Zone.ID] = list
		}
		if slices.ContainsFunc(list, func(x Route) bool { return x.Pattern == r.Pattern }) {
			return changed("route " + r.Pattern)
		}
	}
	if checkHosts != nil {
		return checkHosts(ctx)
	}
	return nil
}

func sameBool(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

func applyRoute(ctx context.Context, c *cf.Client, script string, r RouteChange) write.Outcome {
	if r.Op == "-" {
		if _, err := c.Write(ctx, http.MethodDelete, zoneRoutesPath(r.Zone.ID)+"/"+url.PathEscape(r.ID), nil, cf.Idempotent); err != nil {
			return write.FromError(err)
		}
		// The response says nothing of the route: the zone's routes are
		// read back (ADR-005).
		now, err := ZoneRoutes(ctx, c, r.Zone.ID)
		if err != nil {
			return notReadBack("routes", err)
		}
		if slices.ContainsFunc(now, func(x Route) bool { return x.ID == r.ID }) {
			return write.Outcome{Result: write.Mismatched, Mismatches: []string{"the route is still listed"}}
		}
		return write.Outcome{Result: write.Succeeded}
	}
	// A creation is not sent again: a second one would fail on the route
	// the first made.
	raw, err := c.Write(ctx, http.MethodPost, zoneRoutesPath(r.Zone.ID), map[string]any{"pattern": r.Pattern, "script": script}, cf.NonIdempotent)
	if err != nil {
		out := write.FromError(err)
		switch {
		case hasCode(err, codeRouteExists):
			out.Err = fmt.Errorf("a route of this pattern was made after plan; run plan again: %w", err)
		case hasCode(err, codeRouteNoWorker):
			out.Err = fmt.Errorf("the API says the Worker does not exist or was never deployed: %w", err)
		}
		return out
	}
	var got Route
	if err := json.Unmarshal(raw, &got); err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but the response cannot be read: %w", err)}
	}
	if got.Pattern == "" || got.Script == "" {
		// The response measured holds id, pattern and script; should it hold the ID only,
		// the route is read back by it.
		if got.ID == "" {
			return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but the response has no ID")}
		}
		list, err := ZoneRoutes(ctx, c, r.Zone.ID)
		if err != nil {
			return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but could not be read back: %w", err)}
		}
		i := slices.IndexFunc(list, func(x Route) bool { return x.ID == got.ID })
		if i < 0 {
			return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but the zone's routes do not hold it")}
		}
		got = list[i]
	}
	var diff []string
	if got.Pattern != r.Pattern {
		diff = append(diff, fmt.Sprintf("pattern came back as %s", got.Pattern))
	}
	if got.Script != script {
		diff = append(diff, fmt.Sprintf("script came back as %s", got.Script))
	}
	if len(diff) > 0 {
		return write.Outcome{Result: write.Mismatched, Mismatches: diff}
	}
	return write.Outcome{Result: write.Succeeded}
}

// notReadBack is the outcome of a write that was sent but whose result
// could not be read.
func notReadBack(what string, err error) write.Outcome {
	return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was sent, but the %s could not be read back: %w", what, err)}
}

func applyDomain(ctx context.Context, c *cf.Client, accountID, service string, d DomainChange) write.Outcome {
	if d.Op == "-" {
		if _, err := c.Write(ctx, http.MethodDelete, domainsPath(accountID)+"/"+url.PathEscape(d.ID), nil, cf.Idempotent); err != nil {
			return write.FromError(err)
		}
		// The response has no body (204): the account's custom domains
		// are read back (ADR-005).
		now, err := Domains(ctx, c, accountID)
		if err != nil {
			return notReadBack("custom domains", err)
		}
		if slices.ContainsFunc(now, func(x Domain) bool { return x.ID == d.ID }) {
			return write.Outcome{Result: write.Mismatched, Mismatches: []string{"the custom domain is still listed"}}
		}
		return write.Outcome{Result: write.Succeeded}
	}
	// override_existing_origin is never sent: the API then refuses a
	// hostname of another Worker (100116) instead of moving it.
	body := map[string]any{"hostname": d.Hostname, "service": service, "zone_id": d.Zone.ID, "environment": "production"}
	raw, err := c.Write(ctx, http.MethodPut, domainsPath(accountID), body, cf.Idempotent)
	if err != nil {
		out := write.FromError(err)
		switch {
		case hasCode(err, codeDomainInUse):
			out.Err = fmt.Errorf("the hostname became another Worker's custom domain after plan; run plan again: %w", err)
		case hasCode(err, codeDomainRecords):
			out.Err = fmt.Errorf("the hostname has a DNS record the custom domain collides with; run plan again: %w", err)
		case hasCode(err, codeDomainNoDeployment):
			out.Err = fmt.Errorf("the API says the Worker was never deployed: %w", err)
		}
		return out
	}
	var got Domain
	if err := json.Unmarshal(raw, &got); err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was attached, but the response cannot be read: %w", err)}
	}
	var diff []string
	if got.Hostname != d.Hostname {
		diff = append(diff, fmt.Sprintf("hostname came back as %s", got.Hostname))
	}
	if got.Service != service {
		diff = append(diff, fmt.Sprintf("service came back as %s", got.Service))
	}
	if len(diff) > 0 {
		return write.Outcome{Result: write.Mismatched, Mismatches: diff}
	}
	return write.Outcome{Result: write.Succeeded}
}
