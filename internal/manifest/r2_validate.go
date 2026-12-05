package manifest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// bucketName is the form of an R2 bucket name: 3 to 63 lowercase letters,
// digits and hyphens, starting and ending with a letter or digit.
var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

func validateR2(set *Set) Errors {
	var errs Errors
	fail := func(src Source, format string, args ...any) {
		errs = append(errs, &Error{Source: src, Message: fmt.Sprintf(format, args...)})
	}
	// A bucket is named by its jurisdiction and name, so two documents of
	// one name in two jurisdictions are two buckets. An unwritten
	// jurisdiction is default.
	seen := map[string]Source{}
	for _, b := range set.Buckets {
		m := b.Metadata
		if m.Name == "" {
			fail(b.Source, "metadata.name is missing")
			continue
		}
		if !bucketName.MatchString(m.Name) {
			fail(b.Source, "bucket name %q is not 3 to 63 lowercase letters, digits and hyphens that start and end with a letter or digit", m.Name)
		}
		switch m.Jurisdiction {
		case "", JurisdictionDefault, JurisdictionEU:
		case "fedramp":
			fail(b.Source, "jurisdiction fedramp is not supported: cf-infra has not been checked against it; write default or eu")
		default:
			fail(b.Source, "jurisdiction is %q, want %s or %s", m.Jurisdiction, JurisdictionDefault, JurisdictionEU)
		}
		key := KindR2Bucket + "\x00" + m.Account + "\x00" + m.BucketJurisdiction() + "\x00" + m.Name
		if prev, ok := seen[key]; ok {
			fail(b.Source, "%s %s in jurisdiction %s is also written at %s; a bucket is written by one document", KindR2Bucket, m.Name, m.BucketJurisdiction(), prev)
		} else {
			seen[key] = b.Source
		}
		s := b.Spec
		if s.LocationHint != nil {
			switch {
			case !slices.Contains(LocationHints, *s.LocationHint):
				fail(b.Source, "location_hint is %q, want one of %s", *s.LocationHint, strings.Join(LocationHints, ", "))
			case m.BucketJurisdiction() == JurisdictionEU:
				// A bucket in eu was placed in EEUR without a hint; a hint
				// there has no effect cf-infra can check.
				fail(b.Source, "location_hint is written for a bucket in jurisdiction eu, whose location the jurisdiction decides; remove it")
			}
		}
		if s.ManagedDomain != nil && s.ManagedDomain.Enabled == nil {
			fail(b.Source, "managed_domain has no enabled; write enabled: true or false")
		}
		if s.CORS != nil {
			for i, r := range *s.CORS {
				if msg := checkCORSRule(r); msg != "" {
					fail(b.Source, "cors[%d]: %s", i, msg)
				}
			}
		}
		if s.Lifecycle != nil {
			ids := map[string]bool{}
			for i, r := range *s.Lifecycle {
				if r.ID == "" {
					fail(b.Source, "lifecycle[%d] has no id; the API sorts rules by id, so cf-infra names each rule by it", i)
					continue
				}
				if ids[r.ID] {
					fail(b.Source, "lifecycle rule %q is written twice; ids are unique in a bucket", r.ID)
				}
				ids[r.ID] = true
				if msg := checkLifecycleRule(r); msg != "" {
					fail(b.Source, "lifecycle rule %q: %s", r.ID, msg)
				}
			}
		}
		switch b.CustomDomainsMode() {
		case Additive:
		case Authoritative:
			if s.CustomDomains == nil {
				fail(b.Source, "reconcile.custom_domains is authoritative but spec.custom_domains is not written; write custom_domains: [] to delete every one the bucket has")
			}
		default:
			fail(b.Source, "reconcile.custom_domains is %q, want %s or %s", b.CustomDomainsMode(), Additive, Authoritative)
		}
		inDoc := map[string]bool{}
		for _, d := range s.CustomDomainList() {
			if msg := CheckHostname(d.Domain); msg != "" {
				fail(b.Source, "%s", msg)
				continue
			}
			if inDoc[d.Domain] {
				fail(b.Source, "custom domain %s is written twice", d.Domain)
				continue
			}
			inDoc[d.Domain] = true
			if d.MinTLS != nil && !slices.Contains(MinTLSVersions, *d.MinTLS) {
				fail(b.Source, "custom domain %s: min_tls is %q, want one of %s", d.Domain, *d.MinTLS, strings.Join(MinTLSVersions, ", "))
			}
		}
	}
	return errs
}

