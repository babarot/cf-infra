package importer

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/resolve"
)

// r2Buckets writes an account's R2 buckets in the default and eu
// jurisdictions into one file. fedramp is not read: cf-infra does not
// manage it.
func (im *Importer) r2Buckets(ctx context.Context, a resolve.Account) ([]File, error) {
	account := im.accountLine(a.Name)
	var docs, left []string
	for _, j := range []string{r2.Default, r2.EU} {
		names, err := r2.List(ctx, im.Client, a.ID, j)
		if err != nil {
			return nil, fmt.Errorf("the account's R2 buckets in jurisdiction %s cannot be listed: %w", j, err)
		}
		for _, n := range names {
			doc, notes, err := im.bucketDoc(ctx, a.ID, j, n, account)
			if err != nil {
				return nil, fmt.Errorf("bucket %s in jurisdiction %s cannot be read: %w", n, j, err)
			}
			docs = append(docs, doc)
			for _, x := range notes {
				left = append(left, fmt.Sprintf("R2Bucket %s/%s: %s", j, n, x))
			}
		}
	}
	if len(docs) == 0 {
		return nil, nil
	}
	return []File{{
		Path:    fileName("r2", account, a.Name) + ".yaml",
		Body:    []byte(strings.Join(docs, "---\n")),
		Summary: fmt.Sprintf("%d buckets", len(docs)),
		Left:    left,
	}}, nil
}

// bucketDoc writes one bucket: its location hint, r2.dev, CORS and
// lifecycle rules, the default rule included. A collection that cannot be
// written so that plan agrees is left out, with a comment.
func (im *Importer) bucketDoc(ctx context.Context, accountID, j, name, account string) (string, []string, error) {
	b, err := r2.Lookup(ctx, im.Client, accountID, j, name)
	if err != nil {
		return "", nil, err
	}
	if b == nil {
		return "", nil, fmt.Errorf("the bucket is listed, but the API says it does not exist")
	}
	cors, err := r2.FetchCORS(ctx, im.Client, accountID, j, name)
	if err != nil {
		return "", nil, fmt.Errorf("its CORS configuration cannot be read: %w", err)
	}
	lifecycle, err := r2.FetchLifecycle(ctx, im.Client, accountID, j, name)
	if err != nil {
		return "", nil, fmt.Errorf("its lifecycle rules cannot be read: %w", err)
	}
	managed, err := r2.FetchManagedDomain(ctx, im.Client, accountID, j, name)
	if err != nil {
		return "", nil, fmt.Errorf("its r2.dev setting cannot be read: %w", err)
	}
	// Custom domains that cannot be read are left out with a note: plan
	// then neither compares nor changes them.
	domains, domainsErr := r2.FetchCustomDomains(ctx, im.Client, accountID, j, name)

	var notes []string
	var spec strings.Builder
	// A bucket in eu is placed by its jurisdiction; a location hint there
	// is a manifest error.
	if j == r2.Default && b.Location != "" {
		hint := strings.ToLower(b.Location)
		if slices.Contains(manifest.LocationHints, hint) {
			spec.WriteString("  location_hint: " + quote(hint) + "\n")
		} else {
			notes = append(notes, "location_hint is not written: the bucket's location "+b.Location+" is not a hint cf-infra knows")
		}
	}
	spec.WriteString("  managed_domain:\n    enabled: " + strconv.FormatBool(managed) + "\n")
	// No CORS configuration is left unwritten, as the API reads it: an
	// error, not an empty list.
	if cors != nil {
		rules, why := r2.CORSFromAPI(cors)
		if why != "" {
			notes = append(notes, "cors is not written: "+why)
		} else {
			spec.WriteString("  cors:")
			writeCORS(&spec, rules)
		}
	}
	rules, why := r2.LifecycleFromAPI(lifecycle)
	if why != "" {
		notes = append(notes, "lifecycle is not written: "+why)
	} else {
		spec.WriteString("  lifecycle:")
		writeLifecycle(&spec, rules)
	}
	if domainsErr != nil {
		notes = append(notes, "custom_domains are not written: they cannot be read: "+cf.Describe(domainsErr))
	} else if len(domains) > 0 {
		var lines []string
		for _, d := range domains {
			msg := manifest.CheckHostname(d.Domain)
			if msg == "" && d.MinTLS != "" && !slices.Contains(manifest.MinTLSVersions, d.MinTLS) {
				msg = "custom domain " + d.Domain + " has min_tls " + d.MinTLS + ", which cf-infra does not know"
			}
			if msg != "" {
				notes = append(notes, "custom_domains are not written: "+msg)
				lines = nil
				break
			}
			l := "    - domain: " + quote(d.Domain) + "\n      enabled: " + strconv.FormatBool(d.Enabled) + "\n"
			if d.MinTLS != "" {
				l += "      min_tls: " + quote(d.MinTLS) + "\n"
			}
			lines = append(lines, l)
		}
		if len(lines) > 0 {
			spec.WriteString("  custom_domains:\n" + strings.Join(lines, ""))
		}
	}
	meta := account
	if j != r2.Default {
		meta += "  jurisdiction: " + j + "\n"
	}
	return header(notes, manifest.KindR2Bucket, name, meta) + "spec:\n" + spec.String(), notes, nil
}

