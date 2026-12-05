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
	"github.com/babarot/cf-infra/internal/d1"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/tunnel"
	"github.com/babarot/cf-infra/internal/ui"
	"github.com/babarot/cf-infra/internal/worker"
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

	databaseDoc *manifest.D1DatabaseDoc
	// Database is the plan of a D1 database.
	Database *d1.Plan

	workerDoc *manifest.WorkerDoc
	// Worker is the plan of a Worker.
	Worker *worker.Plan
	// workerState is the Worker as plan read it; nil for one it creates.
	workerState *worker.Worker
	// workerHostsRead says the Worker's routes and the account's custom
	// domains were read.
	workerHostsRead bool
	// accessRecheck, for an application that starts protecting a hostname,
	// reads again whether a Worker exposed on workers.dev or preview URLs
	// answers for it; apply runs it just before sending.
	accessRecheck func(context.Context) error
	// workerAccessCheck, for a Worker exposed on workers.dev or preview
	// URLs that this plan adds routes or custom domains to, reads the
	// Access applications again; apply runs it just before writing.
	workerAccessCheck func(context.Context) error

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
	// pending lists, for a zone, the CNAMEs whose content names a Tunnel
	// this apply creates; apply puts in the Tunnel's ID before sending.
	pending []pendingRecord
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
	return t.Err == nil && (t.DNS.HasChanges() || t.Settings.HasChanges() || t.Access.HasChanges() || t.Tunnel.HasChanges() || t.Bucket.HasChanges() || t.Database.HasChanges() || t.Worker.HasChanges())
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
// (ADR-006). A Worker's routes and custom domains expose hostnames, so a
// Worker runs after the Access applications it depends on, like Tunnel
// ingress. A bucket's custom domains expose hostnames too, so a bucket
// that writes them depends on the applications protecting them (r2.dev
// cannot be protected by Access, and is only warned about). Databases
// depend on nothing. Nothing depends on buckets or databases. They run
// after Workers and before zones, buckets first.
var rank = map[string]int{
	manifest.KindAccessPolicy: 0, manifest.KindAccessApplication: 1, manifest.KindTunnel: 2,
	manifest.KindWorker: 3, manifest.KindR2Bucket: 4, manifest.KindD1Database: 5, manifest.KindZone: 6,
}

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
	if t.Database != nil {
		return t.Database.Counts()
	}
	if t.Worker != nil {
		return t.Worker.Counts()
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
	for _, d := range set.Databases {
		res.Targets = append(res.Targets, &Target{Kind: manifest.KindD1Database, Name: databaseName(d.Metadata.Account, d.Metadata.Name), databaseDoc: d})
	}
	for _, d := range set.Workers {
		res.Targets = append(res.Targets, &Target{Kind: manifest.KindWorker, Name: workerName(d.Metadata.Account, d.Metadata.Name), workerDoc: d})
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
	wr := newWorkerReader(e.Client)
	if err := e.planWorkers(ctx, res, set, accounts, wr); err != nil {
		return nil, err
	}
	if len(set.Workers) > 0 || len(set.Applications) > 0 {
		e.checkWorkersDev(ctx, res, wr)
	}
	if err := e.planR2(ctx, res, accounts, set, wr); err != nil {
		return nil, err
	}
	if err := e.planD1(ctx, res, accounts); err != nil {
		return nil, err
	}
	linkZones(res)
	propagate(res)

	// The name of a bucket or a database is known in full only once its
	// account is resolved.
	width := 0
	for _, t := range res.Targets {
		width = max(width, len(t.Label()))
	}
	report := func(t *Target) { p.Progress(fetchRow(t, width)) }

	created := createdTunnels(res)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchConcurrency)
	for _, t := range res.Targets {
		if t.Err != nil || t.Kind != manifest.KindZone {
			report(t)
			continue
		}
		g.Go(func() error {
			began := e.now()
			e.planZone(gctx, t, tunnels, created)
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
		p.ErrorReport(t.Label(), describe(t.Err))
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

func (e *Engine) planZone(ctx context.Context, t *Target, tunnels *tunnelCache, created map[string]map[string]bool) {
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
	desired, err := desiredRecords(ctx, t, tunnels, created)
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
func desiredRecords(ctx context.Context, t *Target, tunnels *tunnelCache, created map[string]map[string]bool) ([]dns.Desired, error) {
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
			if !hasTunnel(list, *r.Tunnel) && created[t.zone.AccountID][*r.Tunnel] {
				// The Tunnel is created by this apply: its ID is not known
				// yet, so the content says which Tunnel it is, and apply
				// puts in the ID before sending (see applyZone).
				d.Content = manifest.PendingTunnel(*r.Tunnel)
				d.Tunnel = *r.Tunnel
				t.pending = append(t.pending, pendingRecord{Name: name, Tunnel: *r.Tunnel})
				break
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

// pendingRecord is a CNAME that names a Tunnel the same apply creates.
type pendingRecord struct {
	Name   string // the record's FQDN
	Tunnel string
}

// createdTunnels maps each account's ID to the names of the Tunnels this
// plan creates.
func createdTunnels(res *PlanResult) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, t := range res.Targets {
		if !creating(t) {
			continue
		}
		if out[t.account.ID] == nil {
			out[t.account.ID] = map[string]bool{}
		}
		out[t.account.ID][t.Name] = true
	}
	return out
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

// describe says what an error was, without the request path, which holds
// IDs (cf.Describe).
func describe(err error) string { return cf.Describe(err) }

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