// validateHostOwners checks that a hostname is the custom domain of one
// bucket or one Worker: two documents that write it would move it back and
// forth, and the API refuses the second.
func validateHostOwners(set *Set) Errors {
	var errs Errors
	owner := map[string]Source{}
	for _, d := range set.Workers {
		for _, c := range d.Spec.CustomDomainList() {
			if _, ok := owner[c.Hostname]; !ok {
				owner[c.Hostname] = d.Source
			}
		}
	}
	buckets := map[string]Source{}
	for _, b := range set.Buckets {
		for _, d := range b.Spec.CustomDomainList() {
			if d.Domain == "" {
				continue
			}
			if prev, ok := buckets[d.Domain]; ok {
				errs = append(errs, &Error{Source: b.Source, Message: fmt.Sprintf("custom domain %s is also written at %s; a hostname is a custom domain of one bucket", d.Domain, prev)})
				continue
			}
			buckets[d.Domain] = b.Source
			if prev, ok := owner[d.Domain]; ok {
				errs = append(errs, &Error{Source: b.Source, Message: fmt.Sprintf("custom domain %s is also a Worker's custom domain at %s; a hostname is a custom domain of one bucket or Worker", d.Domain, prev)})
			}
		}
	}
	return errs
}

func checkCORSRule(r CORSRule) string {
	a := r.Allowed
	switch {
	case a.Origins == nil || len(*a.Origins) == 0:
		return "allowed.origins is missing"
	case a.Methods == nil || len(*a.Methods) == 0:
		return "allowed.methods is missing"
	case r.MaxAgeSeconds != nil && *r.MaxAgeSeconds < 0:
		return fmt.Sprintf("max_age_seconds is %d; it cannot be negative", *r.MaxAgeSeconds)
	case r.ID != nil && *r.ID == "":
		return "id is empty"
	}
	for _, m := range *a.Methods {
		if !slices.Contains(CORSMethods, m) {
			return fmt.Sprintf("method %q is not one of %s", m, strings.Join(CORSMethods, ", "))
		}
	}
	return ""
}

func checkLifecycleRule(r LifecycleRule) string {
	switch {
	case r.Enabled == nil:
		return "enabled is missing"
	case r.Conditions == nil:
		// The API rejects a rule without conditions.
		return "conditions is missing; write conditions: {} for a rule that applies to every object"
	}
	if r.DeleteObjectsTransition != nil {
		if msg := checkCondition(r.DeleteObjectsTransition.Condition, true); msg != "" {
			return "delete_objects_transition: " + msg
		}
	}
	if r.AbortMultipartUploadsTransition != nil {
		if msg := checkCondition(r.AbortMultipartUploadsTransition.Condition, false); msg != "" {
			return "abort_multipart_uploads_transition: " + msg
		}
	}
	if r.StorageClassTransitions != nil {
		for i, t := range *r.StorageClassTransitions {
			if t.StorageClass == "" {
				return fmt.Sprintf("storage_class_transitions[%d] has no storage_class", i)
			}
			if msg := checkCondition(t.Condition, true); msg != "" {
				return fmt.Sprintf("storage_class_transitions[%d]: %s", i, msg)
			}
		}
	}
	return ""
}

// checkCondition checks a transition's condition. An aborted multipart
// upload has an age only.
func checkCondition(c *LifecycleCondition, dated bool) string {
	switch {
	case c == nil:
		return "condition is missing"
	case c.Type == ConditionAge:
		if c.MaxAge == nil || *c.MaxAge <= 0 || c.Date != nil {
			return "a condition of type Age has a positive max_age and no date"
		}
	case c.Type == ConditionDate && dated:
		if c.Date == nil || c.MaxAge != nil {
			return "a condition of type Date has a date and no max_age"
		}
		if _, err := time.Parse(time.RFC3339, *c.Date); err != nil {
			return fmt.Sprintf("date %q is not an RFC 3339 time such as 2030-01-01T00:00:00Z", *c.Date)
		}
	case dated:
		return fmt.Sprintf("condition type is %q, want %s or %s", c.Type, ConditionAge, ConditionDate)
	default:
		return fmt.Sprintf("condition type is %q, want %s", c.Type, ConditionAge)
	}
	return ""
}
