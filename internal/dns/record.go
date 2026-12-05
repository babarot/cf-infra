// Package dns plans and applies the DNS records of one zone.
//
// Records are owned per type and name (ADR-003): writing one record of a
// type and name declares that whole set. Changes go out as PATCH, POST and
// DELETE operations in one atomic batch per zone.
package dns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/babarot/cf-infra/internal/cf"
)

// Record is a record as Cloudflare holds it, or as cf-infra predicts it
// will after an apply.
type Record struct {
	ID       string
	Type     string
	Name     string // stored form: lowercase FQDN
	Content  string
	TTL      int // 1 is automatic
	Proxied  bool
	Comment  string
	Priority int
	// ReadOnly records were made by other systems (Workers, R2) and are
	// not compared.
	ReadOnly bool
	// R2Bucket names the bucket whose custom domain made the record, as
	// meta.r2_bucket holds it: "<jurisdiction>_<name>" outside default.
	R2Bucket string
}

type recordJSON struct {
	ID       string  `json:"id"`
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Content  string  `json:"content"`
	TTL      int     `json:"ttl"`
	Proxied  bool    `json:"proxied"`
	Comment  *string `json:"comment"`
	Priority *int    `json:"priority"`
	Meta     struct {
		ReadOnly bool   `json:"read_only"`
		R2Bucket string `json:"r2_bucket"`
	} `json:"meta"`
}

func (j recordJSON) record() Record {
	r := Record{ID: j.ID, Type: j.Type, Name: j.Name, Content: j.Content, TTL: j.TTL, Proxied: j.Proxied, ReadOnly: j.Meta.ReadOnly, R2Bucket: j.Meta.R2Bucket}
	if j.Comment != nil {
		r.Comment = *j.Comment
	}
	if j.Priority != nil {
		r.Priority = *j.Priority
	}
	return r
}

// Fetch reads every record of a zone. It fails unless the listing is
// complete, so that a record is never read as absent.
func Fetch(ctx context.Context, c *cf.Client, zoneID string) ([]Record, error) {
	items, err := c.List(ctx, "zones/"+zoneID+"/dns_records", url.Values{})
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(items))
	seen := map[string]bool{}
	for _, raw := range items {
		var j recordJSON
		if err := json.Unmarshal(raw, &j); err != nil {
			return nil, fmt.Errorf("a DNS record cannot be read: %w", err)
		}
		r := j.record()
		// Pages are read by offset; a record made or deleted between two
		// page reads shifts the rest, and one record can show up twice.
		// Planned on, the second copy would be deleted as a leftover.
		if seen[r.ID] {
			return nil, &cf.IncompleteError{Path: "dns_records", Reason: "a record is listed twice; the zone changed while it was read"}
		}
		seen[r.ID] = true
		out = append(out, r)
	}
	return out, nil
}
