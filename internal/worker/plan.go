package worker

import (
	"fmt"
	"slices"
	"sort"

	"github.com/babarot/cf-infra/internal/manifest"
)

// Zone is the zone a route's or custom domain's hostname is in.
type Zone struct {
	ID   string
	Name string
}

// RouteInfo is what plan found for a pattern the Worker does not have:
// the zone its hostname is in, and the route of that pattern if another
// Worker has it.
type RouteInfo struct {
	Zone Zone
	// Err says why the route cannot be created, such as no zone the token
	// sees holding its hostname.
	Err string
	// Owner is the Worker an existing route of the pattern points to; ""
	// with Taken for a route that points to no Worker.
	Owner string
	Taken bool
}

// HostInfo is what plan found for a hostname the Worker does not have as
// a custom domain: its zone, and a record the attach would collide with.
type HostInfo struct {
	Zone Zone
	Err  string
	// Collision describes the records of the hostname that block it; ""
	// for none.
	Collision string
}

// RouteChange is a route plan creates ("+") or deletes ("-").
type RouteChange struct {
	Op      string
	Pattern string
	// ID is the route deleted.
	ID   string
	Zone Zone
}

// DomainChange is a custom domain plan attaches ("+") or detaches ("-").
type DomainChange struct {
	Op       string
	Hostname string
	// ID is the custom domain detached.
	ID   string
	Zone Zone
}

// Plan is the planned change of one Worker.
type Plan struct {
	Name   string
	Create bool
	// Routes and Domains are the changes, deletions first.
	Routes  []RouteChange
	Domains []DomainChange
	// Waiting are the routes and custom domains of a Worker this plan
	// creates. A Worker that was never deployed accepts neither, so they
	// are added by the plan after the application's first deploy.
	Waiting []string
	// What plan read, which apply reads again before writing (ADR-005):
	// the Worker's route patterns and custom domain hostnames, sorted,
	// and its workers.dev and preview settings.
	HadRoutes  []string
	HadDomains []string
	WorkersDev *bool
	Previews   *bool
	// AuthoritativeRoutes and AuthoritativeDomains say a collection is
	// authoritative, for the notes of a deletion.
	AuthoritativeRoutes  bool
	AuthoritativeDomains bool
	Errors               []string
}

// Input is what Build compares.
type Input struct {
	Name        string
	Spec        manifest.WorkerSpec
	RoutesMode  string
	DomainsMode string
	// Worker is the Worker as read; nil when no Worker has the name and
	// plan creates it.
	Worker *Worker
	// Routes are the Worker's routes in every zone; Domains the custom
	// domains of every Worker of the account.
	Routes  []Route
	Domains []Domain
	// RouteInfo and HostInfo hold, for each pattern and hostname written
	// that the Worker does not have, what plan found.
	RouteInfo map[string]RouteInfo
	HostInfo  map[string]HostInfo
	// ZoneOf finds the zone of a hostname among the zones the token sees,
	// for a route an authoritative collection deletes.
	ZoneOf func(host string) (Zone, bool)
}

