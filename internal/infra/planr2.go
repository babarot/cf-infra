package infra

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/r2"
	"github.com/babarot/cf-infra/internal/resolve"
)

// bucketName is how a bucket target is named: its account, jurisdiction
// and name, since one name can exist in several jurisdictions.
func bucketName(account string, m manifest.R2BucketMetadata) string {
	n := m.BucketJurisdiction() + "/" + m.Name
	if account != "" {
		n = account + "/" + n
	}
	return n
}

// planR2 resolves the accounts of the bucket targets, looks each bucket up
// in its jurisdiction and plans it. A bucket that does not exist is planned
// as a creation only when its name is known to be absent from every
// jurisdiction (ADR-011). A bucket that writes custom domains depends on
// the Access applications protecting them (linkZones); nothing depends on
// buckets.
func (e *Engine) planR2(ctx context.Context, res *PlanResult, accounts *accountCache, set *manifest.Set, wr *workerReader) error {
	var targets []*Target
	for _, t := range res.Targets {
		if t.bucketDoc != nil {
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
		a, err := resolve.FindAccount(list, t.bucketDoc.Metadata.Account)
		if err != nil {
			t.Err = err
			continue
		}
		t.account = a
		t.Name = bucketName(a.Name, t.bucketDoc.Metadata)
	}
	// Two documents can name one bucket, one with metadata.account and one
	// without; both would be planned against the same snapshot.
	for i, t := range targets {
		for _, o := range targets[i+1:] {
			tm, om := t.bucketDoc.Metadata, o.bucketDoc.Metadata
			if t.Err == nil && o.Err == nil && t.account.ID == o.account.ID && tm.Name == om.Name && tm.BucketJurisdiction() == om.BucketJurisdiction() {
				msg := fmt.Errorf("%s %s is written by two documents; a bucket is written by one", t.Kind, t.Name)
				t.Err, o.Err = msg, msg
			}
		}
	}

	r := &r2Reader{c: e.Client, lookups: map[string]*lookupEntry{}}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchConcurrency)
	for _, t := range targets {
		if t.Err != nil {
			continue
		}
		g.Go(func() error {
			began := e.now()
			e.planBucket(gctx, res, t, r, set, wr)
			t.elapsed = e.now().Sub(began)
			return nil
		})
	}
	_ = g.Wait()
	if ctx.Err() != nil {
		return context.Canceled
	}

	// One name created in two jurisdictions would be two buckets, which a
	// mistyped jurisdiction must not make (ADR-011).
	creating := map[string][]*Target{}
	for _, t := range targets {
		if t.Err == nil && t.Bucket != nil && t.Bucket.Create {
			key := t.account.ID + "\x00" + t.bucketDoc.Metadata.Name
			creating[key] = append(creating[key], t)
		}
	}
	for _, ts := range creating {
		if len(ts) < 2 {
			continue
		}
		var js []string
		for _, t := range ts {
			js = append(js, t.bucketDoc.Metadata.BucketJurisdiction())
		}
		sort.Strings(js)
		for _, t := range ts {
			t.Err = fmt.Errorf("bucket %s would be created in jurisdictions %s by different documents; cf-infra creates a name in one jurisdiction only. To have the name in a second jurisdiction, create that bucket outside cf-infra and import it",
				t.bucketDoc.Metadata.Name, strings.Join(js, " and "))
		}
	}
	return nil
}

