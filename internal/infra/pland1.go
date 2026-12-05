package infra

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/babarot/cf-infra/internal/d1"
	"github.com/babarot/cf-infra/internal/resolve"
)

// databaseName is how a database target is named: its account and name.
func databaseName(account, name string) string {
	if account != "" {
		return account + "/" + name
	}
	return name
}

// planD1 resolves the accounts of the database targets, reads each
// database by name and plans it. A name the API does not know is planned
// as a creation: names are unique in an account, so the read by name
// establishes absence (ADR-011). Databases depend on no target and no
// target depends on them.
func (e *Engine) planD1(ctx context.Context, res *PlanResult, accounts *accountCache) error {
	var targets []*Target
	for _, t := range res.Targets {
		if t.databaseDoc != nil {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	list, err := accounts.get(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return context.Canceled
		}
		return fmt.Errorf("accounts cannot be listed: %s", describe(err))
	}
	for _, t := range targets {
		a, err := resolve.FindAccount(list, t.databaseDoc.Metadata.Account)
		if err != nil {
			t.Err = err
			continue
		}
		t.account = a
		t.Name = databaseName(a.Name, t.databaseDoc.Metadata.Name)
	}
	// Two documents can name one database, one with metadata.account and
	// one without; both would be planned against the same snapshot.
	for i, t := range targets {
		for _, o := range targets[i+1:] {
			if t.Err == nil && o.Err == nil && t.account.ID == o.account.ID && t.databaseDoc.Metadata.Name == o.databaseDoc.Metadata.Name {
				msg := fmt.Errorf("%s %s is written by two documents; a database is written by one", t.Kind, t.Name)
				t.Err, o.Err = msg, msg
			}
		}
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchConcurrency)
	for _, t := range targets {
		if t.Err != nil {
			continue
		}
		g.Go(func() error {
			began := e.now()
			e.planDatabase(gctx, t)
			t.elapsed = e.now().Sub(began)
			return nil
		})
	}
	_ = g.Wait()
	if ctx.Err() != nil {
		return context.Canceled
	}
	return nil
}

// planDatabase reads a database by name and plans it. The read holds its
// jurisdiction and read replication, which the list does not.
func (e *Engine) planDatabase(ctx context.Context, t *Target) {
	m := t.databaseDoc.Metadata
	db, err := d1.Lookup(ctx, e.Client, t.account.ID, m.Name)
	if err != nil {
		t.Err = fmt.Errorf("the database cannot be read: %s", describeWith(err, d1.ReadPermission))
		return
	}
	t.Database = d1.Build(d1.Input{Name: m.Name, Jurisdiction: m.Jurisdiction, Spec: t.databaseDoc.Spec, Database: db})
	if len(t.Database.Errors) > 0 {
		t.Err = errors.New(strings.Join(t.Database.Errors, "\n"))
	}
}
