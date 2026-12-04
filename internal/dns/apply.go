package dns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/babarot/cf-infra/internal/cf"
)

// Result is the outcome of one write (ADR-006).
type Result int

const (
	// Failed: nothing was applied.
	Failed Result = iota
	// Succeeded: applied as sent, with the changes the plan showed as
	// implied.
	Succeeded
	// Mismatched: applied, but the response differs from what was predicted.
	Mismatched
	// Unknown: whether it was applied is not known.
	Unknown
)

func (r Result) String() string {
	switch r {
	case Succeeded:
		return "succeeded"
	case Mismatched:
		return "applied with a different result"
	case Unknown:
		return "unknown"
	}
	return "failed"
}

// Outcome is the result of a zone's batch.
type Outcome struct {
	Result Result
	Err    error
	// Mismatches says where the response differs from the prediction.
	Mismatches []string
}

type batchBody struct {
	Deletes []idOnly `json:"deletes,omitempty"`
	Patches []Patch  `json:"patches,omitempty"`
	Posts   []Fields `json:"posts,omitempty"`
}

type idOnly struct {
	ID string `json:"id"`
}

type batchResult struct {
	Deletes []recordJSON `json:"deletes"`
	Patches []recordJSON `json:"patches"`
	Posts   []recordJSON `json:"posts"`
}

// Apply sends the plan's batch and checks the response against the
// predicted records. The batch is atomic: a rejected batch changes nothing.
// It is not retried except after 429.
func Apply(ctx context.Context, c *cf.Client, zoneID string, p *Plan) Outcome {
	if !p.HasChanges() {
		return Outcome{Result: Succeeded}
	}
	body := batchBody{Patches: p.Batch.Patches, Posts: p.Batch.Posts}
	for _, id := range p.Batch.Deletes {
		body.Deletes = append(body.Deletes, idOnly{ID: id})
	}
	raw, err := c.Write(ctx, http.MethodPost, "zones/"+zoneID+"/dns_records/batch", body, cf.NonIdempotent)
	if err != nil {
		var apiErr *cf.Error
		if errors.As(err, &apiErr) && apiErr.Outcome() == cf.OutcomeRejected {
			return Outcome{Result: Failed, Err: err}
		}
		if errors.Is(err, context.Canceled) {
			return Outcome{Result: Unknown, Err: err}
		}
		return Outcome{Result: Unknown, Err: err}
	}
	var res batchResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return Outcome{Result: Mismatched, Err: fmt.Errorf("the batch response cannot be read: %w", err)}
	}
	if m := verify(p, res); len(m) > 0 {
		return Outcome{Result: Mismatched, Mismatches: m}
	}
	return Outcome{Result: Succeeded}
}

// verify compares the batch's response with the predicted records.
func verify(p *Plan, res batchResult) []string {
	var out []string
	predicted := map[string]Record{}
	var created []Record
	for _, r := range p.Predicted {
		if len(r.ID) > len(newIDPrefix) && r.ID[:len(newIDPrefix)] == newIDPrefix {
			created = append(created, r)
			continue
		}
		predicted[r.ID] = r
	}
	if len(res.Deletes) != len(p.Batch.Deletes) {
		out = append(out, fmt.Sprintf("%d records deleted, %d planned", len(res.Deletes), len(p.Batch.Deletes)))
	}
	if len(res.Patches) != len(p.Batch.Patches) {
		out = append(out, fmt.Sprintf("%d records changed, %d planned", len(res.Patches), len(p.Batch.Patches)))
	}
	for _, j := range res.Patches {
		want, ok := predicted[j.ID]
		if !ok {
			out = append(out, fmt.Sprintf("record %s was changed but not planned", j.ID))
			continue
		}
		out = append(out, compare(want, j.record())...)
	}
	if len(res.Posts) != len(created) {
		out = append(out, fmt.Sprintf("%d records created, %d planned", len(res.Posts), len(created)))
	} else {
		for i, j := range res.Posts {
			out = append(out, compare(created[i], j.record())...)
		}
	}
	return out
}

func compare(want, got Record) []string {
	var out []string
	where := want.Type + " " + want.Name
	diff := func(field string, w, g any) {
		if w != g {
			out = append(out, fmt.Sprintf("%s: %s is %v, predicted %v", where, field, g, w))
		}
	}
	diff("type", want.Type, got.Type)
	diff("name", want.Name, got.Name)
	diff("content", want.Content, got.Content)
	diff("ttl", want.TTL, got.TTL)
	diff("proxied", want.Proxied, got.Proxied)
	diff("comment", want.Comment, got.Comment)
	if want.Type == "MX" {
		diff("priority", want.Priority, got.Priority)
	}
	return out
}
