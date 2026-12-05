package manifest

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// Warning is something validation lets through but reports.
type Warning struct {
	Source  Source
	Message string
}

// Validate checks the set without calling the API. It returns the problems
// that make a manifest wrong, and warnings.
func Validate(set *Set) (Errors, []Warning) {
	var errs Errors
	var warns []Warning
	seen := map[string]Source{}
	for _, z := range set.Zones {
		e, w := validateZone(z)
		errs = append(errs, e...)
		warns = append(warns, w...)
		key := strings.ToLower(strings.TrimSuffix(z.Metadata.Name, ".")) + "\x00" + z.Metadata.Account
		if prev, ok := seen[key]; ok && z.Metadata.Name != "" {
			errs = append(errs, &Error{Source: z.Source, Message: fmt.Sprintf("zone %s is also written at %s; a zone is written by one Zone", z.Metadata.Name, prev)})
		} else {
			seen[key] = z.Source
		}
	}
	errs = append(errs, validateAccess(set)...)
	errs = append(errs, validateR2(set)...)
	errs = append(errs, validateD1(set)...)
	errs = append(errs, validateWorkers(set)...)
	errs = append(errs, validateHostOwners(set)...)
	return errs, warns
}

func validateZone(z *ZoneDoc) (Errors, []Warning) {
	var errs Errors
	fail := func(src Source, format string, args ...any) {
		errs = append(errs, &Error{Source: src, Message: fmt.Sprintf(format, args...)})
	}
	zone := z.Metadata.Name
	if zone == "" {
		fail(z.Source, "metadata.name is missing")
		return errs, nil
	}
	if m := z.RecordsMode(); m != Additive && m != Authoritative {
		fail(z.Source, "reconcile.records is %q, want %s or %s", m, Additive, Authoritative)
	}
	if z.RecordsMode() == Authoritative && !z.HasRecords {
		fail(z.Source, "reconcile.records is authoritative but spec.records is not written; write records: [] to delete every record of the types authoritative deletes")
	}
	for _, rule := range z.IgnoredRecords() {
		if rule.Name == "" {
			fail(z.Source, "an ignore rule has no name")
			continue
		}
		if pattern, err := FQDN(zone, rule.Name); err == nil {
			if _, err := path.Match(pattern, ""); err != nil {
				fail(z.Source, "ignore name %q is not a valid pattern: %v", rule.Name, err)
			}
		}
	}

	for _, id := range slices.Sorted(maps.Keys(z.Spec.Settings)) {
		if msg := CheckSetting(id, z.Spec.Settings[id]); msg != "" {
			fail(z.Source, "%s", msg)
		}
	}

	var keys []RecordKey
	srcOf := map[string]Source{}
	for i, r := range z.Spec.RecordList() {
		src := z.RecordSources[i]
		key, ok := validateRecord(zone, r, func(format string, args ...any) { fail(src, format, args...) })
		if !ok {
			continue
		}
		for _, rule := range z.IgnoredRecords() {
			if rule.Matches(zone, key.Type, key.Name) {
				fail(src, "%s %s is written, and the ignore rule {name: %s, type: %s} leaves it alone; a record cannot be both", key.Type, r.Name, rule.Name, rule.Type)
			}
		}
		keys = append(keys, key)
		if _, ok := srcOf[key.Name]; !ok {
			srcOf[key.Name] = src
		}
	}
	conflicts, rfc := CheckConflicts(keys)
	for _, c := range conflicts {
		fail(srcOf[c.Name], "%s", c.Message)
	}
	var warns []Warning
	for _, c := range rfc {
		warns = append(warns, Warning{Source: srcOf[c.Name], Message: c.Message})
	}
	return errs, warns
}

// validateRecord checks one record and returns its key for the conflict
// rules. A record that names a Tunnel gets a placeholder content, so that
// two references to one Tunnel count as a duplicate.
func validateRecord(zone string, r Record, fail func(string, ...any)) (RecordKey, bool) {
	ok := true
	bad := func(format string, args ...any) { fail(format, args...); ok = false }
	name, err := FQDN(zone, r.Name)
	if err != nil {
		bad("record %s", err)
	}
	t := r.Type
	switch {
	case t == "":
		bad("record %s has no type", r.Name)
	case strings.ToUpper(t) != t:
		bad("record type %q must be written in upper case", t)
	case !SupportedType(t):
		bad("record type %s is not supported yet", t)
	}
	key := RecordKey{Type: t, Name: name}
	switch {
	case r.Content != nil && r.Tunnel != nil:
		bad("%s %s has both content and tunnel", t, r.Name)
	case r.Tunnel != nil:
		if t != "CNAME" {
			bad("%s %s names a tunnel; only a CNAME can", t, r.Name)
		}
		if *r.Tunnel == "" {
			bad("%s %s names an empty tunnel", t, r.Name)
		}
		key.Content = "tunnel:" + *r.Tunnel
	case r.Content != nil:
		if ok {
			c, err := Content(t, *r.Content)
			if err != nil {
				bad("%s %s: %s", t, r.Name, err)
			}
			key.Content = c
		}
	default:
		bad("%s %s has no content", t, r.Name)
	}
	switch {
	case t == "MX" && r.Priority == nil:
		bad("MX %s has no priority", r.Name)
	case t != "MX" && r.Priority != nil:
		bad("%s %s has a priority; only MX records have one", t, r.Name)
	}
	if r.Priority != nil {
		key.Priority = *r.Priority
	}
	if r.TTL != nil && *r.TTL < 1 {
		bad("%s %s has ttl %d; write 1 for automatic", t, r.Name, *r.TTL)
	}
	// The API stores a proxied record's TTL as automatic, whatever is sent,
	// without an error.
	if r.Proxied != nil && *r.Proxied && r.TTL != nil && *r.TTL != 1 {
		bad("%s %s is proxied with ttl %d; a proxied record's ttl is automatic (1)", t, r.Name, *r.TTL)
	}
	return key, ok
}