// planBucket reads what a bucket's manifest needs and plans it.
func (e *Engine) planBucket(ctx context.Context, res *PlanResult, t *Target, r *r2Reader, set *manifest.Set, wr *workerReader) {
	m := t.bucketDoc.Metadata
	spec := t.bucketDoc.Spec
	j := m.BucketJurisdiction()
	acc := t.account.ID
	b, err := r.lookup(ctx, acc, j, m.Name)
	if err != nil {
		t.Err = fmt.Errorf("the bucket cannot be read: %s", describeWith(err, r2.ReadPermission))
		return
	}
	in := r2.Input{Name: m.Name, Jurisdiction: j, Spec: spec, Bucket: b, AuthoritativeDomains: t.bucketDoc.CustomDomainsMode() == manifest.Authoritative}
	var managedErr error
	enabled := false
	if b == nil {
		if err := r.establishAbsent(ctx, acc, j, m.Name); err != nil {
			t.Err = err
			return
		}
		in.Remote = r2.Predicted()
	} else {
		if spec.CORS != nil {
			if in.Remote.CORS, err = r2.FetchCORS(ctx, e.Client, acc, j, m.Name); err != nil {
				t.Err = fmt.Errorf("the bucket's CORS configuration cannot be read: %s", describeWith(err, r2.ReadPermission))
				return
			}
		}
		if spec.Lifecycle != nil {
			if in.Remote.Lifecycle, err = r2.FetchLifecycle(ctx, e.Client, acc, j, m.Name); err != nil {
				t.Err = fmt.Errorf("the bucket's lifecycle rules cannot be read: %s", describeWith(err, r2.ReadPermission))
				return
			}
		}
		if spec.CustomDomains != nil {
			if in.Remote.CustomDomains, err = r2.FetchCustomDomains(ctx, e.Client, acc, j, m.Name); err != nil {
				t.Err = fmt.Errorf("the bucket's custom domains cannot be read: %s", describeWith(err, r2.ReadPermission))
				return
			}
		}
		// r2.dev is read whether the manifest writes it or not: the warning
		// about Access needs it.
		enabled, managedErr = r2.FetchManagedDomain(ctx, e.Client, acc, j, m.Name)
		if managedErr == nil {
			in.Remote.ManagedDomain = &enabled
		} else if spec.ManagedDomain != nil {
			t.Err = fmt.Errorf("the bucket's r2.dev setting cannot be read: %s", describeWith(managedErr, r2.ReadPermission))
			return
		}
	}
	has := map[string]bool{}
	for _, d := range in.Remote.CustomDomains {
		has[d.Domain] = true
	}
	in.DomainInfo = map[string]r2.DomainInfo{}
	for _, d := range spec.CustomDomainList() {
		if !has[d.Domain] {
			info := wr.hostInfo(ctx, acc, d.Domain, set)
			in.DomainInfo[d.Domain] = r2.DomainInfo{Zone: r2.Zone{ID: info.Zone.ID, Name: info.Zone.Name}, Err: info.Err, Collision: info.Collision}
			continue
		}
		// A custom domain it has is still an error when a Zone manifest
		// writes a record of the hostname (ADR-011).
		for _, x := range in.Remote.CustomDomains {
			if x.Domain == d.Domain {
				if found := manifestRecords(set, x.ZoneName, d.Domain); len(found) > 0 {
					t.Err = fmt.Errorf("custom domain %s is also written as %s; a hostname is a custom domain or a record, not both", d.Domain, strings.Join(found, " and "))
					return
				}
			}
		}
	}
	t.Bucket = r2.Build(in)
	if len(t.Bucket.Errors) > 0 {
		t.Err = errors.New(strings.Join(t.Bucket.Errors, "\n"))
		return
	}
	if managedErr != nil {
		t.Warnings = append(t.Warnings, fmt.Sprintf("the r2.dev setting cannot be read (%s), so whether r2.dev reaches a bucket that Access protects was not checked", describeWith(managedErr, r2.ReadPermission)))
		return
	}
	after := enabled
	if t.Bucket.ManagedDomain != nil {
		after = *t.Bucket.ManagedDomain
	}
	if after {
		t.Warnings = append(t.Warnings, e.exposure(ctx, res, t, wr)...)
	}
}

// exposure warns when r2.dev reaches a bucket that an Access application
// protects through one of its custom domains: the r2.dev address does not
// pass Access (ADR-011). The custom domains and the applications are taken
// as they will be after apply: the ones the bucket has and the plan
// attaches, and the remote applications with the manifests' domains. What
// cannot be read is reported as not checked, never taken as unprotected.
func (e *Engine) exposure(ctx context.Context, res *PlanResult, t *Target, wr *workerReader) []string {
	p := t.Bucket
	m := t.bucketDoc.Metadata
	current := p.Before.CustomDomains
	if !p.Create && t.bucketDoc.Spec.CustomDomains == nil {
		var err error
		if current, err = r2.FetchCustomDomains(ctx, e.Client, t.account.ID, m.BucketJurisdiction(), m.Name); err != nil {
			return []string{fmt.Sprintf("r2.dev is enabled, and the bucket's custom domains cannot be read (%s), so whether Access protects one of them was not checked", describeWith(err, r2.ReadPermission))}
		}
	}
	detached := map[string]bool{}
	var domains []string
	for _, d := range p.Domains {
		switch d.Op {
		case "-":
			detached[d.Domain] = true
		case "+":
			domains = append(domains, d.Domain)
		}
	}
	for _, d := range current {
		if !detached[d.Domain] {
			domains = append(domains, d.Domain)
		}
	}
	if len(domains) == 0 {
		return nil
	}
	sort.Strings(domains)
	ps, err := protections(ctx, res, t.account.ID, wr)
	if err != nil {
		return []string{fmt.Sprintf("r2.dev is enabled, and the account's Access applications cannot be read (%s), so whether Access protects the bucket's custom domains (%s) was not checked", describe(err), strings.Join(domains, ", "))}
	}
	var out []string
	for _, d := range domains {
		if names := protectedBy(ps, d); len(names) > 0 {
			out = append(out, fmt.Sprintf("r2.dev is enabled, and the custom domain %s is protected by the Access application %s; the r2.dev address reaches the bucket without passing Access", d, strings.Join(names, ", ")))
		}
	}
	return out
}

