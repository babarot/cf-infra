package infra

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/babarot/cf-infra/internal/access"
	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/worker"
)

// workerReader reads, for plan, each Worker, each zone's routes and DNS
// records, and each account's zones, custom domains and Access
// applications once.
type workerReader struct {
	c     *cf.Client
	mu    sync.Mutex
	cache map[string]*readEntry
}

type readEntry struct {
	once sync.Once
	v    any
	err  error
}

func newWorkerReader(c *cf.Client) *workerReader {
	return &workerReader{c: c, cache: map[string]*readEntry{}}
}

func (wr *workerReader) get(key string, read func() (any, error)) (any, error) {
	wr.mu.Lock()
	e, ok := wr.cache[key]
	if !ok {
		e = &readEntry{}
		wr.cache[key] = e
	}
	wr.mu.Unlock()
	e.once.Do(func() { e.v, e.err = read() })
	return e.v, e.err
}

func (wr *workerReader) lookup(ctx context.Context, accountID, name string) (*worker.Worker, error) {
	v, err := wr.get("worker\x00"+accountID+"\x00"+name, func() (any, error) { return worker.Lookup(ctx, wr.c, accountID, name) })
	w, _ := v.(*worker.Worker)
	return w, err
}

func (wr *workerReader) domains(ctx context.Context, accountID string) ([]worker.Domain, error) {
	v, err := wr.get("domains\x00"+accountID, func() (any, error) { return worker.Domains(ctx, wr.c, accountID) })
	d, _ := v.([]worker.Domain)
	return d, err
}

func (wr *workerReader) zoneRoutes(ctx context.Context, zoneID string) ([]worker.Route, error) {
	v, err := wr.get("routes\x00"+zoneID, func() (any, error) { return worker.ZoneRoutes(ctx, wr.c, zoneID) })
	r, _ := v.([]worker.Route)
	return r, err
}

func (wr *workerReader) records(ctx context.Context, zoneID string) ([]dns.Record, error) {
	v, err := wr.get("records\x00"+zoneID, func() (any, error) { return dns.Fetch(ctx, wr.c, zoneID) })
	r, _ := v.([]dns.Record)
	return r, err
}

func (wr *workerReader) applications(ctx context.Context, accountID string) ([]access.Object, error) {
	v, err := wr.get("apps\x00"+accountID, func() (any, error) { return access.FetchApplications(ctx, wr.c, accountID) })
	a, _ := v.([]access.Object)
	return a, err
}

func (wr *workerReader) zones(ctx context.Context) ([]resolve.Zone, error) {
	v, err := wr.get("zones", func() (any, error) { return resolve.Zones(ctx, wr.c) })
	z, _ := v.([]resolve.Zone)
	return z, err
}

// zoneOf finds the zone of the account a hostname, perhaps a wildcard, is
// in: the longest zone name it ends with.
func (wr *workerReader) zoneOf(ctx context.Context, accountID, host string) (worker.Zone, bool) {
	zones, err := wr.zones(ctx)
	if err != nil {
		return worker.Zone{}, false
	}
	host = strings.TrimPrefix(strings.TrimPrefix(host, "*"), ".")
	var best resolve.Zone
	for _, z := range zones {
		if z.AccountID == accountID && (host == z.Name || strings.HasSuffix(host, "."+z.Name)) && len(z.Name) > len(best.Name) {
			best = z
		}
	}
	return worker.Zone{ID: best.ID, Name: best.Name}, best.ID != ""
}

// zonesFor returns the zones of the account a hostname's routes can be
// in: the zone holding it, and for a wildcard every zone under it too,
// since *.example.com covers the hostnames of sub.example.com.
func (wr *workerReader) zonesFor(ctx context.Context, accountID, host string) ([]worker.Zone, error) {
	zones, err := wr.zones(ctx)
	if err != nil {
		return nil, err
	}
	var out []worker.Zone
	if z, ok := wr.zoneOf(ctx, accountID, host); ok {
		out = append(out, z)
	}
	if base, ok := strings.CutPrefix(host, "*"); ok {
		base = strings.TrimPrefix(base, ".")
		for _, z := range zones {
			if z.AccountID == accountID && strings.HasSuffix(z.Name, "."+base) && !slices.ContainsFunc(out, func(x worker.Zone) bool { return x.ID == z.ID }) {
				out = append(out, worker.Zone{ID: z.ID, Name: z.Name})
			}
		}
	}
	return out, nil
}

