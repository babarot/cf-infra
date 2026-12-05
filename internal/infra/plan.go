// Package infra drives plan, apply and validate: it reads manifests,
// resolves names, fetches and plans each target, prints the plan and runs
// it. It is the only package that knows every other.
package infra

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/tunnel"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/zonesetting"
)

// ErrAlreadyReported is returned when the error has been printed already;
// the command exits 1 without printing it again.
var ErrAlreadyReported = errors.New("already reported")

// fetchConcurrency bounds parallel fetches. Reading is the only parallel
// part; apply runs one target at a time (ADR-006).
const fetchConcurrency = 8

// Engine runs commands against one Cloudflare client.
type Engine struct {
	Client  *cf.Client
	Printer *ui.Printer
	// Now returns the current time; tests fix it so durations do not vary.
	Now func() time.Time
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Target is one unit plan and apply work on.
type Target struct {
	Kind string
	Name string

	doc  *manifest.ZoneDoc
	zone resolve.Zone

	tunnelDoc *manifest.TunnelDoc
	// Tunnel is the plan of a Tunnel's ingress.
	Tunnel *tunnel.Plan

	bucketDoc *manifest.R2BucketDoc
	// Bucket is the plan of an R2 bucket.
	Bucket *r2.Plan
	// Warnings are about the target whether it changes or not, such as
	// r2.dev reaching a bucket that Access protects. They do not stop
	// apply.
	Warnings []string

	policy  *manifest.AccessPolicyDoc
	app     *manifest.AccessApplicationDoc
	account resolve.Account
	// Access is the plan of a policy or an application.
	Access *access.Plan
	// Reach lists, for a policy, the applications that use it.
	Reach []Reach
	// deps are the targets that must succeed before this one runs
	// (ADR-006).
	deps []*Target

	DNS *dns.Plan
	// Settings is never nil once the target is planned.
	Settings *zonesetting.Plan
	// Err leaves the target out of the plan.
	Err     error
	elapsed time.Duration
}

// Label is how output names the target.
func (t *Target) Label() string { return t.Kind + " " + t.Name }

// HasChanges reports whether the target is planned and changes something.
func (t *Target) HasChanges() bool {
	return t.Err == nil && (t.DNS.HasChanges() || t.Settings.HasChanges() || t.Access.HasChanges() || t.Tunnel.HasChanges() || t.Bucket.HasChanges())
}

// Reach is an application that uses a policy.
type Reach struct {
	Name string
	// InManifests says an AccessApplication writes it.
	InManifests bool
	// Note says how this plan changes the use, if it does.
	Note string
}

// rank orders kinds for plan and apply: protection before exposure
// (ADR-006). Buckets depend on nothing and nothing depends on them; r2.dev
// exposes a bucket on a path Access cannot protect, so placing them after
// Access would protect nothing. They run after Tunnel ingress and before
// zones.
var rank = map[string]int{manifest.KindAccessPolicy: 0, manifest.KindAccessApplication: 1, manifest.KindTunnel: 2, manifest.KindR2Bucket: 3, manifest.KindZone: 4}

// Counts returns how many things the target creates, updates and deletes.
// A setting that changes is an update.
func (t *Target) Counts() (create, update, del int) {
	if t.Access != nil {
		return t.Access.Counts()
	}
	if t.Tunnel != nil {
		return t.Tunnel.Counts()
	}
	if t.Bucket != nil {
		return t.Bucket.Counts()
	}
	if t.DNS != nil {
		create, update, del = t.DNS.Counts()
	}
	if t.Settings != nil {
		update += len(t.Settings.Changes)
	}
	return
}

// PlanResult is the outcome of planning.
type PlanResult struct {
	Targets []*Target
}

// Changed returns the targets with changes, in apply order.
func (r *PlanResult) Changed() []*Target {
	var out []*Target
	for _, t := range r.Targets {
		if t.HasChanges() {
			out = append(out, t)
		}
	}
	return out
}

// Failed returns the targets left out of the plan.
func (r *PlanResult) Failed() []*Target {
	var out []*Target
	for _, t := range r.Targets {
		if t.Err != nil {
			out = append(out, t)
		}
	}
	return out
}

// Counts sums the changes of every planned target.
func (r *PlanResult) Counts() (create, update, del int) {
	for _, t := range r.Changed() {
		c, u, d := t.Counts()
		create, update, del = create+c, update+u, del+d
	}
	return
}

// Validate reads and checks the manifests without calling the API.
func Validate(p *ui.Printer, paths []string) (*manifest.Set, error) {
	set, err := manifest.Load(paths)
	if err != nil {
		if errs, ok := errors.AsType[manifest.Errors](err); ok {
			for _, e := range errs {
				p.Error(e)
			}
			return nil, ErrAlreadyReported
		}
		return nil, err
	}
	errs, _ := manifest.Validate(set)
	if len(errs) > 0 {
		for _, e := range errs {
			p.Error(e)
		}
		return nil, ErrAlreadyReported
	}
	return set, nil
}

// Plan reads the manifests, fetches what they name and plans every target.
// It prints progress and the plan.
func (e *Engine) Plan(ctx context.Context, paths []string) (*PlanResult, error) {
	p := e.Printer
	p.Progress(fmt.Sprintf("Reading desired state from %s ...", strings.Join(paths, ", ")))
	set, err := Validate(p, paths)
	if err != nil {
		return nil, err
	}
	res := &PlanResult{}
	for _, z := range set.Zones {
		res.Targets = append(res.Targets, &Target{Kind: manifest.KindZone, Name: strings.TrimSuffix(strings.ToLower(z.Metadata.Name), "."), doc: z})
	}
	for _, d := range set.Policies {
		res.Targets = append(res.Targets, &Target{Kind: manifest.KindAccessPolicy, Name: d.Metadata.Name, policy: d})
	}
	for _, d := range set.Applications {
		res.Targets = append(res.Targets, &Target{Kind: manifest.KindAccessApplication, Name: d.Metadata.Name, app: d})
	}
	for _, d := range set.Tunnels {
		res.Targets = append(res.Targets, &Target{Kind: manifest.KindTunnel, Name: d.Metadata.Name, tunnelDoc: d})
	}
	for _, d := range set.Buckets {
		res.Targets = append(res.Targets, &Target{Kind: manifest.KindR2Bucket, Name: bucketName(d.Metadata.Account, d.Metadata), bucketDoc: d})
	}
	sort.SliceStable(res.Targets, func(i, j int) bool {
		a, b := res.Targets[i], res.Targets[j]
		if rank[a.Kind] != rank[b.Kind] {
			return rank[a.Kind] < rank[b.Kind]
		}
		return a.Name < b.Name
	})
	if len(res.Targets) == 0 {
		p.Message("\nNo targets found in the manifests.")
		return res, nil
	}

	p.Progress("Fetching current state from Cloudflare API ...")
	p.Blank()
	start := e.now()

	var zones []resolve.Zone
	if len(set.Zones) > 0 {
		zones, err = resolve.Zones(ctx, e.Client)
		if err != nil {
			if ctx.Err() != nil {
				return nil, context.Canceled
			}
			return nil, fmt.Errorf("zones cannot be listed: %s", describe(err))
		}
	}
	for _, t := range res.Targets {
		if t.Kind != manifest.KindZone {
			continue
		}
		z, err := resolve.FindZone(zones, t.doc.Metadata.Name, t.doc.Metadata.Account)
		if err != nil {
			t.Err = err
			continue
		}
		t.zone = z
	}
	// Two documents can name one zone (one with metadata.account, one
	// without). Each would be planned against the same snapshot and the
	// second batch would not run against what it was planned on.
	byID := map[string][]*Target{}
	for _, t := range res.Targets {
		if t.Kind == manifest.KindZone && t.Err == nil {
			byID[t.zone.ID] = append(byID[t.zone.ID], t)
		}
	}
	for _, ts := range byID {
		if len(ts) < 2 {
			continue
		}
		for _, t := range ts {
			var others []string
			for _, o := range ts {
				if o != t {
					others = append(others, o.doc.Source.String())
				}
			}
			t.Err = fmt.Errorf("this zone is also written at %s; a zone is written by one Zone", strings.Join(others, ", "))
		}
	}

	tunnels := newTunnelCache(e.Client)
	accounts := &accountCache{c: e.Client}
	if err := e.planAccess(ctx, res, tunnels, accounts); err != nil {
		return nil, err
	}
	if err := e.planR2(ctx, res, accounts); err != nil {
		return nil, err
	}
	linkZones(res)
	propagate(res)

	// A bucket's name is known in full only once its account is resolved.
	width := 0
	for _, t := range res.Targets {
		width = max(width, len(t.Label()))
	}
	report := func(t *Target) { p.Progress(fetchRow(t, width)) }

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchConcurrency)
	for _, t := range res.Targets {
		if t.Err != nil || t.Kind != manifest.KindZone {
			report(t)
			continue
		}
		g.Go(func() error {
			began := e.now()
			e.planZone(gctx, t, tunnels)
			t.elapsed = e.now().Sub(began)
			if gctx.Err() == nil {
				report(t)
			}
			return nil
		})
	}
	_ = g.Wait()
	if ctx.Err() != nil {
		return nil, context.Canceled
	}

	failed := res.Failed()
	p.Blank()
	took := e.now().Sub(start).Seconds()
	if len(failed) > 0 {
		p.Message(fmt.Sprintf("%s Fetched %s in %.1fs, %d skipped", ui.Icon(ui.IconError), plural(len(res.Targets), "target"), took, len(failed)))
	} else {
		p.Message(fmt.Sprintf("%s Fetched %s in %.1fs", ui.Icon(ui.IconSuccess), plural(len(res.Targets), "target"), took))
	}
	for _, t := range failed {
		p.ErrorReport(t.Label(), t.Err.Error())
	}
	// A changed target shows its warnings in its block.
	for _, t := range res.Targets {
		if t.Err == nil && !t.HasChanges() {
			for _, w := range t.Warnings {
				p.Warning(t.Label(), w)
			}
		}
	}
	e.printPlan(res)
	return res, nil
}

