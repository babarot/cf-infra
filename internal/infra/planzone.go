package infra

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/dns"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/zonesetting"
)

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
