package manifest

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func validateAccess(set *Set) Errors {
	var errs Errors
	fail := func(src Source, format string, args ...any) {
		errs = append(errs, &Error{Source: src, Message: fmt.Sprintf(format, args...)})
	}
	seen := map[string]Source{}
	once := func(kind string, m AccessMetadata, src Source) {
		if m.Name == "" {
			fail(src, "metadata.name is missing")
			return
		}
		key := kind + "\x00" + m.Account + "\x00" + m.Name
		if prev, ok := seen[key]; ok {
			fail(src, "%s %s is also written at %s; an object is written by one document", kind, m.Name, prev)
			return
		}
		seen[key] = src
	}
	for _, p := range set.Policies {
		once(KindAccessPolicy, p.Metadata, p.Source)
		s := p.Spec
		if s.Decision != nil && !slices.Contains(Decisions, *s.Decision) {
			fail(p.Source, "decision is %q, want one of %s", *s.Decision, strings.Join(Decisions, ", "))
		}
		if s.SessionDuration != nil {
			if msg := checkDuration(*s.SessionDuration); msg != "" {
				fail(p.Source, "%s", msg)
			}
		}
		for _, list := range []struct {
			name  string
			rules *[]AccessRule
		}{{"include", s.Include}, {"exclude", s.Exclude}, {"require", s.Require}} {
			if list.rules == nil {
				continue
			}
			for i, r := range *list.rules {
				if msg := checkRule(r); msg != "" {
					fail(p.Source, "%s[%d]: %s", list.name, i, msg)
				}
			}
		}
		if s.Include != nil && len(*s.Include) == 0 {
			fail(p.Source, "include is empty; Cloudflare needs at least one include rule")
		}
	}
	for _, a := range set.Applications {
		once(KindAccessApplication, a.Metadata, a.Source)
		s := a.Spec
		if s.Domain != nil && (*s.Domain == "" || strings.ContainsAny(*s.Domain, "/ ") || *s.Domain != strings.ToLower(*s.Domain)) {
			fail(a.Source, "domain %q is not a lowercase hostname", *s.Domain)
		}
		if s.SessionDuration != nil {
			if msg := checkDuration(*s.SessionDuration); msg != "" {
				fail(a.Source, "%s", msg)
			}
		}
		if s.Policies != nil {
			names := map[string]bool{}
			for _, n := range *s.Policies {
				if n == "" {
					fail(a.Source, "policies has an empty name")
				} else if names[n] {
					fail(a.Source, "policies names %s twice", n)
				}
				names[n] = true
			}
		}
	}
	for _, tun := range set.Tunnels {
		once(KindTunnel, tun.Metadata, tun.Source)
		if tun.Spec.Ingress == nil {
			continue
		}
		rules := *tun.Spec.Ingress
		if len(rules) == 0 {
			fail(tun.Source, "ingress is empty; it needs at least the last rule, which matches everything")
			continue
		}
		for i, r := range rules {
			last := i == len(rules)-1
			switch {
			case r.Service == "":
				fail(tun.Source, "ingress[%d] has no service", i)
			case last && (r.Hostname != nil || r.Path != nil):
				// Cloudflare refuses an ingress whose last rule does not
				// match everything.
				fail(tun.Source, "the last ingress rule must match everything: it has no hostname and no path")
			case !last && r.Hostname == nil && r.Path == nil:
				fail(tun.Source, "ingress[%d] matches everything, so the rules after it are never used", i)
			case r.Hostname != nil && (*r.Hostname == "" || *r.Hostname != strings.ToLower(*r.Hostname) || strings.ContainsAny(*r.Hostname, "/ ")):
				fail(tun.Source, "ingress[%d]: hostname %q is not a lowercase hostname", i, *r.Hostname)
			}
		}
	}
	return errs
}

// checkDuration accepts the forms Cloudflare writes, such as "24h" and
// "30m".
func checkDuration(s string) string {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return fmt.Sprintf("session_duration %q is not a duration such as 24h or 30m", s)
	}
	return ""
}

func checkRule(r AccessRule) string {
	n := 0
	for _, set := range []bool{r.Email != nil, r.EmailDomain != nil, r.Everyone != nil, r.ServiceToken != nil} {
		if set {
			n++
		}
	}
	switch {
	case n != 1:
		return "a rule has exactly one of email, email_domain, everyone, service_token"
	case r.Email != nil && !strings.Contains(*r.Email, "@"):
		return fmt.Sprintf("email %q is not an address", *r.Email)
	case r.EmailDomain != nil && (strings.Contains(*r.EmailDomain, "@") || *r.EmailDomain == ""):
		return fmt.Sprintf("email_domain %q is not a domain", *r.EmailDomain)
	case r.Everyone != nil && !*r.Everyone:
		return "everyone is written as true or not at all"
	case r.ServiceToken != nil && *r.ServiceToken == "":
		return "service_token has no name"
	}
	return ""
}