// Build compares a manifest with the Worker.
func Build(in Input) *Plan {
	p := &Plan{Name: in.Name}
	s := in.Spec
	if in.Worker == nil {
		p.Create = true
		for _, r := range s.RouteList() {
			p.Waiting = append(p.Waiting, "route "+r.Pattern)
		}
		for _, d := range s.CustomDomainList() {
			p.Waiting = append(p.Waiting, "custom domain "+d.Hostname)
		}
		return p
	}
	w := in.Worker
	p.WorkersDev, p.Previews = w.WorkersDev, w.Previews
	if w.Name != in.Name {
		p.Errors = append(p.Errors, fmt.Sprintf("Worker %s was read by name, but the API returned Worker %s", in.Name, w.Name))
		return p
	}
	have := map[string]Route{}
	for _, r := range in.Routes {
		if r.Script == in.Name {
			have[r.Pattern] = r
			p.HadRoutes = append(p.HadRoutes, r.Pattern)
		}
	}
	sort.Strings(p.HadRoutes)
	own := map[string]Domain{}
	for _, d := range in.Domains {
		if d.Service == in.Name {
			own[d.Hostname] = d
			p.HadDomains = append(p.HadDomains, d.Hostname)
		}
	}
	sort.Strings(p.HadDomains)

	var adds []string
	if s.Routes != nil {
		want := map[string]bool{}
		for _, r := range s.RouteList() {
			want[r.Pattern] = true
		}
		if in.RoutesMode == manifest.Authoritative {
			p.AuthoritativeRoutes = true
			for _, pat := range p.HadRoutes {
				if want[pat] {
					continue
				}
				host, _ := manifest.PatternHost(pat)
				z, ok := in.ZoneOf(host)
				if !ok {
					p.Errors = append(p.Errors, fmt.Sprintf("route %s of Worker %s is in a zone the token cannot see, so reconcile.routes: authoritative cannot delete it; give the token that zone, or write the route in the manifest", pat, in.Name))
					continue
				}
				p.Routes = append(p.Routes, RouteChange{Op: "-", Pattern: pat, ID: have[pat].ID, Zone: z})
			}
		}
		for _, r := range s.RouteList() {
			if _, ok := have[r.Pattern]; ok {
				continue
			}
			info := in.RouteInfo[r.Pattern]
			switch {
			case info.Err != "":
				p.Errors = append(p.Errors, info.Err)
			case info.Taken && info.Owner != "":
				p.Errors = append(p.Errors, fmt.Sprintf("route %s points to Worker %s; cf-infra does not move a route to another Worker. Remove it from the manifest, or delete it from Worker %s first", r.Pattern, info.Owner, info.Owner))
			case info.Taken:
				p.Errors = append(p.Errors, fmt.Sprintf("route %s exists and points to no Worker; cf-infra does not take it over. Delete it first, or remove it from the manifest", r.Pattern))
			default:
				p.Routes = append(p.Routes, RouteChange{Op: "+", Pattern: r.Pattern, Zone: info.Zone})
				adds = append(adds, "route "+r.Pattern)
			}
		}
	}
	if s.CustomDomains != nil {
		want := map[string]bool{}
		for _, d := range s.CustomDomainList() {
			want[d.Hostname] = true
		}
		if in.DomainsMode == manifest.Authoritative {
			p.AuthoritativeDomains = true
			for _, h := range p.HadDomains {
				if !want[h] {
					d := own[h]
					p.Domains = append(p.Domains, DomainChange{Op: "-", Hostname: h, ID: d.ID, Zone: Zone{ID: d.ZoneID}})
				}
			}
		}
		for _, d := range s.CustomDomainList() {
			if _, ok := own[d.Hostname]; ok {
				continue
			}
			if i := slices.IndexFunc(in.Domains, func(x Domain) bool { return x.Hostname == d.Hostname }); i >= 0 {
				p.Errors = append(p.Errors, fmt.Sprintf("custom domain %s belongs to Worker %s; cf-infra does not move a custom domain to another Worker. Remove it from the manifest, or detach it from Worker %s first", d.Hostname, in.Domains[i].Service, in.Domains[i].Service))
				continue
			}
			info := in.HostInfo[d.Hostname]
			switch {
			case info.Err != "":
				p.Errors = append(p.Errors, info.Err)
			case info.Collision != "":
				p.Errors = append(p.Errors, fmt.Sprintf("custom domain %s cannot be attached: the hostname has %s, and cf-infra does not ask the API to override a record. Delete the record first (with an authoritative zone, or in the dashboard), or remove the custom domain from the manifest", d.Hostname, info.Collision))
			default:
				p.Domains = append(p.Domains, DomainChange{Op: "+", Hostname: d.Hostname, Zone: info.Zone})
				adds = append(adds, "custom domain "+d.Hostname)
			}
		}
	}
	if len(adds) > 0 {
		switch {
		case !w.DeployedRead:
			p.Errors = append(p.Errors, fmt.Sprintf("whether Worker %s has been deployed cannot be read, so its routes and custom domains are not added", in.Name))
		case !w.Deployed:
			p.Errors = append(p.Errors, fmt.Sprintf("Worker %s has never been deployed, and the API accepts no route or custom domain for it; deploy it with the application's tool, then run plan again", in.Name))
		}
	}
	return p
}

// AddedHosts returns what the plan exposes: the patterns of the routes it
// creates and the hostnames of the custom domains it attaches.
func (p *Plan) AddedHosts() (patterns, hostnames []string) {
	for _, r := range p.Routes {
		if r.Op == "+" {
			patterns = append(patterns, r.Pattern)
		}
	}
	for _, d := range p.Domains {
		if d.Op == "+" {
			hostnames = append(hostnames, d.Hostname)
		}
	}
	return patterns, hostnames
}

// HasChanges reports whether the Worker is created or changed.
func (p *Plan) HasChanges() bool {
	return p != nil && len(p.Errors) == 0 && (p.Create || len(p.Routes) > 0 || len(p.Domains) > 0)
}

// Counts counts the Worker: a new one is one creation, and a change to an
// existing one is one update.
func (p *Plan) Counts() (create, update, del int) {
	switch {
	case !p.HasChanges():
		return 0, 0, 0
	case p.Create:
		return 1, 0, 0
	}
	return 0, 1, 0
}

// Writes returns how many writes apply sends for the plan when each
// succeeds. The Worker is one change, applied only when all are.
func (p *Plan) Writes() int {
	n := len(p.Routes) + len(p.Domains)
	if p.Create {
		n++
	}
	return n
}