func (e *Engine) planZone(ctx context.Context, t *Target, tunnels *tunnelCache) {
	t.Settings = &zonesetting.Plan{}
	if len(t.doc.Spec.Settings) > 0 {
		remote, err := zonesetting.Fetch(ctx, e.Client, t.zone.ID)
		if err != nil {
			t.Err = fmt.Errorf("zone settings cannot be read: %s", describe(err))
			return
		}
		t.Settings = zonesetting.Build(t.zone.Plan, t.doc.Spec.Settings, remote)
		if len(t.Settings.Errors) > 0 {
			t.Err = errors.New(strings.Join(t.Settings.Errors, "\n"))
			return
		}
	}
	if !t.doc.HasRecords {
		// spec.records is not written: the zone's records are not managed.
		t.DNS = &dns.Plan{Zone: t.zone.Name}
		return
	}
	desired, err := desiredRecords(ctx, t, tunnels)
	if err != nil {
		t.Err = err
		return
	}
	remote, err := dns.Fetch(ctx, e.Client, t.zone.ID)
	if err != nil {
		t.Err = fmt.Errorf("DNS records cannot be read: %s", describe(err))
		return
	}
	plan := dns.Build(dns.Input{
		Zone:    t.zone.Name,
		Mode:    t.doc.RecordsMode(),
		Ignore:  t.doc.IgnoredRecords(),
		Desired: desired,
		Remote:  remote,
	})
	t.DNS = plan
	if len(plan.Errors) > 0 {
		t.Err = errors.New(strings.Join(plan.Errors, "\n"))
	}
}

