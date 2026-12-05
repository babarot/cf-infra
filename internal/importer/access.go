package importer

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
)

// access writes an account's reusable policies and self-hosted
// applications into one file.
func (im *Importer) access(ctx context.Context, a resolve.Account) ([]File, error) {
	policies, err := access.FetchPolicies(ctx, im.Client, a.ID)
	if err != nil {
		return nil, fmt.Errorf("the account's Access policies cannot be read: %w", err)
	}
	apps, err := access.FetchApplications(ctx, im.Client, a.ID)
	if err != nil {
		return nil, fmt.Errorf("the account's Access applications cannot be read: %w", err)
	}
	if len(policies) == 0 && len(apps) == 0 {
		return nil, nil
	}
	account := im.accountLine(a.Name)
	var tokenNames map[string]string
	var tokenErr error
	tokens := func() (map[string]string, error) {
		if tokenNames == nil && tokenErr == nil {
			list, err := resolve.ServiceTokens(ctx, im.Client, a.ID)
			if err != nil {
				tokenErr = err
				return nil, err
			}
			count := map[string]int{}
			for _, t := range list {
				count[t.Name]++
			}
			tokenNames = map[string]string{}
			for _, t := range list {
				if count[t.Name] == 1 {
					tokenNames[t.ID] = t.Name
				}
			}
		}
		return tokenNames, tokenErr
	}

	var docs []string
	var left []string
	written := 0
	policyCount := map[string]int{}
	for _, p := range policies {
		policyCount[p.Name]++
	}
	sort.SliceStable(policies, func(i, j int) bool { return policies[i].Name < policies[j].Name })
	for _, p := range policies {
		if r, ok := p.Raw["reusable"].(bool); ok && !r {
			continue // an application's own policy, written with no manifest
		}
		if policyCount[p.Name] > 1 {
			left = append(left, fmt.Sprintf("AccessPolicy %s is not written: %d policies have that name", p.Name, policyCount[p.Name]))
			continue
		}
		doc, why := policyDoc(p.Name, p.Raw, account, tokens)
		if why != "" {
			left = append(left, fmt.Sprintf("AccessPolicy %s is not written: %s", p.Name, why))
			continue
		}
		docs = append(docs, doc)
		written++
	}
	appCount := map[string]int{}
	for _, x := range apps {
		appCount[x.Name]++
	}
	sort.SliceStable(apps, func(i, j int) bool { return apps[i].Name < apps[j].Name })
	appsWritten := 0
	for _, x := range apps {
		switch {
		case appCount[x.Name] > 1:
			left = append(left, fmt.Sprintf("AccessApplication %s is not written: %d applications have that name", x.Name, appCount[x.Name]))
			continue
		case access.Unmanageable(x.Name, x.Raw) != "":
			left = append(left, "AccessApplication "+x.Name+" is not written: "+access.Unmanageable(x.Name, x.Raw))
			continue
		}
		docs = append(docs, appDoc(x.Name, x.Raw, account, policyCount))
		appsWritten++
	}
	var b strings.Builder
	for _, l := range left {
		b.WriteString("# " + l + "\n")
	}
	b.WriteString(strings.Join(docs, "---\n"))
	return []File{{
		Path:    fileName("access", account, a.Name) + ".yaml",
		Body:    []byte(b.String()),
		Summary: fmt.Sprintf("%d policies, %d applications", written, appsWritten),
		Left:    left,
	}}, nil
}

// policyDoc writes a policy, or says why it cannot: a rule cf-infra does
// not model would be deleted by the plan of a list declared whole.
func policyDoc(name string, raw map[string]any, account string, tokens func() (map[string]string, error)) (string, string) {
	decision, _ := raw["decision"].(string)
	if decision == "" {
		return "", "it has no decision"
	}
	var b strings.Builder
	b.WriteString(header(nil, manifest.KindAccessPolicy, name, account))
	b.WriteString("spec:\n  decision: " + quote(decision) + "\n")
	if d, ok := raw["session_duration"].(string); ok && d != "" {
		b.WriteString("  session_duration: " + quote(d) + "\n")
	}
	for _, key := range []string{"include", "exclude", "require"} {
		list, _ := raw[key].([]any)
		if key == "include" && len(list) == 0 {
			return "", "its include is empty"
		}
		if len(list) == 0 {
			b.WriteString("  " + key + ": []\n")
			continue
		}
		b.WriteString("  " + key + ":\n")
		for _, x := range list {
			line, why := ruleLine(x, tokens)
			if why != "" {
				return "", why
			}
			b.WriteString("    - " + line + "\n")
		}
	}
	return b.String(), ""
}