// r2Reader reads buckets for plan, each name and jurisdiction once.
type r2Reader struct {
	c       *cf.Client
	mu      sync.Mutex
	lookups map[string]*lookupEntry
}

type lookupEntry struct {
	once   sync.Once
	bucket *r2.Bucket
	err    error
}

func (r *r2Reader) lookup(ctx context.Context, accountID, jurisdiction, name string) (*r2.Bucket, error) {
	key := accountID + "\x00" + jurisdiction + "\x00" + name
	r.mu.Lock()
	e, ok := r.lookups[key]
	if !ok {
		e = &lookupEntry{}
		r.lookups[key] = e
	}
	r.mu.Unlock()
	e.once.Do(func() { e.bucket, e.err = r2.Lookup(ctx, r.c, accountID, jurisdiction, name) })
	return e.bucket, e.err
}

// establishAbsent checks that a bucket's name is absent from every
// jurisdiction before it is created, by reading the name in each. A name
// in another jurisdiction is a plan error, not a second bucket. fedramp
// answers Access Denied (10003) on an account that cannot use it; since the
// R2 permissions cover the whole account and cannot be limited to a
// jurisdiction, that answer counts as absent only when the same token read
// default and eu. Anything else that cannot be read leaves the bucket out.
func (r *r2Reader) establishAbsent(ctx context.Context, accountID, jurisdiction, name string) error {
	for _, other := range []string{r2.Default, r2.EU} {
		if other == jurisdiction {
			continue
		}
		b, err := r.lookup(ctx, accountID, other, name)
		if err != nil {
			return fmt.Errorf("bucket %s does not exist in jurisdiction %s, and whether the name exists in %s cannot be read (%s); a bucket is created only when its name is known to be absent from every jurisdiction",
				name, jurisdiction, other, describeWith(err, r2.ReadPermission))
		}
		if b != nil {
			return fmt.Errorf("bucket %s does not exist in jurisdiction %s, but a bucket of that name exists in %s; cf-infra does not create a second bucket of one name. Write jurisdiction: %s to manage that bucket, or create the second one outside cf-infra and import it",
				name, jurisdiction, other, other)
		}
	}
	b, err := r.lookup(ctx, accountID, r2.FedRAMP, name)
	switch {
	case err != nil && r2.AccessDenied(err):
		return nil
	case err != nil:
		return fmt.Errorf("bucket %s does not exist in jurisdiction %s, and whether the name exists in fedramp cannot be read (%s); a bucket is created only when its name is known to be absent from every jurisdiction",
			name, jurisdiction, describe(err))
	case b != nil:
		return fmt.Errorf("bucket %s does not exist in jurisdiction %s, but a bucket of that name exists in fedramp; cf-infra does not create a second bucket of one name", name, jurisdiction)
	}
	return nil
}

// describeWith is describe with the permission a target needs named, such
// as R2's or D1's.
func describeWith(err error, permission string) string {
	s := describe(err)
	if strings.HasSuffix(s, "The token may lack the permission") {
		s += " " + permission
	}
	return s
}

// accountCache lists the accounts once, when a target first needs them.
type accountCache struct {
	c    *cf.Client
	once sync.Once
	list []resolve.Account
	err  error
}

func (a *accountCache) get(ctx context.Context) ([]resolve.Account, error) {
	a.once.Do(func() { a.list, a.err = resolve.Accounts(ctx, a.c) })
	return a.list, a.err
}
