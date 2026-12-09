package importer

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/babarot/cf-infra/internal/d1"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
)

// d1Databases writes an account's D1 databases into one file. The list
// does not hold read replication, so each database is read by name.
func (im *Importer) d1Databases(ctx context.Context, a resolve.Account) ([]File, error) {
	account := im.accountLine(a.Name)
	names, err := d1.List(ctx, im.Client, a.ID)
	if err != nil {
		return nil, fmt.Errorf("the account's D1 databases cannot be listed: %w", err)
	}
	// The list is newest first; name order keeps the file stable.
	slices.Sort(names)
	var docs, left []string
	for _, n := range names {
		doc, notes, err := im.databaseDoc(ctx, a.ID, n, account)
		if err != nil {
			return nil, fmt.Errorf("database %s cannot be read: %w", n, err)
		}
		docs = append(docs, doc)
		for _, x := range notes {
			left = append(left, fmt.Sprintf("D1Database %s: %s", n, x))
		}
	}
	if len(docs) == 0 {
		return nil, nil
	}
	return []File{{
		Path:    fileName("d1", account, a.Name) + ".yaml",
		Body:    []byte(strings.Join(docs, "---\n")),
		Summary: fmt.Sprintf("%d databases", len(docs)),
		Left:    left,
	}}, nil
}

// databaseDoc writes one database: its jurisdiction, when it has one, and
// its read replication. The location hint is not read back, so it is not
// written. What cannot be written so that plan agrees is left out, with a
// comment.
func (im *Importer) databaseDoc(ctx context.Context, accountID, name, account string) (string, []string, error) {
	db, err := d1.Lookup(ctx, im.Client, accountID, name)
	if err != nil {
		return "", nil, err
	}
	if db == nil {
		return "", nil, fmt.Errorf("the database is listed, but the API says it does not exist")
	}
	if db.Name != name {
		return "", nil, fmt.Errorf("the database is listed, but reading it by name returned database %s", db.Name)
	}
	var notes []string
	meta := account
	switch db.Jurisdiction {
	case "":
	case manifest.JurisdictionEU:
		meta += "  jurisdiction: " + quote(db.Jurisdiction) + "\n"
	default:
		// Left out, the jurisdiction is not compared.
		notes = append(notes, "jurisdiction is not written: cf-infra does not support jurisdiction "+db.Jurisdiction)
	}
	spec := "spec: {}\n"
	mode, ok := db.Mode()
	switch {
	case !ok:
		notes = append(notes, "read_replication is not written: it cannot be read")
	case len(db.UnknownReplicationKeys()) > 0:
		notes = append(notes, "read_replication is not written: it has fields cf-infra does not know: "+strings.Join(db.UnknownReplicationKeys(), ", "))
	case mode != manifest.ReadReplicationAuto && mode != manifest.ReadReplicationDisabled:
		notes = append(notes, "read_replication is not written: cf-infra does not know the mode "+mode)
	default:
		spec = "spec:\n  read_replication:\n    mode: " + quote(mode) + "\n"
	}
	return header(notes, manifest.KindD1Database, name, meta) + spec, notes, nil
}
