package manifest

import (
	"fmt"
	"slices"
	"strings"
)

func validateD1(set *Set) Errors {
	var errs Errors
	fail := func(src Source, format string, args ...any) {
		errs = append(errs, &Error{Source: src, Message: fmt.Sprintf(format, args...)})
	}
	// A database's name is unique in its account, whatever its
	// jurisdiction.
	seen := map[string]Source{}
	for _, d := range set.Databases {
		m := d.Metadata
		if m.Name == "" {
			fail(d.Source, "metadata.name is missing")
			continue
		}
		switch m.Jurisdiction {
		case "", JurisdictionEU:
		case "fedramp":
			fail(d.Source, "jurisdiction fedramp is not supported: cf-infra has not been checked against it; write eu or leave jurisdiction out")
		default:
			fail(d.Source, "jurisdiction is %q, want %s, or leave it out for a database without one", m.Jurisdiction, JurisdictionEU)
		}
		key := KindD1Database + "\x00" + m.Account + "\x00" + m.Name
		if prev, ok := seen[key]; ok {
			fail(d.Source, "%s %s is also written at %s; a database is written by one document", KindD1Database, m.Name, prev)
		} else {
			seen[key] = d.Source
		}
		s := d.Spec
		if s.PrimaryLocationHint != nil {
			switch {
			case !slices.Contains(LocationHints, *s.PrimaryLocationHint):
				fail(d.Source, "primary_location_hint is %q, want one of %s", *s.PrimaryLocationHint, strings.Join(LocationHints, ", "))
			case m.Jurisdiction == JurisdictionEU:
				// What a hint does inside a jurisdiction has not been
				// checked; for buckets the jurisdiction decided the
				// location.
				fail(d.Source, "primary_location_hint is written for a database in jurisdiction eu, whose location the jurisdiction decides; remove it")
			}
		}
		if r := s.ReadReplication; r != nil {
			switch r.Mode {
			case ReadReplicationAuto, ReadReplicationDisabled:
			case "":
				fail(d.Source, "read_replication has no mode; write mode: %s or %s", ReadReplicationAuto, ReadReplicationDisabled)
			default:
				fail(d.Source, "read_replication.mode is %q, want %s or %s", r.Mode, ReadReplicationAuto, ReadReplicationDisabled)
			}
		}
	}
	return errs
}
