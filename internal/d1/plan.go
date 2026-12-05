package d1

import (
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/manifest"
)

// Line is one line of a planned change: Op "+" for a value a database is
// created with, "~" for a change.
type Line struct {
	Op       string
	Key      string
	Old, New string
}

// Plan is the planned change of one database.
type Plan struct {
	Name   string
	Create bool
	// Jurisdiction and LocationHint are sent with the creation; empty for
	// none.
	Jurisdiction string
	LocationHint string
	// ID is the existing database's UUID, which its update is sent to.
	// Empty for a database plan creates.
	ID string
	// Before is the read_replication object plan read, or the one a new
	// database has. The write compares it with a read made just before
	// sending.
	Before map[string]any
	// ReadReplication is the mode to send; empty when nothing is sent.
	ReadReplication string
	Lines           []Line
	Errors          []string
}

// Predicted is the read_replication of a database right after its
// creation, as measured: disabled.
func Predicted() map[string]any { return map[string]any{"mode": ModeDisabled} }

// Input is what Build compares.
type Input struct {
	Name string
	// Jurisdiction is the manifest's; empty when it does not write one.
	Jurisdiction string
	Spec         manifest.D1DatabaseSpec
	// Database is the database as read; nil when no database has the name
	// and plan creates it.
	Database *Database
}

// Build compares a manifest with the database.
func Build(in Input) *Plan {
	p := &Plan{Name: in.Name}
	s := in.Spec
	want := ""
	if s.ReadReplication != nil {
		want = s.ReadReplication.Mode
	}
	db := in.Database
	if db == nil {
		p.Create = true
		p.Before = Predicted()
		p.Jurisdiction = in.Jurisdiction
		if s.PrimaryLocationHint != nil {
			p.LocationHint = *s.PrimaryLocationHint
		}
		if p.Jurisdiction != "" {
			p.Lines = append(p.Lines, Line{Op: "+", Key: "jurisdiction", New: p.Jurisdiction})
		}
		if p.LocationHint != "" {
			p.Lines = append(p.Lines, Line{Op: "+", Key: "primary_location_hint", New: p.LocationHint})
		}
		// A new database has read replication disabled; another mode is a
		// write of its own after the creation.
		if want != "" && want != ModeDisabled {
			p.ReadReplication = want
			p.Lines = append(p.Lines, Line{Op: "+", Key: "read_replication.mode", New: want})
		}
		return p
	}
	p.ID = db.UUID
	p.Before = db.ReadReplication
	if db.Name != in.Name {
		// A name that is also another database's ID reads that database.
		p.Errors = append(p.Errors, fmt.Sprintf("database %s was read by name, but the API returned database %s", in.Name, db.Name))
		return p
	}
	if in.Jurisdiction != "" {
		switch {
		case !db.JurisdictionRead:
			p.Errors = append(p.Errors, fmt.Sprintf("the jurisdiction of database %s cannot be read, so jurisdiction: %s cannot be compared", in.Name, in.Jurisdiction))
		case db.Jurisdiction == "":
			p.Errors = append(p.Errors, fmt.Sprintf("jurisdiction is %s, but database %s has none, and a database's jurisdiction cannot change; remove jurisdiction from the manifest", in.Jurisdiction, in.Name))
		case db.Jurisdiction != in.Jurisdiction:
			p.Errors = append(p.Errors, fmt.Sprintf("jurisdiction is %s, but database %s is in %s, and a database's jurisdiction cannot change; set jurisdiction to %s",
				in.Jurisdiction, in.Name, db.Jurisdiction, db.Jurisdiction))
		}
	}
	if want != "" {
		have, ok := db.Mode()
		switch {
		case !ok:
			p.Errors = append(p.Errors, fmt.Sprintf("the read replication of database %s cannot be read, so it is not compared", in.Name))
		case len(db.UnknownReplicationKeys()) > 0:
			// The write sends mode only; what it does to fields cf-infra
			// does not know has not been checked.
			p.Errors = append(p.Errors, fmt.Sprintf("the read replication of database %s has fields cf-infra does not know (%s); sending mode alone might drop them, so change it in the dashboard or leave read_replication out of the manifest",
				in.Name, strings.Join(db.UnknownReplicationKeys(), ", ")))
		case p.ID == "" && have != want:
			p.Errors = append(p.Errors, fmt.Sprintf("database %s has no ID in the API's answer, so its read replication cannot be sent", in.Name))
		case have != want:
			p.ReadReplication = want
			p.Lines = append(p.Lines, Line{Op: "~", Key: "read_replication.mode", Old: have, New: want})
		}
	}
	return p
}

// HasChanges reports whether the database is created or changed.
func (p *Plan) HasChanges() bool {
	return p != nil && len(p.Errors) == 0 && (p.Create || p.ReadReplication != "")
}

// Counts counts the database: a new one is one creation, and a change to
// an existing one is one update.
func (p *Plan) Counts() (create, update, del int) {
	switch {
	case !p.HasChanges():
		return 0, 0, 0
	case p.Create:
		return 1, 0, 0
	}
	return 0, 1, 0
}
