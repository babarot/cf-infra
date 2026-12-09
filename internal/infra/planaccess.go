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
