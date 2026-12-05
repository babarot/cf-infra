package r2

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/write"
)

// Step is one write apply sent for a bucket and its outcome.
type Step struct {
	// Name is create, cors, lifecycle or managed_domain.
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
	return n
}

// Apply creates the bucket if the plan says so, then sends its CORS,
// lifecycle rules and r2.dev setting, in that order. The first write that
// does not succeed stops the bucket; the steps returned are the writes
// sent.
func Apply(ctx context.Context, c *cf.Client, accountID string, p *Plan) []Step {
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
	if p.ManagedDomain != nil {
		run("managed_domain", func() write.Outcome { return applyManaged(ctx, c, accountID, p) })
	}
	return steps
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