func flowList(l []string) string {
	q := make([]string, len(l))
	for i, s := range l {
		q[i] = quote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func writeCORS(b *strings.Builder, rules []manifest.CORSRule) {
	if len(rules) == 0 {
		b.WriteString(" []\n")
		return
	}
	b.WriteString("\n")
	for _, r := range rules {
		prefix := "    - "
		line := func(s string) {
			b.WriteString(prefix + s + "\n")
			prefix = "      "
		}
		if r.ID != nil {
			line("id: " + quote(*r.ID))
		}
		line("allowed:")
		for _, f := range []struct {
			key string
			l   *[]string
		}{{"origins", r.Allowed.Origins}, {"methods", r.Allowed.Methods}, {"headers", r.Allowed.Headers}} {
			if f.l != nil {
				line("  " + f.key + ": " + flowList(*f.l))
			}
		}
		if r.ExposeHeaders != nil {
			line("expose_headers: " + flowList(*r.ExposeHeaders))
		}
		if r.MaxAgeSeconds != nil {
			line("max_age_seconds: " + strconv.Itoa(*r.MaxAgeSeconds))
		}
	}
}

func writeLifecycle(b *strings.Builder, rules []manifest.LifecycleRule) {
	if len(rules) == 0 {
		b.WriteString(" []\n")
		return
	}
	b.WriteString("\n")
	for _, r := range rules {
		b.WriteString("    - id: " + quote(r.ID) + "\n")
		if r.Enabled != nil {
			b.WriteString("      enabled: " + strconv.FormatBool(*r.Enabled) + "\n")
		}
		if r.Conditions != nil {
			if r.Conditions.Prefix != nil {
				b.WriteString("      conditions: { prefix: " + quote(*r.Conditions.Prefix) + " }\n")
			} else {
				b.WriteString("      conditions: {}\n")
			}
		}
		for _, t := range []struct {
			key string
			t   *manifest.LifecycleTransition
		}{{"delete_objects_transition", r.DeleteObjectsTransition}, {"abort_multipart_uploads_transition", r.AbortMultipartUploadsTransition}} {
			if t.t != nil {
				b.WriteString("      " + t.key + ":\n        condition: " + conditionFlow(t.t.Condition) + "\n")
			}
		}
		if r.StorageClassTransitions != nil {
			if len(*r.StorageClassTransitions) == 0 {
				b.WriteString("      storage_class_transitions: []\n")
				continue
			}
			b.WriteString("      storage_class_transitions:\n")
			for _, t := range *r.StorageClassTransitions {
				b.WriteString("        - condition: " + conditionFlow(t.Condition) + "\n")
				b.WriteString("          storage_class: " + quote(t.StorageClass) + "\n")
			}
		}
	}
}

func conditionFlow(c *manifest.LifecycleCondition) string {
	if c == nil {
		return "{}"
	}
	parts := []string{"type: " + quote(c.Type)}
	if c.MaxAge != nil {
		parts = append(parts, "max_age: "+strconv.Itoa(*c.MaxAge))
	}
	if c.Date != nil {
		parts = append(parts, "date: "+quote(*c.Date))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}