func ruleLine(x any, tokens func() (map[string]string, error)) (string, string) {
	m, _ := x.(map[string]any)
	if len(m) != 1 {
		return "", "it has a rule cf-infra cannot read"
	}
	for k, v := range m {
		inner, _ := v.(map[string]any)
		switch k {
		case "email":
			if s, ok := inner["email"].(string); ok && len(inner) == 1 {
				return "email: " + quote(s), ""
			}
		case "email_domain":
			if s, ok := inner["domain"].(string); ok && len(inner) == 1 {
				return "email_domain: " + quote(s), ""
			}
		case "everyone":
			if len(inner) == 0 {
				return "everyone: true", ""
			}
		case "service_token":
			id, ok := inner["token_id"].(string)
			if !ok || len(inner) != 1 {
				break
			}
			names, err := tokens()
			if err != nil {
				return "", "its service tokens cannot be read: " + cf.Describe(err)
			}
			n, ok := names[id]
			if !ok {
				return "", "it names a service token that does not exist, whose name is not unique, or that the token cannot see (a token without Access: Service Tokens Read lists none)"
			}
			return "service_token: " + quote(n), ""
		}
		return "", "it has a rule of type " + k + ", which cf-infra does not write"
	}
	return "", "it has a rule cf-infra cannot read"
}

// appDoc writes an application. Its domain is written only when its
// destinations are that one hostname (ADR-002); its policies only when
// they are reusable and their names unique.
func appDoc(name string, raw map[string]any, account string, policyCount map[string]int) string {
	var notes []string
	var spec strings.Builder
	domain, _ := raw["domain"].(string)
	if domain != "" && domainWritable(raw, domain) {
		spec.WriteString("  domain: " + quote(domain) + "\n")
	} else if domain != "" {
		notes = append(notes, "domain is not written: the application's destinations cannot be written as one domain, so this manifest cannot recreate it")
	}
	if d, ok := raw["session_duration"].(string); ok && d != "" {
		spec.WriteString("  session_duration: " + quote(d) + "\n")
	}
	for _, k := range []string{"app_launcher_visible", "auto_redirect_to_identity"} {
		if v, ok := raw[k].(bool); ok {
			spec.WriteString("  " + k + ": " + strconv.FormatBool(v) + "\n")
		}
	}
	names, msg := access.RemotePolicyNames(raw["policies"])
	dup := ""
	for _, n := range names {
		if policyCount[n] != 1 {
			dup = n
		}
	}
	switch {
	case msg != "":
		notes = append(notes, "policies are not written: "+msg)
	case dup != "":
		notes = append(notes, "policies are not written: policy "+dup+" does not exist or its name is not unique")
	default:
		quoted := make([]string, len(names))
		for i, n := range names {
			quoted[i] = quote(n)
		}
		spec.WriteString("  policies: [" + strings.Join(quoted, ", ") + "]\n")
	}
	body := spec.String()
	if body == "" {
		return header(notes, manifest.KindAccessApplication, name, account) + "spec: {}\n"
	}
	return header(notes, manifest.KindAccessApplication, name, account) + "spec:\n" + body
}

// domainWritable reports whether an application's domain says all of its
// destinations: no path, one public destination of that URI, and nothing
// else.
func domainWritable(raw map[string]any, domain string) bool {
	if strings.Contains(domain, "/") || domain != strings.ToLower(domain) {
		return false
	}
	dests, _ := raw["destinations"].([]any)
	if len(dests) > 1 {
		return false
	}
	for _, d := range dests {
		m, _ := d.(map[string]any)
		if m["type"] != "public" || m["uri"] != domain || len(m) != 2 {
			return false
		}
	}
	hosts, _ := raw["self_hosted_domains"].([]any)
	for _, h := range hosts {
		if h != domain {
			return false
		}
	}
	return true
}
