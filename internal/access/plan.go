package access

import (
	"fmt"
	"sort"

	"github.com/babarot/cf-infra/internal/manifest"
)

// Line is one line of a planned change. A scalar change has Old and New; an
// item of a list (a rule) has Op "+" or "-" and Value.
type Line struct {
	Op       string
	Key      string
	Old, New string
	// Children are the rules added and removed in a list.
	Children []Line
	Value    string
}

// Plan is the planned change of one policy or application.
type Plan struct {
	Name string
	// ID is the remote object's ID; empty when the object is created.
	ID     string
	Create bool
	Lines  []Line
	// Set holds the fields to write, in API form. For an application,
	// "policies" is filled at apply from PolicyNames, since a policy may be
	// created by the same apply.
	Set         map[string]any
	PolicyNames []string
	// UsedPolicies are the policies the application uses after apply: the
	// ones it names, or the ones it has when the manifest names none.
	UsedPolicies []string
	// PolicyIDs maps the names in PolicyNames to the IDs plan found; a
	// policy this plan creates is missing until apply creates it.
	PolicyIDs map[string]string
	// Unset lists fields removed before the object is sent back (an
	// application's destinations when its domain changes).
	Unset []string
	// Before is the object as plan read it, compared just before sending.
	Before map[string]any
	Errors []string
	// Notes are shown under the plan.
	Notes []string
	// Expect holds fields the API sets on its own, which the response must
	// hold (an application's destinations after a domain change).
	Expect map[string]any
	// Domains are the domains the remote applications of this name have;
	// more than one when the name is not unique.
	Domains []string
}

// HasChanges reports whether the object is created or changed.
func (p *Plan) HasChanges() bool {
	return p != nil && len(p.Errors) == 0 && (p.Create || len(p.Lines) > 0)
}

// Counts returns how many things the plan creates, updates and deletes: a
// new object is one creation; otherwise each field is an update and each
// rule a creation or deletion.
func (p *Plan) Counts() (create, update, del int) {
	if p.Create {
		return 1, 0, 0
	}
	for _, l := range p.Lines {
		if l.Op == "↳" {
			continue
		}
		if len(l.Children) == 0 {
			update++
			continue
		}
		for _, c := range l.Children {
			if c.Op == "+" {
				create++
			} else {
				del++
			}
		}
	}
	return
}

// PolicyInput is what plan needs to compare a policy.
type PolicyInput struct {
	Name   string
	Spec   manifest.AccessPolicySpec
	Remote []Object
	// Tokens maps service token names to IDs, and TokenNames IDs to names.
	Tokens     map[string]string
	TokenNames map[string]string
}

// BuildPolicy compares a manifest's policy with the account's policies.
func BuildPolicy(in PolicyInput) *Plan {
	p := &Plan{Name: in.Name, Set: map[string]any{}}
	found := byName(in.Remote, in.Name)
	if len(found) > 1 {
		p.Errors = append(p.Errors, fmt.Sprintf("%d policies are named %s; cf-infra names policies uniquely", len(found), in.Name))
		return p
	}
	s := in.Spec
	lists := []struct {
		key   string
		rules *[]manifest.AccessRule
	}{{"include", s.Include}, {"exclude", s.Exclude}, {"require", s.Require}}
	desired := map[string][]Rule{}
	for _, l := range lists {
		if l.rules == nil {
			continue
		}
		rules, err := fromManifest(*l.rules, in.Tokens)
		if err != nil {
			p.Errors = append(p.Errors, err.Error())
			return p
		}
		desired[l.key] = rules
	}

	if len(found) == 0 {
		if s.Decision == nil || s.Include == nil {
			p.Errors = append(p.Errors, "policy "+in.Name+" does not exist; a new policy needs decision and include")
			return p
		}
		p.Create = true
		p.Set["name"] = in.Name
		p.Set["decision"] = *s.Decision
		p.Lines = append(p.Lines, Line{Op: "+", Key: "access_policy", Value: in.Name}, Line{Op: "+", Key: "decision", Value: *s.Decision})
		if s.SessionDuration != nil {
			p.Set["session_duration"] = *s.SessionDuration
			p.Lines = append(p.Lines, Line{Op: "+", Key: "session_duration", Value: *s.SessionDuration})
		}
		for _, l := range lists {
			rules := desired[l.key]
			p.Set[l.key] = apiRules(rules)
			if len(rules) > 0 {
				p.Lines = append(p.Lines, Line{Op: "+", Key: l.key, Value: showRules(rules, in.TokenNames)})
			}
		}
		return p
	}

	r := found[0]
	p.ID, p.Before = r.ID, r.Raw
	scalar(p, "decision", s.Decision, r.Raw["decision"])
	scalar(p, "session_duration", s.SessionDuration, r.Raw["session_duration"])
	for _, l := range lists {
		want, ok := desired[l.key]
		if !ok {
			continue
		}
		have := remoteRules(r.Raw[l.key])
		added, removed := diffRules(want, have)
		if len(added)+len(removed) == 0 {
			continue
		}
		line := Line{Op: "~", Key: l.key}
		for _, x := range removed {
			k, v := x.display(in.TokenNames)
			line.Children = append(line.Children, Line{Op: "-", Key: k, Value: v})
		}
		for _, x := range added {
			k, v := x.display(in.TokenNames)
			line.Children = append(line.Children, Line{Op: "+", Key: k, Value: v})
		}
		p.Lines = append(p.Lines, line)
		p.Set[l.key] = apiRules(want)
	}
	return p
}

