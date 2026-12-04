package manifest

import (
	"fmt"
	"sort"
)

// RecordKey is what the conflict rules look at in one record.
type RecordKey struct {
	Type    string
	Name    string // stored form
	Content string // stored form
	// Priority is part of an MX record's identity for duplicates.
	Priority int
}

// Conflict is a combination of records at one name.
type Conflict struct {
	Name    string
	Message string
}

// cnameExclusive are the types the API rejects beside a CNAME at the same
// name (codes 81053 and 81054). Two CNAMEs at a name
// are rejected too.
var cnameExclusive = map[string]bool{"A": true, "AAAA": true, "CNAME": true}

// cnameRFC are the types the API accepts beside a CNAME although RFC 1034
// forbids it (measured on a zone not yet active). They are warnings (ADR-003).
var cnameRFC = map[string]bool{"TXT": true, "MX": true, "NS": true, "CAA": true, "HTTPS": true}

// CheckConflicts applies the rules to a set of records, such as one
// manifest or the state a plan would produce. It returns the combinations
// the API rejects (errors) and those it accepts against RFC 1034
// (warnings), each sorted by name.
func CheckConflicts(records []RecordKey) (errs, warns []Conflict) {
	byName := map[string][]RecordKey{}
	for _, r := range records {
		byName[r.Name] = append(byName[r.Name], r)
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		rs := byName[name]
		cnames := 0
		seen := map[RecordKey]bool{}
		types := map[string]bool{}
		for _, r := range rs {
			if seen[r] {
				errs = append(errs, Conflict{Name: name, Message: fmt.Sprintf("%s %s %q is written twice", r.Type, name, r.Content)})
			}
			seen[r] = true
			types[r.Type] = true
			if r.Type == "CNAME" {
				cnames++
			}
		}
		if cnames == 0 {
			continue
		}
		if cnames > 1 {
			errs = append(errs, Conflict{Name: name, Message: fmt.Sprintf("%s has %d CNAME records; a name holds at most one", name, cnames)})
		}
		for _, t := range sortedKeys(types) {
			if t != "CNAME" && cnameExclusive[t] {
				errs = append(errs, Conflict{Name: name, Message: fmt.Sprintf("%s has a CNAME and an %s record; Cloudflare rejects this. To replace the %s record with the CNAME, delete it in the dashboard first, or write it out of the zone with reconcile.records: authoritative", name, t, t)})
			}
			if cnameRFC[t] {
				warns = append(warns, Conflict{Name: name, Message: fmt.Sprintf("%s has a CNAME and a %s record: Cloudflare accepts this, RFC 1034 does not", name, t)})
			}
		}
	}
	return errs, warns
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
