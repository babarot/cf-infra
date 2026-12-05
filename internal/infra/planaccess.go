package infra

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/tunnel"
)

// accountState is what plan reads of one account for its Access targets.
type accountState struct {
	account  resolve.Account
	policies []access.Object
	apps     []access.Object
	// tokens maps service token names to IDs; tokenNames the reverse.
	tokens     map[string]string
	tokenNames map[string]string
	// tokensErr is why the service tokens could not be listed. It fails
	// only the policies that name a service token.
	tokensErr error
	err       error
}

// planAccess resolves the accounts of the Access targets, reads each
// account once and plans its policies and applications.
func (e *Engine) planAccess(ctx context.Context, res *PlanResult, tunnels *tunnelCache, accountList *accountCache) error {
	var targets []*Target
	for _, t := range res.Targets {
		if t.policy != nil || t.app != nil || t.tunnelDoc != nil {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	accounts, err := accountList.get(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return context.Canceled
		}
		return fmt.Errorf("accounts cannot be listed: %s", describe(err))
	}
	states := map[string]*accountState{}
	took := map[string]time.Duration{}
	for _, t := range targets {
		name := ""
		switch {
		case t.policy != nil:
			name = t.policy.Metadata.Account
		case t.app != nil:
			name = t.app.Metadata.Account
		default:
			name = t.tunnelDoc.Metadata.Account
		}
		a, err := resolve.FindAccount(accounts, name)
		if err != nil {
			t.Err = err
			continue
		}
		t.account = a
	}
	// Two documents can name one object, one with metadata.account and one
	// without; both would be planned against the same snapshot.
	for i, t := range targets {
		for _, o := range targets[i+1:] {
			if t.Err == nil && o.Err == nil && t.Kind == o.Kind && t.Name == o.Name && t.account.ID == o.account.ID {
				msg := fmt.Errorf("%s %s is written by two documents; an object is written by one", t.Kind, t.Name)
				t.Err, o.Err = msg, msg
			}
		}
	}
	for _, t := range targets {
		a := t.account
		if t.Err != nil || states[a.ID] != nil {
			continue
		}
		began := e.now()
		states[a.ID] = e.readAccount(ctx, a, targets)
		if ctx.Err() != nil {
			return context.Canceled
		}
		took[a.ID] = e.now().Sub(began)
	}
	for _, t := range targets {
		t.elapsed = took[t.account.ID]
	}

	for _, t := range targets {
		if t.Err != nil {
			continue
		}
		st := states[t.account.ID]
		if t.tunnelDoc != nil {
			e.planTunnel(ctx, t, tunnels)
			continue
		}
		if st.err != nil {
			t.Err = st.err
			continue
		}
		if t.policy != nil {
			if st.tokensErr != nil && namesServiceToken(t.policy.Spec) {
				t.Err = fmt.Errorf("service tokens cannot be listed: %s", describe(st.tokensErr))
				continue
			}
			t.Access = access.BuildPolicy(access.PolicyInput{
				Name: t.Name, Spec: t.policy.Spec, Remote: st.policies,
				Tokens: st.tokens, TokenNames: st.tokenNames,
			})
		}
	}
	for _, t := range targets {
		if t.Err != nil || t.app == nil {
			continue
		}
		st := states[t.account.ID]
		t.Access = access.BuildApp(access.AppInput{
			Name: t.Name, Spec: t.app.Spec, Remote: st.apps,
			Policies: policyRefs(st, targets),
		})
		// An application depends on the policies it uses after apply,
		// whether the manifest names them or not.
		used := t.Access.UsedPolicies
		if t.app.Spec.Policies != nil {
			used = *t.app.Spec.Policies
		}
		for _, n := range used {
			if p := find(targets, manifest.KindAccessPolicy, t.account.ID, n); p != nil {
				t.deps = append(t.deps, p)
			}
		}
	}
	for _, t := range targets {
		if t.Err == nil && t.Access != nil && len(t.Access.Errors) > 0 {
			t.Err = fmt.Errorf("%s", strings.Join(t.Access.Errors, "\n"))
		}
		if t.policy != nil && t.Err == nil {
			t.Reach = reach(t, states[t.account.ID], targets)
		}
	}
	return nil
}

// readAccount reads what the account's targets need: policies and
// applications always (a policy's plan lists the applications that use it),
// and service tokens when a policy is planned.
func (e *Engine) readAccount(ctx context.Context, a resolve.Account, targets []*Target) *accountState {
	st := &accountState{account: a, tokens: map[string]string{}, tokenNames: map[string]string{}}
	needAccess := false
	for _, t := range targets {
		needAccess = needAccess || ((t.policy != nil || t.app != nil) && t.account.ID == a.ID)
	}
	if !needAccess {
		return st
	}
	var err error
	if st.policies, err = access.FetchPolicies(ctx, e.Client, a.ID); err != nil {
		st.err = fmt.Errorf("access policies cannot be read: %s", describe(err))
		return st
	}
	if st.apps, err = access.FetchApplications(ctx, e.Client, a.ID); err != nil {
		st.err = fmt.Errorf("access applications cannot be read: %s", describe(err))
		return st
	}
	needTokens := false
	for _, t := range targets {
		needTokens = needTokens || (t.policy != nil && t.account.ID == a.ID)
	}
	if needTokens {
		tokens, err := resolve.ServiceTokens(ctx, e.Client, a.ID)
		if err != nil {
			// Without the list, rules show token IDs; a policy that names a
			// token by name fails.
			st.tokensErr = err
			return st
		}
		for _, tok := range tokens {
			if _, dup := st.tokens[tok.Name]; dup {
				// Two tokens of one name: neither can be named.
				st.tokens[tok.Name] = ""
			} else {
				st.tokens[tok.Name] = tok.ID
			}
			st.tokenNames[tok.ID] = tok.Name
		}
		for n, id := range st.tokens {
			if id == "" {
				delete(st.tokens, n)
			}
		}
	}
	return st
}

func namesServiceToken(s manifest.AccessPolicySpec) bool {
	for _, l := range []*[]manifest.AccessRule{s.Include, s.Exclude, s.Require} {
		if l == nil {
			continue
		}
		for _, r := range *l {
			if r.ServiceToken != nil {
				return true
			}
		}
	}
	return false
}

// policyRefs resolves policy names for an account's applications: remote
// policies, and policies an AccessPolicy creates.
func policyRefs(st *accountState, targets []*Target) map[string]access.PolicyRef {
	refs := map[string]access.PolicyRef{}
	count := map[string]int{}
	for _, p := range st.policies {
		count[p.Name]++
		refs[p.Name] = access.PolicyRef{ID: p.ID}
	}
	for n, c := range count {
		if c > 1 {
			refs[n] = access.PolicyRef{Err: fmt.Sprintf("%d policies are named %s", c, n)}
		}
	}
	for _, t := range targets {
		if t.policy != nil && t.account.ID == st.account.ID && count[t.Name] == 0 {
			refs[t.Name] = access.PolicyRef{New: true}
		}
	}
	return refs
}

func find(targets []*Target, kind, accountID, name string) *Target {
	for _, t := range targets {
		if t.Kind == kind && t.account.ID == accountID && t.Name == name {
			return t
		}
	}
	return nil
}

// reach lists the applications that use a policy, now or after this plan.
func reach(p *Target, st *accountState, targets []*Target) []Reach {
	var out []Reach
	seen := map[string]bool{}
	if p.Access.ID != "" {
		for _, a := range st.apps {
			pols, _ := a.Raw["policies"].([]any)
			for _, x := range pols {
				m, _ := x.(map[string]any)
				if id, _ := m["id"].(string); id == p.Access.ID {
					r := Reach{Name: a.Name, InManifests: find(targets, manifest.KindAccessApplication, st.account.ID, a.Name) != nil}
					if t := find(targets, manifest.KindAccessApplication, st.account.ID, a.Name); t != nil && t.Access != nil && t.Access.PolicyNames != nil && !slices.Contains(t.Access.PolicyNames, p.Name) {
						r.Note = "removed by this plan"
					}
					out = append(out, r)
					seen[a.Name] = true
				}
			}
		}
	}
	for _, t := range targets {
		if t.app == nil || t.account.ID != st.account.ID || seen[t.Name] || t.Access == nil || !slices.Contains(t.Access.PolicyNames, p.Name) {
			continue
		}
		note := "added by this plan"
		if t.Access.Create {
			note = "created by this plan"
		}
		out = append(out, Reach{Name: t.Name, InManifests: true, Note: note})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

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

// planTunnel resolves a Tunnel by name, reads its configuration and plans
// its ingress. Only Tunnels whose ingress Cloudflare holds can be managed
// (ADR-002). A Tunnel that does not exist is created, with its ingress
// held by Cloudflare (ADR-011).
func (e *Engine) planTunnel(ctx context.Context, t *Target, tunnels *tunnelCache) {
	list, err := tunnels.get(ctx, t.account.ID)
	if err != nil {
		t.Err = fmt.Errorf("tunnels cannot be listed: %s", describe(err))
		return
	}
	if !hasTunnel(list, t.Name) {
		// The list holds every Tunnel of the account that is not deleted:
		// Tunnel permissions cover the whole account, so a name missing
		// from it is absent (ADR-011), and the Tunnel is created.
		t.Tunnel = tunnel.Build(t.Name, "", t.tunnelDoc.Spec, nil)
		t.Tunnel.Create = true
		t.Warnings = append(t.Warnings, fmt.Sprintf("tunnel %s answers nothing until cloudflared runs with its connector token; cf-infra does not show the token: get it with `cloudflared tunnel token %s` or from the dashboard", t.Name, t.Name))
		if len(t.Tunnel.Errors) > 0 {
			t.Err = fmt.Errorf("%s", strings.Join(t.Tunnel.Errors, "\n"))
		}
		return
	}
	tun, err := resolve.FindTunnel(list, t.Name)
	if err != nil {
		t.Err = err
		return
	}
	if tun.ConfigSrc != tunnel.ConfigSource {
		t.Err = fmt.Errorf("tunnel %s reads its ingress from a file on the machine that runs cloudflared (config_src: %s); cf-infra manages Tunnels whose ingress Cloudflare holds", t.Name, tun.ConfigSrc)
		return
	}
	config, err := tunnel.Fetch(ctx, e.Client, t.account.ID, tun.ID)
	if err != nil {
		t.Err = fmt.Errorf("the Tunnel's configuration cannot be read: %s", describe(err))
		return
	}
	t.Tunnel = tunnel.Build(t.Name, tun.ID, t.tunnelDoc.Spec, config)
	if len(t.Tunnel.Errors) > 0 {
		t.Err = fmt.Errorf("%s", strings.Join(t.Tunnel.Errors, "\n"))
	}
}

func hasTunnel(list []resolve.Tunnel, name string) bool {
	for _, t := range list {
		if t.Name == name {
			return true
		}
	}
	return false
}

// creating reports whether t is a Tunnel this plan creates.
func creating(t *Target) bool {
	return t.Err == nil && t.Tunnel != nil && t.Tunnel.Create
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
