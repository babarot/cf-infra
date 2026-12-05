package d1

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/write"
)

// Step is one write apply sent for a database and its outcome.
type Step struct {
	// Name is create or read_replication.
	Name    string
	Outcome write.Outcome
}

// Writes returns how many writes apply sends for the plan when each
// succeeds. The database is one change (Plan.Counts), applied only when
// all of them are.
func (p *Plan) Writes() int {
	n := 0
	if p.Create {
		n++
	}
	if p.ReadReplication != "" {
		n++
	}
	return n
}

// Apply creates the database if the plan says so, then sends its read
// replication. A failed creation stops the database; the steps returned
// are the writes sent.
func Apply(ctx context.Context, c *cf.Client, accountID string, p *Plan) []Step {
	var steps []Step
	run := func(name string, f func() write.Outcome) bool {
		out := f()
		steps = append(steps, Step{Name: name, Outcome: out})
		return out.Result == write.Succeeded
	}
	id := p.ID
	if p.Create && !run("create", func() write.Outcome {
		var out write.Outcome
		id, out = create(ctx, c, accountID, p)
		return out
	}) {
		return steps
	}
	if p.ReadReplication != "" {
		run("read_replication", func() write.Outcome { return applyReadReplication(ctx, c, accountID, p, id) })
	}
	return steps
}

// create sends the creation and checks its response, the only place the
// location hint is read back. It returns the new database's ID. Read
// replication is not sent with the creation: whether the create body
// accepts it has not been checked, so it is a write of its own.
func create(ctx context.Context, c *cf.Client, accountID string, p *Plan) (string, write.Outcome) {
	body := map[string]any{"name": p.Name}
	if p.LocationHint != "" {
		body["primary_location_hint"] = p.LocationHint
	}
	if p.Jurisdiction != "" {
		body["jurisdiction"] = p.Jurisdiction
	}
	// A creation is not sent again: a second one could fail on the database
	// the first made, and hide that it was made.
	raw, err := c.Write(ctx, http.MethodPost, databasesPath(accountID), body, cf.NonIdempotent)
	if err != nil {
		out := write.FromError(err)
		switch {
		case hasCode(err, codeLimit):
			out.Err = fmt.Errorf("the account's database limit is reached, so the database was not created; the limit depends on the account's plan: %w", err)
		case hasCode(err, codeNameExists):
			out.Err = fmt.Errorf("a database of that name exists, made after plan; run plan again: %w", err)
		}
		return "", out
	}
	return checkCreated(raw, p)
}

// checkCreated compares a create response with the plan: the name, the
// jurisdiction sent (none reads null), the location hint (read back in
// upper case) and the read replication a new database has.
func checkCreated(raw json.RawMessage, p *Plan) (string, write.Outcome) {
	var r struct {
		Name                string  `json:"name"`
		UUID                string  `json:"uuid"`
		PrimaryLocationHint *string `json:"primary_location_hint"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but the response cannot be read: %w", err)}
	}
	db, err := parseDatabase(raw)
	if err != nil {
		return "", write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("it was created, but the response cannot be read: %w", err)}
	}
	var diff []string
	if db.Name != p.Name {
		diff = append(diff, fmt.Sprintf("name came back as %s", db.Name))
	}
	if r.UUID == "" {
		diff = append(diff, "the response has no ID")
	}
	switch {
	case !db.JurisdictionRead:
		diff = append(diff, "the response has no jurisdiction")
	case db.Jurisdiction != p.Jurisdiction:
		got := db.Jurisdiction
		if got == "" {
			got = "none"
		}
		diff = append(diff, fmt.Sprintf("jurisdiction came back as %s", got))
	}
	if p.LocationHint != "" {
		switch {
		case r.PrimaryLocationHint == nil:
			diff = append(diff, "the response has no primary_location_hint")
		case !strings.EqualFold(*r.PrimaryLocationHint, p.LocationHint):
			diff = append(diff, fmt.Sprintf("primary_location_hint came back as %s, not %s", *r.PrimaryLocationHint, strings.ToUpper(p.LocationHint)))
		}
	}
	if !reflect.DeepEqual(db.ReadReplication, Predicted()) {
		b, _ := json.Marshal(db.ReadReplication)
		diff = append(diff, fmt.Sprintf("read_replication came back as %s, not {\"mode\":\"disabled\"}", b))
	}
	if len(diff) > 0 {
		return r.UUID, write.Outcome{Result: write.Mismatched, Mismatches: diff}
	}
	return r.UUID, write.Outcome{Result: write.Succeeded}
}

// applyReadReplication reads the database again, sends the mode if
// neither the database nor its read replication changed after plan (for a
// new database, after its creation), and checks what comes back.
func applyReadReplication(ctx context.Context, c *cf.Client, accountID string, p *Plan, id string) write.Outcome {
	now, err := Lookup(ctx, c, accountID, p.Name)
	if err != nil {
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("its read replication could not be read again before sending: %w", err)}
	}
	switch {
	case now == nil:
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("it no longer exists; nothing was sent; run plan again")}
	case id == "" || now.UUID != id:
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("the database of this name changed after plan; nothing was sent; run plan again")}
	case !reflect.DeepEqual(now.ReadReplication, p.Before):
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("its read replication changed after plan; nothing was sent; run plan again")}
	}
	want := p.ReadReplication
	// The same mode sent again gives the same result, so a resend is
	// harmless.
	raw, err := c.Write(ctx, http.MethodPatch, databasePath(accountID, id), map[string]any{"read_replication": map[string]any{"mode": want}}, cf.Idempotent)
	if err != nil {
		return write.FromError(err)
	}
	got, err := parseDatabase(raw)
	if err != nil || got.ReadReplication == nil {
		// The response does not show read replication; read it back.
		got, err = Lookup(ctx, c, accountID, p.Name)
		if err != nil {
			return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("its read replication was sent, but could not be read back: %w", err)}
		}
		if got == nil {
			return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("its read replication was sent, but could not be read back: the API says the database does not exist")}
		}
	}
	if !reflect.DeepEqual(got.ReadReplication, map[string]any{"mode": want}) {
		b, _ := json.Marshal(got.ReadReplication)
		return write.Outcome{Result: write.Mismatched, Mismatches: []string{fmt.Sprintf("read_replication came back as %s", b)}}
	}
	return write.Outcome{Result: write.Succeeded}
}
