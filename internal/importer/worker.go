package importer

import (
	"context"
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/worker"
)

// workers writes an account's Workers into one file: each Worker's routes
// of every zone and its custom domains, additive, so that the plan right
// after shows no changes. Code and what deploys with it are not written
// (ADR-011).
func (im *Importer) workers(ctx context.Context, a resolve.Account) ([]File, error) {
	account := im.accountLine(a.Name)
	names, err := worker.List(ctx, im.Client, a.ID)
	if err != nil {
		return nil, fmt.Errorf("the account's Workers cannot be listed: %w", err)
	}
	domains, domainsErr := worker.Domains(ctx, im.Client, a.ID)
	var docs, left []string
	for _, n := range names {
		doc, notes := im.workerDoc(ctx, a.ID, n, account, domains, domainsErr)
		docs = append(docs, doc)
		for _, x := range notes {
			left = append(left, fmt.Sprintf("Worker %s: %s", n, x))
		}
	}
	if len(docs) == 0 {
		return nil, nil
	}
	return []File{{
		Path:    fileName("workers", account, a.Name) + ".yaml",
		Body:    []byte(strings.Join(docs, "---\n")),
		Summary: fmt.Sprintf("%d Workers", len(docs)),
		Left:    left,
	}}, nil
}

// workerDoc writes one Worker. A collection that cannot be read, or that
// holds an entry a manifest cannot write, is left out with a comment:
// writing part of it would read as all of it.
func (im *Importer) workerDoc(ctx context.Context, accountID, name, account string, domains []worker.Domain, domainsErr error) (string, []string) {
	var notes []string
	var spec strings.Builder
	routes, err := worker.ScriptRoutes(ctx, im.Client, accountID, name)
	switch {
	case err != nil:
		notes = append(notes, "routes are not written: they cannot be read: "+cf.Describe(err))
	default:
		var lines []string
		for _, r := range routes {
			if r.Script != name {
				continue
			}
			if msg := manifest.CheckPattern(r.Pattern); msg != "" {
				notes = append(notes, "routes are not written: "+msg)
				lines = nil
				break
			}
			lines = append(lines, "    - pattern: "+quote(r.Pattern)+"\n")
		}
		if len(lines) > 0 {
			spec.WriteString("  routes:\n" + strings.Join(lines, ""))
		}
	}
	switch {
	case domainsErr != nil:
		notes = append(notes, "custom_domains are not written: they cannot be read: "+cf.Describe(domainsErr))
	default:
		var lines []string
		for _, d := range domains {
			if d.Service != name {
				continue
			}
			if msg := manifest.CheckHostname(d.Hostname); msg != "" {
				notes = append(notes, "custom_domains are not written: "+msg)
				lines = nil
				break
			}
			lines = append(lines, "    - hostname: "+quote(d.Hostname)+"\n")
		}
		if len(lines) > 0 {
			spec.WriteString("  custom_domains:\n" + strings.Join(lines, ""))
		}
	}
	body := "spec: {}\n"
	if spec.Len() > 0 {
		body = "spec:\n" + spec.String()
	}
	return header(notes, manifest.KindWorker, name, account) + body, notes
}
