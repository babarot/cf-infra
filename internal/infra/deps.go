package infra

import (
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/manifest"
)

// linkZones draws the edges of ADR-006 that end at Tunnels, Workers,
// buckets and zones: a Tunnel depends on the applications whose domain its
// ingress routes, a Worker on those whose domain its routes or custom
// domains name, a bucket on those whose domain its custom domains name, and a zone on the applications whose domain is in it and on the
// Tunnels that route a hostname in it or that its records name. A route or
// a record must not expose a hostname before its application exists.
func linkZones(res *PlanResult) {
	for _, tun := range res.Targets {
		if tun.tunnelDoc == nil {
			continue
		}
		hosts := ingressHosts(tun)
		for _, a := range res.Targets {
			if a.app == nil || (a.account.ID != "" && tun.account.ID != "" && a.account.ID != tun.account.ID) {
				continue
			}
			domains := appDomains(a)
			if len(domains) == 0 && a.Err != nil {
				tun.deps = append(tun.deps, a)
				continue
			}
			if anyMatch(hosts, domains, hostMatches) {
				tun.deps = append(tun.deps, a)
			}
		}
	}
	// A Worker depends on the applications whose domain matches a route or
	// custom domain it writes, and a bucket on those whose domain matches a
	// custom domain it writes, so that neither adds one before the
	// application protecting it exists.
	for _, w := range res.Targets {
		var hosts []string
		switch {
		case w.workerDoc != nil:
			hosts = workerHosts(w)
		case w.bucketDoc != nil && w.bucketDoc.Spec.CustomDomains != nil:
			for _, d := range w.bucketDoc.Spec.CustomDomainList() {
				hosts = append(hosts, d.Domain)
			}
		default:
			continue
		}
		for _, a := range res.Targets {
			if a.app == nil || (a.account.ID != "" && w.account.ID != "" && a.account.ID != w.account.ID) {
				continue
			}
			domains := appDomains(a)
			if len(domains) == 0 && a.Err != nil {
				w.deps = append(w.deps, a)
				continue
			}
			if anyMatch(hosts, domains, hostMatches) {
				w.deps = append(w.deps, a)
			}
		}
	}
	for _, z := range res.Targets {
		if z.Kind != manifest.KindZone || z.zone.ID == "" {
			continue
		}
		for _, tun := range res.Targets {
			if tun.tunnelDoc == nil || (tun.account.ID != "" && tun.account.ID != z.zone.AccountID) {
				continue
			}
			named := false
			for _, r := range z.doc.Spec.RecordList() {
				named = named || (r.Tunnel != nil && *r.Tunnel == tun.Name) || namesTunnel(r.Content, tun)
			}
			if named || anyMatch(ingressHosts(tun), []string{z.zone.Name}, inZone) {
				z.deps = append(z.deps, tun)
			}
		}
	}
	for _, z := range res.Targets {
		if z.Kind != manifest.KindZone || z.zone.ID == "" {
			continue
		}
		for _, a := range res.Targets {
			if a.app == nil || (a.account.ID != "" && a.account.ID != z.zone.AccountID) {
				continue
			}
			domains := appDomains(a)
			if len(domains) == 0 && a.Err != nil {
				// The application's domain is not known, since its account
				// or objects could not be read: it may be in any zone.
				z.deps = append(z.deps, a)
				continue
			}
			for _, d := range domains {
				d, _, _ = strings.Cut(d, "/")
				if inZone(d, z.zone.Name) {
					z.deps = append(z.deps, a)
					break
				}
			}
		}
	}
}

// workerHosts are the hostnames a Worker's manifest routes, wildcards
// kept, and its custom domains.
func workerHosts(t *Target) []string {
	var out []string
	for _, r := range t.workerDoc.Spec.RouteList() {
		h, _ := manifest.PatternHost(r.Pattern)
		out = append(out, h)
	}
	for _, d := range t.workerDoc.Spec.CustomDomainList() {
		out = append(out, d.Hostname)
	}
	return out
}

// appDomains are the hostnames an application protects: the domain the
// manifest writes, and every hostname the remote application has, which
// covers its other destinations and the domain it moves from.
func appDomains(a *Target) []string {
	var out []string
	if a.app.Spec.Domain != nil {
		out = append(out, *a.app.Spec.Domain)
	}
	if a.Access != nil {
		out = append(out, a.Access.Domains...)
	}
	return out
}

// propagate leaves out of the plan every target that depends on one left
// out (ADR-006).
func propagate(res *PlanResult) {
	for changed := true; changed; {
		changed = false
		for _, t := range res.Targets {
			if t.Err != nil {
				continue
			}
			for _, d := range t.deps {
				if d.Err != nil {
					t.Err = fmt.Errorf("it depends on %s, which is left out of the plan", d.Label())
					changed = true
					break
				}
			}
		}
	}
}

// ingressHosts are the hostnames a Tunnel's manifest routes, wildcards
// kept. A rule without a hostname routes every hostname, so it is "*",
// unless its service only answers with a status and exposes nothing.
func ingressHosts(t *Target) []string {
	if t.tunnelDoc == nil || t.tunnelDoc.Spec.Ingress == nil {
		return nil
	}
	var out []string
	for _, r := range *t.tunnelDoc.Spec.Ingress {
		switch {
		case r.Hostname != nil:
			out = append(out, *r.Hostname)
		case !strings.HasPrefix(r.Service, "http_status:"):
			out = append(out, "*")
		}
	}
	return out
}

// hostMatches reports whether two hostname patterns, either perhaps with
// wildcards, can name the same hostname. It errs on the side of a match:
// a missing edge could expose a hostname, an extra one only waits. An
// application's domain may carry a path, which is ignored.
func hostMatches(a, b string) bool {
	a, _, _ = strings.Cut(a, "/")
	b, _, _ = strings.Cut(b, "/")
	if a == b {
		return true
	}
	ia, ib := strings.LastIndex(a, "*"), strings.LastIndex(b, "*")
	sa, sb := a[ia+1:], b[ib+1:]
	switch {
	case ia >= 0 && ib >= 0:
		return strings.HasSuffix(sa, sb) || strings.HasSuffix(sb, sa)
	case ia >= 0:
		return strings.HasSuffix(b, sa)
	case ib >= 0:
		return strings.HasSuffix(a, sb)
	}
	return false
}

// namesTunnel reports whether a record's content is a Tunnel's address
// written out (<id>.cfargotunnel.com). When the Tunnel's ID is unknown,
// because its plan failed, any such address counts.
func namesTunnel(content *string, tun *Target) bool {
	if content == nil {
		return false
	}
	id, ok := strings.CutSuffix(strings.TrimSuffix(strings.ToLower(*content), "."), ".cfargotunnel.com")
	if !ok {
		return false
	}
	if creating(tun) {
		// A Tunnel that does not exist yet has no address to write out.
		return false
	}
	return tun.Tunnel == nil || tun.Tunnel.ID == "" || id == tun.Tunnel.ID
}

// inZone reports whether a hostname, perhaps a wildcard, is in a zone. A
// rule without a hostname ("*") routes every zone.
func inZone(host, zone string) bool {
	if host == "*" {
		return true
	}
	host = strings.TrimPrefix(host, "*.")
	return host == zone || strings.HasSuffix(host, "."+zone)
}

func anyMatch(as, bs []string, match func(a, b string) bool) bool {
	for _, a := range as {
		for _, b := range bs {
			if match(a, b) {
				return true
			}
		}
	}
	return false
}
