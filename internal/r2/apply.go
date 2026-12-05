package r2

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/write"
)

// Step is one write apply sent for a bucket and its outcome.
type Step struct {
	// Name is create, cors, lifecycle, managed_domain or a custom domain's
	// DomainStep.
	Name    string
	Outcome write.Outcome
}

// Writes returns how many writes apply sends for the plan when each
// succeeds. The bucket is one change (Plan.Counts), applied only when all
// of them are.
func (p *Plan) Writes() int {
	n := 0
	for _, w := range []bool{p.Create, p.CORS != nil, p.Lifecycle != nil, p.ManagedDomain != nil} {
		if w {
			n++
		}
	}
	return n + len(p.Domains)
}

// Apply creates the bucket if the plan says so, then sends its CORS,
// lifecycle rules, r2.dev setting and custom domains, in that order. The
// first write that does not succeed stops the bucket; the steps returned
// are the writes sent. checkHosts reads again what plan read of the
// hostnames of the custom domains it attaches.
func Apply(ctx context.Context, c *cf.Client, accountID string, p *Plan, checkHosts func(context.Context) error) []Step {
	var steps []Step
	run := func(name string, f func() write.Outcome) bool {
		out := f()
		steps = append(steps, Step{Name: name, Outcome: out})
		return out.Result == write.Succeeded
	}
	if p.Create && !run("create", func() write.Outcome { return create(ctx, c, accountID, p) }) {
		return steps
	}
	if p.CORS != nil && !run("cors", func() write.Outcome { return applyCORS(ctx, c, accountID, p) }) {
		return steps
	}
	if p.Lifecycle != nil && !run("lifecycle", func() write.Outcome { return applyLifecycle(ctx, c, accountID, p) }) {
		return steps
	}
	if p.ManagedDomain != nil && !run("managed_domain", func() write.Outcome { return applyManaged(ctx, c, accountID, p) }) {
		return steps
	}
	if len(p.Domains) == 0 {
		return steps
	}
	if out := recheckDomains(ctx, c, accountID, p, checkHosts); out.Result != write.Succeeded {
		steps = append(steps, Step{Name: DomainStep(p.Domains[0].Domain), Outcome: out})
		return steps
	}
	for _, d := range p.Domains {
		if !run(DomainStep(d.Domain), func() write.Outcome { return applyDomain(ctx, c, accountID, p, d) }) {
			return steps
		}
	}
	return steps
}

// recheckDomains reads the bucket's custom domains again, and what plan
// read of the hostnames it attaches, before the first of them is sent. The
// certificate and ownership status is not compared: it moves on its own.
func recheckDomains(ctx context.Context, c *cf.Client, accountID string, p *Plan, checkHosts func(context.Context) error) write.Outcome {
	now, err := FetchCustomDomains(ctx, c, accountID, p.Jurisdiction, p.Name)
	if err != nil {
		return readFailed("custom domains", err)
	}
	if !sameDomains(now, p.Before.CustomDomains) {
		return changed("custom domains")
	}
	if checkHosts != nil {
		if err := checkHosts(ctx); err != nil {
			return write.Outcome{Result: write.Failed, Err: err}
		}
	}
	return write.Outcome{Result: write.Succeeded}
}

func sameDomains(a, b []CustomDomain) bool {
	key := func(d CustomDomain) string { return fmt.Sprintf("%s\x00%v\x00%s", d.Domain, d.Enabled, d.MinTLS) }
	ka := make([]string, 0, len(a))
	for _, d := range a {
		ka = append(ka, key(d))
	}
	kb := make([]string, 0, len(b))
	for _, d := range b {
		kb = append(kb, key(d))
	}
	slices.Sort(ka)
	slices.Sort(kb)
	return slices.Equal(ka, kb)
}