// scalar plans a string field the manifest may write.
func scalar(p *Plan, key string, want *string, have any) {
	if want == nil {
		return
	}
	if h, ok := have.(string); ok && h == *want {
		return
	}
	p.Lines = append(p.Lines, Line{Op: "~", Key: key, Old: show(have), New: *want})
	p.Set[key] = *want
}

func boolean(p *Plan, key string, want *bool, have any) {
	if want == nil {
		return
	}
	if h, ok := have.(bool); ok && h == *want {
		return
	}
	p.Lines = append(p.Lines, Line{Op: "~", Key: key, Old: show(have), New: show(*want)})
	p.Set[key] = *want
}

// PolicyRef is what an application's policies list resolves a name to.
type PolicyRef struct {
	// ID is empty for a policy this plan creates.
	ID  string
	New bool
	Err string
}

// AppInput is what plan needs to compare an application.
type AppInput struct {
	Name     string
	Spec     manifest.AccessApplicationSpec
	Remote   []Object
	Policies map[string]PolicyRef
}

// BuildApp compares a manifest's application with the account's
// applications.
func BuildApp(in AppInput) *Plan {
	p := &Plan{Name: in.Name, Set: map[string]any{}}
	found := byName(in.Remote, in.Name)
	for _, f := range found {
		p.Domains = append(p.Domains, hostnames(f.Raw)...)
	}
	if len(found) > 1 {
		p.Errors = append(p.Errors, fmt.Sprintf("%d applications are named %s; cf-infra names applications uniquely", len(found), in.Name))
		return p
	}
	s := in.Spec
	if s.Policies != nil {
		p.PolicyIDs = map[string]string{}
		for _, n := range *s.Policies {
			ref, ok := in.Policies[n]
			switch {
			case !ok:
				p.Errors = append(p.Errors, "policy "+n+" does not exist, and no AccessPolicy creates it")
			case ref.Err != "":
				p.Errors = append(p.Errors, ref.Err)
			case ref.New:
				p.Notes = append(p.Notes, n+" is created by this plan; its ID is filled in after it is created")
			default:
				p.PolicyIDs[n] = ref.ID
			}
		}
		if len(p.Errors) > 0 {
			return p
		}
	}

	if len(found) == 0 {
		if s.Domain == nil {
			p.Errors = append(p.Errors, "application "+in.Name+" does not exist; a new application needs domain")
			return p
		}
		p.Create = true
		p.Set["name"] = in.Name
		p.Set["type"] = "self_hosted"
		p.Set["domain"] = *s.Domain
		p.Lines = append(p.Lines, Line{Op: "+", Key: "access_application", Value: in.Name}, Line{Op: "+", Key: "domain", Value: *s.Domain})
		if s.SessionDuration != nil {
			p.Set["session_duration"] = *s.SessionDuration
			p.Lines = append(p.Lines, Line{Op: "+", Key: "session_duration", Value: *s.SessionDuration})
		}
		for _, b := range []struct {
			key string
			v   *bool
		}{{"app_launcher_visible", s.AppLauncherVisible}, {"auto_redirect_to_identity", s.AutoRedirectToIdentity}} {
			if b.v != nil {
				p.Set[b.key] = *b.v
				p.Lines = append(p.Lines, Line{Op: "+", Key: b.key, Value: show(*b.v)})
			}
		}
		if s.Policies != nil {
			p.PolicyNames = *s.Policies
			p.UsedPolicies = *s.Policies
			p.Lines = append(p.Lines, Line{Op: "+", Key: "policies", Value: show(*s.Policies)})
		}
		return p
	}

	r := found[0]
	p.ID, p.Before = r.ID, r.Raw
	if msg := Unmanageable(in.Name, r.Raw); msg != "" {
		p.Errors = append(p.Errors, msg)
		return p
	}
	if s.Domain != nil {
		have, _ := r.Raw["domain"].(string)
		if have != *s.Domain {
			if msg := domainMovable(r.Raw, have); msg != "" {
				p.Errors = append(p.Errors, msg)
				return p
			}
			p.Lines = append(p.Lines, Line{Op: "~", Key: "domain", Old: have, New: *s.Domain})
			p.Set["domain"] = *s.Domain
			// The API rebuilds both from the new domain; sending the old
			// hostname back is rejected (code 12130).
			p.Unset = []string{"destinations", "self_hosted_domains"}
			p.Lines = append(p.Lines, Line{Op: "↳", Key: "destinations", Old: have, New: *s.Domain, Value: "rebuilt by the API from the new domain"})
			p.Expect = map[string]any{
				"destinations":        []any{map[string]any{"type": "public", "uri": *s.Domain}},
				"self_hosted_domains": []any{*s.Domain},
			}
			// ADR-006: Access stops protecting the old hostname at once; a
			// record for it stays reachable until it is removed.
			p.Notes = append(p.Notes, "⚠ "+have+" is no longer protected by Access after this change; a DNS record for it stays reachable until it is removed")
		}
	}
	scalar(p, "session_duration", s.SessionDuration, r.Raw["session_duration"])
	boolean(p, "app_launcher_visible", s.AppLauncherVisible, r.Raw["app_launcher_visible"])
	boolean(p, "auto_redirect_to_identity", s.AutoRedirectToIdentity, r.Raw["auto_redirect_to_identity"])
	have, msg := RemotePolicyNames(r.Raw["policies"])
	p.UsedPolicies = have
	if msg != "" && (s.Policies != nil || len(p.Lines) > 0 || len(p.Set) > 0) {
		// Sending such a policy back as {id, precedence} has not been
		// tried, so an application that has one is not updated at all.
		p.Errors = append(p.Errors, msg)
		return p
	}
	if s.Policies != nil {
		p.UsedPolicies = *s.Policies
		want := *s.Policies
		if !equalStrings(have, want) {
			p.Lines = append(p.Lines, Line{Op: "~", Key: "policies", Old: show(have), New: show(want)})
		}
		p.PolicyNames = want
	}
	return p
}

