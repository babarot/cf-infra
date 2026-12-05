// Package d1 plans and applies D1 databases: their existence, the
// jurisdiction and location hint they are created with, and read
// replication (ADR-011).
//
// A database's name is unique in its account, and a database is read by
// name. Its jurisdiction cannot change, and its location hint is not read
// back, so the hint is checked against the create response only. Read
// replication is the one value that changes after creation. Just before it
// is written, the database is read again and compared with what plan read;
// after it, the result is compared with the prediction (ADR-005).
// Databases are never deleted.
//
// plan reads with the D1 Read permission; apply writes with D1 Write.
package d1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"

	"github.com/babarot/cf-infra/internal/cf"
)

// Error codes of the D1 API, as measured.
const (
	// codeNotFound: no database of the name or ID read.
	codeNotFound = 7404
	// codeLimit: the account has as many databases as its plan allows.
	codeLimit = 7406
	// codeNameExists: a database of the name exists in the account.
	codeNameExists = 7502
)

// Permissions are the token permissions D1 needs, for error messages.
const (
	ReadPermission  = "D1 Read"
	WritePermission = "D1 Write"
)

// Read replication modes.
const (
	ModeAuto     = "auto"
	ModeDisabled = "disabled"
)

func databasesPath(accountID string) string { return "accounts/" + accountID + "/d1/database" }

func databasePath(accountID, nameOrID string) string {
	return databasesPath(accountID) + "/" + url.PathEscape(nameOrID)
}

// Database is a database as a read of one returns it.
type Database struct {
	UUID string
	Name string
	// Jurisdiction is empty when the API reads null: the database has none.
	Jurisdiction string
	// JurisdictionRead is false when the read has no jurisdiction field,
	// so that a missing field is never taken as none (ADR-001).
	JurisdictionRead bool
	// ReadReplication is the read_replication object as read; nil when the
	// read has none.
	ReadReplication map[string]any
}

// Mode returns the read replication mode, and false when it cannot be
// read.
func (d *Database) Mode() (string, bool) {
	if d.ReadReplication == nil {
		return "", false
	}
	m, ok := d.ReadReplication["mode"].(string)
	return m, ok
}

// UnknownReplicationKeys returns the keys of read_replication other than
// mode, which cf-infra does not know, sorted.
func (d *Database) UnknownReplicationKeys() []string {
	var out []string
	for k := range d.ReadReplication {
		if k != "mode" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func parseDatabase(raw json.RawMessage) (*Database, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("the database cannot be read: %w", err)
	}
	d := &Database{}
	if err := json.Unmarshal(m["name"], &d.Name); err != nil || d.Name == "" {
		return nil, fmt.Errorf("the database cannot be read: it has no name")
	}
	_ = json.Unmarshal(m["uuid"], &d.UUID)
	if j, ok := m["jurisdiction"]; ok {
		var s *string
		if err := json.Unmarshal(j, &s); err == nil {
			d.JurisdictionRead = true
			if s != nil {
				d.Jurisdiction = *s
			}
		}
	}
	if r, ok := m["read_replication"]; ok {
		var rr map[string]any
		if err := json.Unmarshal(r, &rr); err == nil && rr != nil {
			d.ReadReplication = rr
		}
	}
	return d, nil
}

// Lookup reads a database by name. It returns nil without an error when
// the API says no database has the name.
func Lookup(ctx context.Context, c *cf.Client, accountID, name string) (*Database, error) {
	raw, err := c.Get(ctx, databasePath(accountID, name))
	if err != nil {
		if hasCode(err, codeNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return parseDatabase(raw)
}

// List returns the names of an account's databases. The list does not
// hold read replication, and its table counts can be wrong, so a database
// is read one by one.
func List(ctx context.Context, c *cf.Client, accountID string) ([]string, error) {
	items, err := c.List(ctx, databasesPath(accountID), url.Values{})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, raw := range items {
		var d struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &d); err != nil || d.Name == "" {
			return nil, fmt.Errorf("a database of the list cannot be read")
		}
		out = append(out, d.Name)
	}
	return out, nil
}

func hasCode(err error, code int) bool {
	e, ok := errors.AsType[*cf.Error](err)
	return ok && e.HasCode(code)
}
