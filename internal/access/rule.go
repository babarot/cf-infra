package access

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/babarot/cf-infra/internal/manifest"
)

// Rule is one include, exclude or require rule in API form, such as
// {"email": {"email": "a@example.com"}}.
type Rule map[string]any

// key is a rule's canonical form, for comparison.
func (r Rule) key() string {
	b, _ := json.Marshal(map[string]any(r))
	return string(b)
}

// display returns a rule's type and value as the plan shows them.
func (r Rule) display(tokenNames map[string]string) (string, string) {
	for t, v := range r {
		inner, _ := v.(map[string]any)
		switch t {
		case "email":
			if s, ok := inner["email"].(string); ok {
				return t, s
			}
		case "email_domain":
			if s, ok := inner["domain"].(string); ok {
				return t, s
			}
		case "everyone":
			return t, "true"
		case "service_token":
			if id, ok := inner["token_id"].(string); ok {
				if n, ok := tokenNames[id]; ok {
					return t, n
				}
				return t, id
			}
		}
		b, _ := json.Marshal(v)
		return t, string(b)
	}
	return "?", "{}"
}

func fromManifest(rules []manifest.AccessRule, tokens map[string]string) ([]Rule, error) {
	out := make([]Rule, 0, len(rules))
	for _, r := range rules {
		switch {
		case r.Email != nil:
			out = append(out, Rule{"email": map[string]any{"email": *r.Email}})
		case r.EmailDomain != nil:
			out = append(out, Rule{"email_domain": map[string]any{"domain": *r.EmailDomain}})
		case r.Everyone != nil:
			out = append(out, Rule{"everyone": map[string]any{}})
		case r.ServiceToken != nil:
			id, ok := tokens[*r.ServiceToken]
			if !ok {
				return nil, fmt.Errorf("service token %s does not exist, or the token cannot see it", *r.ServiceToken)
			}
			out = append(out, Rule{"service_token": map[string]any{"token_id": id}})
		}
	}
	return out, nil
}

func remoteRules(v any) []Rule {
	list, _ := v.([]any)
	out := make([]Rule, 0, len(list))
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, Rule(m))
		}
	}
	return out
}

// diffRules compares two rule lists as multisets: Cloudflare does not give
// the order of a policy's rules a meaning.
func diffRules(want, have []Rule) (added, removed []Rule) {
	count := map[string]int{}
	for _, h := range have {
		count[h.key()]++
	}
	for _, w := range want {
		if count[w.key()] > 0 {
			count[w.key()]--
			continue
		}
		added = append(added, w)
	}
	for _, h := range have {
		if count[h.key()] > 0 {
			count[h.key()]--
			removed = append(removed, h)
		}
	}
	return added, removed
}

func apiRules(rules []Rule) []any {
	out := make([]any, len(rules))
	for i, r := range rules {
		out[i] = map[string]any(r)
	}
	return out
}

func showRules(rules []Rule, tokenNames map[string]string) string {
	parts := make([]string, len(rules))
	for i, r := range rules {
		k, v := r.display(tokenNames)
		parts[i] = k + ": " + v
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
