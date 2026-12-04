package dns

import "strconv"

// Batch is the operations of one zone's DNS batch, in the order the API
// runs them: deletes, then patches, then posts.
type Batch struct {
	Deletes []string // record IDs
	Patches []Patch
	Posts   []Fields
}

// Len is the number of operations.
func (b Batch) Len() int { return len(b.Deletes) + len(b.Patches) + len(b.Posts) }

// Patch changes the fields it carries of one record.
type Patch struct {
	ID string `json:"id"`
	Fields
}

// Fields are the record fields a patch or post sends. A nil field is not
// sent.
type Fields struct {
	Type     string  `json:"type,omitempty"`
	Name     string  `json:"name,omitempty"`
	Content  *string `json:"content,omitempty"`
	TTL      *int    `json:"ttl,omitempty"`
	Proxied  *bool   `json:"proxied,omitempty"`
	Comment  *string `json:"comment,omitempty"`
	Priority *int    `json:"priority,omitempty"`
}

// AutoTTL is the TTL the API stores for "automatic".
const AutoTTL = 1

// newIDPrefix marks records a batch creates, whose IDs are not known yet.
const newIDPrefix = "new:"

// Predict returns the records of a zone after b is applied to remote. It is
// the one place that knows what the API does to the values it is sent, and
// plan's checks, the changes the plan shows as implied, and the check of
// each write's response all use it (ADR-005). The test fake does not use it.
func Predict(remote []Record, b Batch) []Record {
	deleted := map[string]bool{}
	for _, id := range b.Deletes {
		deleted[id] = true
	}
	patches := map[string]Fields{}
	for _, p := range b.Patches {
		patches[p.ID] = p.Fields
	}
	var out []Record
	for _, r := range remote {
		if deleted[r.ID] {
			continue
		}
		if f, ok := patches[r.ID]; ok {
			r = apply(r, f)
		}
		out = append(out, r)
	}
	for i, f := range b.Posts {
		r := Record{ID: newIDPrefix + strconv.Itoa(i), Type: f.Type, Name: f.Name, TTL: AutoTTL}
		out = append(out, apply(r, f))
	}
	return out
}

func apply(r Record, f Fields) Record {
	if f.Content != nil {
		r.Content = *f.Content
	}
	if f.TTL != nil {
		r.TTL = *f.TTL
	}
	if f.Proxied != nil {
		r.Proxied = *f.Proxied
	}
	if f.Comment != nil {
		r.Comment = *f.Comment
	}
	if f.Priority != nil {
		r.Priority = *f.Priority
	}
	// The API stores a proxied record's TTL as automatic, whatever TTL is
	// sent, without an error.
	if r.Proxied {
		r.TTL = AutoTTL
	}
	return r
}