// routeInfo finds the zone of a pattern the Worker does not have, and the
// route of that pattern if another Worker has it.
func (wr *workerReader) routeInfo(ctx context.Context, accountID, pattern string) worker.RouteInfo {
	host, _ := manifest.PatternHost(pattern)
	if _, err := wr.zones(ctx); err != nil {
		return worker.RouteInfo{Err: fmt.Sprintf("zones cannot be listed, so the zone of route %s is not known: %s", pattern, describe(err))}
	}
	z, ok := wr.zoneOf(ctx, accountID, host)
	if !ok {
		return worker.RouteInfo{Err: fmt.Sprintf("no zone of the account that the token can see holds the hostname of route %s", pattern)}
	}
	routes, err := wr.zoneRoutes(ctx, z.ID)
	if err != nil {
		return worker.RouteInfo{Err: fmt.Sprintf("the routes of zone %s cannot be read: %s", z.Name, describeWith(err, worker.RoutesReadPermission))}
	}
	info := worker.RouteInfo{Zone: z}
	for _, r := range routes {
		if r.Pattern == pattern {
			info.Taken, info.Owner = true, r.Script
		}
	}
	return info
}

// hostInfo finds the zone of a hostname a Worker or a bucket would attach
// as a custom domain, and the records it would collide with: an A, AAAA or CNAME, read-only ones
// included, since one of those belongs to another custom domain (of a
// bucket, which the Workers list does not show), and the API attaches
// next to an AAAA without refusing (as measured). A Zone manifest that
// writes such a record is a collision too.
func (wr *workerReader) hostInfo(ctx context.Context, accountID, hostname string, set *manifest.Set) worker.HostInfo {
	if _, err := wr.zones(ctx); err != nil {
		return worker.HostInfo{Err: fmt.Sprintf("zones cannot be listed, so the zone of custom domain %s is not known: %s", hostname, describe(err))}
	}
	z, ok := wr.zoneOf(ctx, accountID, hostname)
	if !ok {
		return worker.HostInfo{Err: fmt.Sprintf("no zone of the account that the token can see holds custom domain %s", hostname)}
	}
	info := worker.HostInfo{Zone: worker.Zone{ID: z.ID, Name: z.Name}}
	records, err := wr.records(ctx, z.ID)
	if err != nil {
		return worker.HostInfo{Err: fmt.Sprintf("the DNS records of zone %s cannot be read, so whether custom domain %s collides with one is not known: %s", z.Name, hostname, describe(err))}
	}
	var found []string
	for _, r := range records {
		if r.Name != hostname || !collides(r.Type) {
			continue
		}
		switch {
		case r.R2Bucket != "":
			found = append(found, "the custom domain of R2 bucket "+r2BucketOfRecord(r.R2Bucket))
		case r.ReadOnly:
			found = append(found, "a read-only "+r.Type+" record (made for another custom domain)")
		default:
			found = append(found, article(r.Type)+" "+r.Type+" record")
		}
	}
	found = append(found, manifestRecords(set, z.Name, hostname)...)
	info.Collision = strings.Join(slices.Compact(found), " and ")
	return info
}

// manifestRecords describes the A, AAAA and CNAME records of a hostname
// that a Zone manifest writes.
func manifestRecords(set *manifest.Set, zone, hostname string) []string {
	var found []string
	for _, zd := range set.Zones {
		if strings.TrimSuffix(strings.ToLower(zd.Metadata.Name), ".") != zone {
			continue
		}
		for _, r := range zd.Spec.RecordList() {
			if n, err := manifest.FQDN(zone, r.Name); err == nil && n == hostname && collides(r.Type) {
				found = append(found, article(r.Type)+" "+r.Type+" record written at "+zd.Source.String())
			}
		}
	}
	return found
}

// r2BucketOfRecord names the bucket a record's meta.r2_bucket points to:
// the name, prefixed with "<jurisdiction>_" outside the default
// jurisdiction, as measured ("eu_images"). A bucket name has no "_".
func r2BucketOfRecord(meta string) string {
	if j, name, ok := strings.Cut(meta, "_"); ok {
		return name + " in jurisdiction " + j
	}
	return meta
}

func article(recordType string) string {
	if recordType == "CNAME" {
		return "a"
	}
	return "an"
}

func collides(recordType string) bool {
	return recordType == "A" || recordType == "AAAA" || recordType == "CNAME"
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