// applyDomain sends one custom domain. An attach is not sent again, since
// a second one fails on the first (10052) and would hide that it was made.
// Attaches and changes are checked against the response, which holds what
// was sent; a detach is checked by reading the list back, since the API
// answers a detach of a domain it does not have the same way.
func applyDomain(ctx context.Context, c *cf.Client, accountID string, p *Plan, d DomainChange) write.Outcome {
	path := customDomainsPath(accountID, p.Name)
	switch d.Op {
	case "-":
		if _, err := c.Write(ctx, http.MethodDelete, path+"/"+url.PathEscape(d.Domain), nil, cf.Idempotent, options(p.Jurisdiction)...); err != nil {
			return write.FromError(err)
		}
		now, err := FetchCustomDomains(ctx, c, accountID, p.Jurisdiction, p.Name)
		if err != nil {
			return notReadBack("custom domains", err)
		}
		if slices.ContainsFunc(now, func(x CustomDomain) bool { return x.Domain == d.Domain }) {
			return write.Outcome{Result: write.Mismatched, Mismatches: []string{"the custom domain is still listed"}}
		}
		return write.Outcome{Result: write.Succeeded}
	case "+":
		body := map[string]any{"domain": d.Domain, "zoneId": d.Zone.ID, "enabled": *d.Enabled}
		if d.MinTLS != nil {
			body["minTLS"] = *d.MinTLS
		}
		raw, err := c.Write(ctx, http.MethodPost, path, body, cf.NonIdempotent, options(p.Jurisdiction)...)
		if err != nil {
			return write.FromError(err)
		}
		return checkDomain(raw, d)
	}
	body := map[string]any{}
	if d.Enabled != nil {
		body["enabled"] = *d.Enabled
	}
	if d.MinTLS != nil {
		body["minTLS"] = *d.MinTLS
	}
	raw, err := c.Write(ctx, http.MethodPut, path+"/"+url.PathEscape(d.Domain), body, cf.Idempotent, options(p.Jurisdiction)...)
	if err != nil {
		return write.FromError(err)
	}
	return checkDomain(raw, d)
}

