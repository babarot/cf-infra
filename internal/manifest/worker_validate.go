package manifest

import (
	"fmt"
	"strings"
)

func validateWorkers(set *Set) Errors {
	var errs Errors
	fail := func(src Source, format string, args ...any) {
		errs = append(errs, &Error{Source: src, Message: fmt.Sprintf(format, args...)})
	}
	seen := map[string]Source{}
	// A pattern or a hostname belongs to one Worker; two documents that
	// write it would move it back and forth.
	patterns := map[string]Source{}
	hostnames := map[string]Source{}
	for _, d := range set.Workers {
		m := d.Metadata
		if m.Name == "" {
			fail(d.Source, "metadata.name is missing")
			continue
		}
		key := m.Account + "\x00" + m.Name
		if prev, ok := seen[key]; ok {
			fail(d.Source, "%s %s is also written at %s; a Worker is written by one document", KindWorker, m.Name, prev)
		} else {
			seen[key] = d.Source
		}
		for _, c := range []struct {
			field, mode, collection string
			written                 bool
		}{
			{"routes", d.RoutesMode(), "spec.routes", d.Spec.Routes != nil},
			{"custom_domains", d.CustomDomainsMode(), "spec.custom_domains", d.Spec.CustomDomains != nil},
		} {
			switch c.mode {
			case Additive:
			case Authoritative:
				if !c.written {
					fail(d.Source, "reconcile.%s is authoritative but %s is not written; write %s: [] to delete every one the Worker has", c.field, c.collection, c.field)
				}
			default:
				fail(d.Source, "reconcile.%s is %q, want %s or %s", c.field, c.mode, Additive, Authoritative)
			}
		}
		inDoc := map[string]bool{}
		for _, r := range d.Spec.RouteList() {
			if msg := CheckPattern(r.Pattern); msg != "" {
				fail(d.Source, "%s", msg)
				continue
			}
			if inDoc[r.Pattern] {
				fail(d.Source, "route %s is written twice", r.Pattern)
				continue
			}
			inDoc[r.Pattern] = true
			if prev, ok := patterns[r.Pattern]; ok {
				fail(d.Source, "route %s is also written at %s; a route belongs to one Worker", r.Pattern, prev)
			} else {
				patterns[r.Pattern] = d.Source
			}
		}
		inDoc = map[string]bool{}
		for _, c := range d.Spec.CustomDomainList() {
			if msg := CheckHostname(c.Hostname); msg != "" {
				fail(d.Source, "%s", msg)
				continue
			}
			if inDoc[c.Hostname] {
				fail(d.Source, "custom domain %s is written twice", c.Hostname)
				continue
			}
			inDoc[c.Hostname] = true
			if prev, ok := hostnames[c.Hostname]; ok {
				fail(d.Source, "custom domain %s is also written at %s; a hostname is a custom domain of one Worker", c.Hostname, prev)
			} else {
				hostnames[c.Hostname] = d.Source
			}
		}
	}
	return errs
}

// CheckPattern checks a route pattern: a hostname, perhaps starting with
// a wildcard, then a path. Patterns are compared as written, so the
// hostname is written in lower case.
func CheckPattern(p string) string {
	host, path := PatternHost(p)
	switch {
	case p == "":
		return "a route has no pattern"
	case strings.Contains(p, "://"):
		return fmt.Sprintf("route %s has a scheme; write the pattern without it, such as example.com/*", p)
	case host == "" || host == "*":
		return fmt.Sprintf("route %s has no hostname", p)
	case path == "":
		return fmt.Sprintf("route %s has no path; write a path, such as %s/*", p, p)
	case host != strings.ToLower(host):
		return fmt.Sprintf("route %s has upper case in its hostname; write it in lower case", p)
	case strings.HasSuffix(host, "."):
		return fmt.Sprintf("route %s has a trailing dot in its hostname", p)
	case strings.Contains(host[1:], "*"):
		return fmt.Sprintf("route %s has a wildcard inside its hostname; a wildcard can only start it", p)
	}
	return ""
}

// CheckHostname checks a custom domain's hostname: a whole hostname in
// lower case, without a wildcard, a path or a trailing dot.
func CheckHostname(h string) string {
	switch {
	case h == "":
		return "a custom domain has no hostname"
	case strings.ContainsAny(h, "*/:"):
		return fmt.Sprintf("custom domain %s is not a hostname; write a hostname without a wildcard, a scheme or a path", h)
	case h != strings.ToLower(h):
		return fmt.Sprintf("custom domain %s has upper case; write it in lower case", h)
	case strings.HasSuffix(h, "."):
		return fmt.Sprintf("custom domain %s has a trailing dot", h)
	case !strings.Contains(h, "."):
		return fmt.Sprintf("custom domain %s is not a hostname of a zone", h)
	}
	return ""
}