// desiredRecords turns the manifest's records into their stored form, with
// Tunnel references resolved.
func desiredRecords(ctx context.Context, t *Target, tunnels *tunnelCache) ([]dns.Desired, error) {
	var out []dns.Desired
	for _, r := range t.doc.Spec.RecordList() {
		name, err := manifest.FQDN(t.zone.Name, r.Name)
		if err != nil {
			return nil, err
		}
		d := dns.Desired{Type: r.Type, Name: name, TTL: r.TTL, Proxied: r.Proxied, Comment: r.Comment, Priority: r.Priority}
		switch {
		case r.Tunnel != nil:
			list, err := tunnels.get(ctx, t.zone.AccountID)
			if err != nil {
				return nil, fmt.Errorf("tunnels cannot be listed: %s", describe(err))
			}
			tun, err := resolve.FindTunnel(list, *r.Tunnel)
			if err != nil {
				return nil, err
			}
			d.Content = manifest.TunnelTarget(tun.ID)
			d.Tunnel = tun.Name
		case r.Content != nil:
			c, err := manifest.Content(r.Type, *r.Content)
			if err != nil {
				return nil, err
			}
			d.Content = c
		}
		out = append(out, d)
	}
	return out, nil
}

// tunnelCache lists each account's Tunnels once, when a manifest first
// refers to one.
type tunnelCache struct {
	c  *cf.Client
	mu sync.Mutex
	m  map[string]*tunnelEntry
}

type tunnelEntry struct {
	once sync.Once
	list []resolve.Tunnel
	err  error
}

func newTunnelCache(c *cf.Client) *tunnelCache {
	return &tunnelCache{c: c, m: map[string]*tunnelEntry{}}
}

func (tc *tunnelCache) get(ctx context.Context, accountID string) ([]resolve.Tunnel, error) {
	tc.mu.Lock()
	e, ok := tc.m[accountID]
	if !ok {
		e = &tunnelEntry{}
		tc.m[accountID] = e
	}
	tc.mu.Unlock()
	e.once.Do(func() { e.list, e.err = resolve.Tunnels(ctx, tc.c, accountID) })
	return e.list, e.err
}

// describe says what an API error was, without the request path, which
// holds IDs.
func describe(err error) string {
	if apiErr, ok := errors.AsType[*cf.Error](err); ok {
		if apiErr.Status == 0 {
			return fmt.Sprintf("no response: %v", apiErr.Cause)
		}
		var msgs []string
		for _, m := range apiErr.Errors {
			msgs = append(msgs, fmt.Sprintf("%s (code %d)", m.Message, m.Code))
		}
		s := fmt.Sprintf("HTTP %d", apiErr.Status)
		if len(msgs) > 0 {
			s += ": " + strings.Join(msgs, "; ")
		}
		if apiErr.Cause != nil {
			s += ": " + apiErr.Cause.Error()
		}
		if apiErr.Status == 403 {
			s += ". The token may lack the permission"
		}
		return s
	}
	if inc, ok := errors.AsType[*cf.IncompleteError](err); ok {
		return "the listing is incomplete: " + inc.Reason
	}
	return err.Error()
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
