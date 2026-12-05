// Package importer writes manifests from what Cloudflare holds, so that a
// plan of them right after shows no changes. It only reads. What it cannot write so that plan agrees, it leaves
// out and says why in a comment, rather than writing it partly.
package importer

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
)

// File is one manifest to write.
type File struct {
	// Path is relative to the directory import writes to.
	Path string
	Body []byte
	// Summary says what the file holds, for the log.
	Summary string
	// Left are the things left out, also written as comments in the file.
	Left []string
}

// Target names what to import: Kind is "zone", "access", "tunnel", "r2",
// "d1" or "workers", and Name is a zone or Tunnel name (empty for the
// others).
type Target struct {
	Kind, Name string
}

// ParseTarget reads zone/<name>, access, tunnel/<name>, r2, d1 or
// workers.
func ParseTarget(s string) (Target, error) {
	if s == "access" || s == "r2" || s == "d1" || s == "workers" {
		return Target{Kind: s}, nil
	}
	kind, name, ok := strings.Cut(s, "/")
	if ok && name != "" && (kind == "zone" || kind == "tunnel") {
		return Target{Kind: kind, Name: name}, nil
	}
	return Target{}, fmt.Errorf("%q is not a target: write zone/<name>, access, tunnel/<name>, r2, d1 or workers", s)
}

// Error is a target that could not be read; nothing is written for it.
type Error struct {
	Target string
	Err    error
}

func (e *Error) Error() string { return e.Target + ": " + cf.Describe(e.Err) }

// Importer reads Cloudflare once per account and builds files.
type Importer struct {
	Client   *cf.Client
	accounts []resolve.Account
	zones    []resolve.Zone
	tunnels  map[string][]resolve.Tunnel
}

// Build reads what the targets name, every zone, Access, Tunnel, R2
// bucket, D1 database and Worker the token can see when there are none,
// and
// returns the files. A target that
// cannot be read is returned as an Error, and the others still are.
func (im *Importer) Build(ctx context.Context, targets []Target) ([]File, []*Error, error) {
	var err error
	if im.zones, err = resolve.Zones(ctx, im.Client); err != nil {
		return nil, nil, fmt.Errorf("zones cannot be listed: %w", err)
	}
	if im.accounts, err = resolve.Accounts(ctx, im.Client); err != nil {
		return nil, nil, fmt.Errorf("accounts cannot be listed: %w", err)
	}
	im.tunnels = map[string][]resolve.Tunnel{}
	all := len(targets) == 0
	if all {
		// One target per name: zone() writes every account's zone of it.
		seen := map[string]bool{}
		for _, z := range im.zones {
			if !seen[z.Name] {
				seen[z.Name] = true
				targets = append(targets, Target{Kind: "zone", Name: z.Name})
			}
		}
		targets = append(targets, Target{Kind: "access"}, Target{Kind: "r2"}, Target{Kind: "d1"}, Target{Kind: "workers"})
	}
	var files []File
	var errs []*Error
	add := func(label string, f []File, err error) {
		if err != nil {
			errs = append(errs, &Error{Target: label, Err: err})
			return
		}
		files = append(files, f...)
	}
	for _, t := range targets {
		switch t.Kind {
		case "zone":
			f, err := im.zone(ctx, t.Name)
			add("zone/"+t.Name, f, err)
		case "access":
			for _, a := range im.accounts {
				f, err := im.access(ctx, a)
				add("access "+a.Name, f, err)
			}
		case "tunnel":
			f, err := im.tunnelByName(ctx, t.Name)
			add("tunnel/"+t.Name, f, err)
		case "r2":
			for _, a := range im.accounts {
				f, err := im.r2Buckets(ctx, a)
				add("r2 "+a.Name, f, err)
			}
		case "d1":
			for _, a := range im.accounts {
				f, err := im.d1Databases(ctx, a)
				add("d1 "+a.Name, f, err)
			}
		case "workers":
			for _, a := range im.accounts {
				f, err := im.workers(ctx, a)
				add("workers "+a.Name, f, err)
			}
		}
	}
	if all {
		for _, a := range im.accounts {
			list, err := im.tunnelList(ctx, a.ID)
			if err != nil {
				errs = append(errs, &Error{Target: "tunnels of " + a.Name, Err: err})
				continue
			}
			for _, tun := range list {
				if tun.ConfigSrc != "cloudflare" {
					continue
				}
				f, err := im.tunnel(ctx, a, tun, list)
				add("tunnel/"+tun.Name, f, err)
			}
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, errs, nil
}

// accountLine is the metadata.account line, written only when the token
// sees more than one account.
func (im *Importer) accountLine(name string) string {
	if len(im.accounts) < 2 {
		return ""
	}
	return "  account: " + quote(name) + "\n"
}

func (im *Importer) tunnelList(ctx context.Context, accountID string) ([]resolve.Tunnel, error) {
	if l, ok := im.tunnels[accountID]; ok {
		return l, nil
	}
	l, err := resolve.Tunnels(ctx, im.Client, accountID)
	if err != nil {
		return nil, err
	}
	im.tunnels[accountID] = l
	return l, nil
}

// header is the start of a document: its comments, then apiVersion, kind
// and metadata.name.
func header(left []string, kind, name, account string) string {
	var b strings.Builder
	for _, l := range left {
		b.WriteString("# " + l + "\n")
	}
	b.WriteString("apiVersion: " + manifest.APIVersion + "\nkind: " + kind + "\nmetadata:\n  name: " + quote(name) + "\n" + account)
	return b.String()
}