// checkDomain compares the response of an attach or a change with what
// was sent: the API answers with the fields it was sent.
func checkDomain(raw []byte, d DomainChange) write.Outcome {
	var got struct {
		Domain  string  `json:"domain"`
		Enabled *bool   `json:"enabled"`
		MinTLS  *string `json:"minTLS"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was sent, but the response cannot be read: %w", err)}
	}
	var diff []string
	if got.Domain != d.Domain {
		diff = append(diff, fmt.Sprintf("domain came back as %q", got.Domain))
	}
	if d.Enabled != nil && (got.Enabled == nil || *got.Enabled != *d.Enabled) {
		diff = append(diff, fmt.Sprintf("enabled came back as %s", showPtr(got.Enabled)))
	}
	if d.MinTLS != nil && (got.MinTLS == nil || *got.MinTLS != *d.MinTLS) {
		diff = append(diff, fmt.Sprintf("minTLS came back as %s", showPtr(got.MinTLS)))
	}
	if len(diff) > 0 {
		return write.Outcome{Result: write.Mismatched, Mismatches: diff}
	}
	return write.Outcome{Result: write.Succeeded}
}

func showPtr[T any](v *T) string {
	if v == nil {
		return "missing"
	}
	return fmt.Sprint(*v)
}

// create sends the creation, then reads the bucket back: it must be in the
// jurisdiction sent, and in the location the hint names.
func create(ctx context.Context, c *cf.Client, accountID string, p *Plan) write.Outcome {
	body := map[string]any{"name": p.Name}
	if p.LocationHint != "" {
		body["locationHint"] = p.LocationHint
	}
	// A creation is not sent again: a second one could fail on the bucket
	// the first made, and hide that it was made.
	if _, err := c.Write(ctx, http.MethodPost, bucketsPath(accountID), body, cf.NonIdempotent, options(p.Jurisdiction)...); err != nil {
		return write.FromError(err)
	}
	b, err := Lookup(ctx, c, accountID, p.Jurisdiction, p.Name)
	// The error is kept as a value, so that it is described without its
	// request path when it is printed.
	if err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but could not be read back: %w", err)}
	}
	if b == nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but could not be read back: the API says it does not exist")}
	}
	var diff []string
	if b.Jurisdiction != "" && b.Jurisdiction != p.Jurisdiction {
		diff = append(diff, fmt.Sprintf("jurisdiction came back as %s", b.Jurisdiction))
	}
	if p.LocationHint != "" && !strings.EqualFold(b.Location, p.LocationHint) {
		diff = append(diff, fmt.Sprintf("location came back as %s, not %s", b.Location, strings.ToUpper(p.LocationHint)))
	}
	if len(diff) > 0 {
		return write.Outcome{Result: write.Mismatched, Mismatches: diff}
	}
	return write.Outcome{Result: write.Succeeded}
}

// changed is the outcome of a write not sent because what it replaces
// changed after plan.
func changed(what string) write.Outcome {
	return write.Outcome{Result: write.Failed, Err: fmt.Errorf("its %s changed after plan; nothing was sent; run plan again", what)}
}

func readFailed(what string, err error) write.Outcome {
	return write.Outcome{Result: write.Failed, Err: fmt.Errorf("its %s could not be read again before sending: %w", what, err)}
}

func notReadBack(what string, err error) write.Outcome {
	return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("its %s was sent, but could not be read back: %w", what, err)}
}

func applyCORS(ctx context.Context, c *cf.Client, accountID string, p *Plan) write.Outcome {
	path := bucketPath(accountID, p.Name) + "/cors"
	now, err := FetchCORS(ctx, c, accountID, p.Jurisdiction, p.Name)
	if err != nil {
		return readFailed("CORS configuration", err)
	}
	// No configuration and one without rules are the same.
	if !sameRules(now, p.Before.CORS, false) {
		return changed("CORS configuration")
	}
	want := *p.CORS
	// Both replace the configuration with the same result each time, so a
	// resend is harmless.
	if len(want) == 0 {
		_, err = c.Write(ctx, http.MethodDelete, path, nil, cf.Idempotent, options(p.Jurisdiction)...)
	} else {
		_, err = c.Write(ctx, http.MethodPut, path, map[string]any{"rules": want}, cf.Idempotent, options(p.Jurisdiction)...)
	}
	if err != nil {
		return write.FromError(err)
	}
	got, err := FetchCORS(ctx, c, accountID, p.Jurisdiction, p.Name)
	if err != nil {
		return notReadBack("CORS configuration", err)
	}
	if !sameRules(got, want, false) {
		b, _ := json.Marshal(got)
		return write.Outcome{Result: write.Mismatched, Mismatches: []string{fmt.Sprintf("the CORS rules came back as %s", b)}}
	}
	return write.Outcome{Result: write.Succeeded}
}

func applyLifecycle(ctx context.Context, c *cf.Client, accountID string, p *Plan) write.Outcome {
	now, err := FetchLifecycle(ctx, c, accountID, p.Jurisdiction, p.Name)
	if err != nil {
		return readFailed("lifecycle rules", err)
	}
	if !sameRules(now, p.Before.Lifecycle, true) {
		return changed("lifecycle rules")
	}
	want := *p.Lifecycle
	if _, err := c.Write(ctx, http.MethodPut, bucketPath(accountID, p.Name)+"/lifecycle", map[string]any{"rules": want}, cf.Idempotent, options(p.Jurisdiction)...); err != nil {
		return write.FromError(err)
	}
	got, err := FetchLifecycle(ctx, c, accountID, p.Jurisdiction, p.Name)
	if err != nil {
		return notReadBack("lifecycle rules", err)
	}
	if !sameRules(got, want, true) {
		b, _ := json.Marshal(got)
		return write.Outcome{Result: write.Mismatched, Mismatches: []string{fmt.Sprintf("the lifecycle rules came back as %s", b)}}
	}
	return write.Outcome{Result: write.Succeeded}
}

func applyManaged(ctx context.Context, c *cf.Client, accountID string, p *Plan) write.Outcome {
	now, err := FetchManagedDomain(ctx, c, accountID, p.Jurisdiction, p.Name)
	if err != nil {
		return readFailed("r2.dev setting", err)
	}
	if p.Before.ManagedDomain == nil || now != *p.Before.ManagedDomain {
		return changed("r2.dev setting")
	}
	want := *p.ManagedDomain
	raw, err := c.Write(ctx, http.MethodPut, bucketPath(accountID, p.Name)+"/domains/managed", map[string]any{"enabled": want}, cf.Idempotent, options(p.Jurisdiction)...)
	if err != nil {
		return write.FromError(err)
	}
	got, err := managedEnabled(raw)
	if err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("the response cannot be read: %w", err)}
	}
	if got != want {
		return write.Outcome{Result: write.Mismatched, Mismatches: []string{fmt.Sprintf("enabled came back as %v", got)}}
	}
	return write.Outcome{Result: write.Succeeded}
}