// domainMovable reports why an application's domain cannot be changed, or
// "" when it can: the API rebuilds destinations from the new domain, so a
// destination other than the domain would be dropped without a word.
func domainMovable(raw map[string]any, domain string) string {
	dests, _ := raw["destinations"].([]any)
	for _, d := range dests {
		m, _ := d.(map[string]any)
		if uri, _ := m["uri"].(string); uri != domain {
			return "the application's domain cannot change: it has destinations other than " + domain + ", which the change would drop"
		}
		for k := range m {
			if k != "type" && k != "uri" {
				return "the application's domain cannot change: its destination holds " + k + ", which the change would drop"
			}
		}
	}
	hosts, _ := raw["self_hosted_domains"].([]any)
	for _, h := range hosts {
		if s, _ := h.(string); s != domain {
			return "the application's domain cannot change: it has self_hosted_domains other than " + domain + ", which the change would drop"
		}
	}
	return ""
}

// RemotePolicyNames returns an application's policies by name in
// precedence order, and why cf-infra cannot update the application when
// one of them is not reusable. The names come back either
// way: the application depends on the policies it keeps.
func RemotePolicyNames(v any) ([]string, string) {
	list, _ := v.([]any)
	type ref struct {
		name string
		prec float64
	}
	var refs []ref
	msg := ""
	for _, x := range list {
		m, _ := x.(map[string]any)
		if r, ok := m["reusable"].(bool); ok && !r {
			msg = "the application has a policy of its own, not a reusable one; cf-infra manages reusable policies only"
		}
		name, _ := m["name"].(string)
		prec, _ := m["precedence"].(float64)
		refs = append(refs, ref{name, prec})
	}
	sort.SliceStable(refs, func(i, j int) bool { return refs[i].prec < refs[j].prec })
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.name
	}
	return out, msg
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// hostnames are every hostname an application protects: its domain, the
// URIs of its public destinations and its self_hosted_domains, each maybe
// with a path.
func hostnames(raw map[string]any) []string {
	var out []string
	if d, ok := raw["domain"].(string); ok && d != "" {
		out = append(out, d)
	}
	dests, _ := raw["destinations"].([]any)
	for _, x := range dests {
		m, _ := x.(map[string]any)
		if uri, ok := m["uri"].(string); ok && uri != "" {
			out = append(out, uri)
		}
	}
	hosts, _ := raw["self_hosted_domains"].([]any)
	for _, h := range hosts {
		if s, ok := h.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Unmanageable says why cf-infra cannot send an application back, or "".
// Only self-hosted applications were measured, and other types hold values
// the API does not read back (a SaaS secret), which sending the object
// back would break. So would SCIM provisioning's credentials.
func Unmanageable(name string, raw map[string]any) string {
	if t, _ := raw["type"].(string); t != "self_hosted" {
		return fmt.Sprintf("application %s is of type %s; cf-infra manages self-hosted applications", name, t)
	}
	if raw["scim_config"] != nil {
		return fmt.Sprintf("application %s has SCIM provisioning, whose credentials cf-infra cannot send back", name)
	}
	return ""
}
