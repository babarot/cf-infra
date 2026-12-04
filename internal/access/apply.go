package access

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/write"
)

// ApplyPolicy creates or updates a policy. It returns the policy's ID,
// which an application created later in the same apply refers to.
func ApplyPolicy(ctx context.Context, c *cf.Client, accountID string, p *Plan) (write.Outcome, string) {
	return apply(ctx, c, policiesPath(accountID), p, nil)
}

// ApplyApp creates or updates an application. ids maps policy names to IDs,
// including policies created earlier in the same apply.
func ApplyApp(ctx context.Context, c *cf.Client, accountID string, p *Plan, ids map[string]string) write.Outcome {
	// The object read just before sending is checked again: a list may
	// leave out fields (scim_config) that a read of one object returns,
	// and the pre-send compare looks only at fields both reads have.
	fill := func(body map[string]any) error {
		if msg := Unmanageable(p.Name, body); msg != "" {
			return fmt.Errorf("%s; nothing was sent", msg)
		}
		if p.PolicyNames == nil {
			return nil
		}
		refs := make([]any, len(p.PolicyNames))
		for i, n := range p.PolicyNames {
			id, ok := ids[n]
			if !ok {
				return fmt.Errorf("policy %s has no ID", n)
			}
			refs[i] = map[string]any{"id": id, "precedence": float64(i + 1)}
		}
		body["policies"] = refs
		return nil
	}
	out, _ := apply(ctx, c, appsPath(accountID), p, fill)
	return out
}

func apply(ctx context.Context, c *cf.Client, base string, p *Plan, fill func(map[string]any) error) (write.Outcome, string) {
	if p.Create {
		body := clone(p.Set)
		if fill != nil {
			if err := fill(body); err != nil {
				return write.Outcome{Result: write.Failed, Err: err}, ""
			}
		}
		// Creating is not idempotent: a resend would make a second object
		// of the same name. The client resends it only after 429.
		raw, err := c.Write(ctx, http.MethodPost, base, body, cf.NonIdempotent)
		if err != nil {
			return write.FromError(err), ""
		}
		got, err := decode(raw)
		if err != nil {
			return write.Outcome{Result: write.Unknown, Err: fmt.Errorf("the response cannot be read: %w", err)}, ""
		}
		return verify(body, got.Raw), got.ID
	}

	path := base + "/" + p.ID
	raw, err := c.Get(ctx, path)
	if err != nil {
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("it could not be read again before sending: %w", err)}, p.ID
	}
	now, err := decode(raw)
	if err != nil {
		return write.Outcome{Result: write.Failed, Err: err}, p.ID
	}
	if diff := differences(p.Before, now.Raw, foldPolicies); len(diff) > 0 {
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("it changed after plan (%s); nothing was sent; run plan again", strings.Join(diff, ", "))}, p.ID
	}
	body := clone(now.Raw)
	for _, k := range p.Unset {
		delete(body, k)
	}
	maps.Copy(body, clone(p.Set))
	// An application's policies are always sent as {id, precedence}: the
	// read returns each policy's contents too, which a policy updated
	// earlier in this apply has changed.
	if pol, ok := body["policies"]; ok {
		body["policies"] = foldPolicies("policies", pol)
	}
	if fill != nil {
		if err := fill(body); err != nil {
			return write.Outcome{Result: write.Failed, Err: err}, p.ID
		}
	}
	// A PUT replaces the object with the same body each time, so a resend
	// is harmless and the client retries it like a read.
	raw, err = c.Write(ctx, http.MethodPut, path, body, cf.Idempotent)
	if err != nil {
		return write.FromError(err), p.ID
	}
	got, err := decode(raw)
	if err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("the response cannot be read: %w", err)}, p.ID
	}
	out := verify(body, got.Raw)
	if out.Result == write.Succeeded && p.Expect != nil {
		out = verify(p.Expect, got.Raw)
	}
	return out, p.ID
}

// verify compares the response with the body sent: every field sent must
// come back as sent, so that a field outside the manifest that the API
// reset is found (ADR-005). A new object gets
// an ID and defaults besides; only what was sent is compared.
func verify(sent, got map[string]any) write.Outcome {
	if diff := subsetDifferences(sent, got, foldPolicies); len(diff) > 0 {
		var m []string
		for _, k := range diff {
			m = append(m, fmt.Sprintf("%s is %s, sent %s", k, show(got[k]), show(sent[k])))
		}
		return write.Outcome{Result: write.Mismatched, Mismatches: m}
	}
	return write.Outcome{Result: write.Succeeded}
}

// foldPolicies turns an application's policies into {id, precedence}.
func foldPolicies(key string, v any) any {
	if key != "policies" {
		return v
	}
	list, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, len(list))
	for i, x := range list {
		m, _ := x.(map[string]any)
		prec := m["precedence"]
		if n, ok := prec.(json.Number); ok {
			f, _ := n.Float64()
			prec = f
		}
		out[i] = map[string]any{"id": m["id"], "precedence": prec}
	}
	return out
}
