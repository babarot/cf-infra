// Package zonesetting plans and applies the zone settings a Zone manifest
// writes (ADR-009). Settings the manifest does not write are neither read
// into the plan nor sent.
package zonesetting

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/write"
)

// FreePlan is the legacy ID of the Free plan, the only plan cf-infra
// writes settings on (ADR-009).
const FreePlan = "free"

// Remote is a zone setting as the API holds it.
type Remote struct {
	ID       string          `json:"id"`
	Value    json.RawMessage `json:"value"`
	Editable bool            `json:"editable"`
}

// Fetch reads every setting of a zone. The endpoint answers in one
// response, without pages.
func Fetch(ctx context.Context, c *cf.Client, zoneID string) (map[string]Remote, error) {
	raw, err := c.Get(ctx, "zones/"+zoneID+"/settings")
	if err != nil {
		return nil, err
	}
	var list []Remote
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("zone settings cannot be read: %w", err)
	}
	out := make(map[string]Remote, len(list))
	for _, r := range list {
		out[r.ID] = r
	}
	return out, nil
}

// Change sets one setting from Old to New.
type Change struct {
	ID       string
	Old, New string
}

// Plan is the settings part of a zone's plan.
type Plan struct {
	// Changes are sorted by ID, the order apply sends them in.
	Changes []Change
	// Errors leave the zone out of the plan.
	Errors []string
}

// HasChanges reports whether any setting changes.
func (p *Plan) HasChanges() bool { return p != nil && len(p.Changes) > 0 }

// Build compares the settings a manifest writes with the zone's. zonePlan
// is the zone's plan legacy ID.
func Build(zonePlan string, desired map[string]string, remote map[string]Remote) *Plan {
	p := &Plan{}
	if len(desired) == 0 {
		return p
	}
	if zonePlan != FreePlan {
		p.Errors = append(p.Errors, fmt.Sprintf("the zone is on the %q plan; cf-infra writes zone settings on Free zones only, the one plan it was checked on", zonePlan))
		return p
	}
	for _, id := range slices.Sorted(maps.Keys(desired)) {
		want := desired[id]
		r, ok := remote[id]
		if !ok {
			p.Errors = append(p.Errors, fmt.Sprintf("zone setting %s is not in the zone's settings", id))
			continue
		}
		var got string
		if err := json.Unmarshal(r.Value, &got); err != nil {
			p.Errors = append(p.Errors, fmt.Sprintf("zone setting %s holds %s, not a string value cf-infra can compare", id, string(r.Value)))
			continue
		}
		if got == want {
			continue
		}
		// editable alone does not say a setting can be written (ADR-009),
		// but false says it cannot.
		if !r.Editable {
			p.Errors = append(p.Errors, fmt.Sprintf("zone setting %s is not editable on this zone", id))
			continue
		}
		p.Changes = append(p.Changes, Change{ID: id, Old: got, New: want})
	}
	return p
}

// Apply sends one change and checks that the API holds the value sent.
// A PATCH of one value is idempotent, so it is retried like a read.
func Apply(ctx context.Context, c *cf.Client, zoneID string, ch Change) write.Outcome {
	raw, err := c.Write(ctx, http.MethodPatch, "zones/"+zoneID+"/settings/"+ch.ID, map[string]string{"value": ch.New}, cf.Idempotent)
	if err != nil {
		return write.FromError(err)
	}
	var r Remote
	if err := json.Unmarshal(raw, &r); err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("the response cannot be read: %w", err)}
	}
	var got string
	if err := json.Unmarshal(r.Value, &got); err != nil || got != ch.New {
		return write.Outcome{Result: write.Mismatched, Mismatches: []string{fmt.Sprintf("%s is %s, sent %q", ch.ID, string(r.Value), ch.New)}}
	}
	return write.Outcome{Result: write.Succeeded}
}
