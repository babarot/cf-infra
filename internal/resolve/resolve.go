// Package resolve turns the names manifests write into IDs (ADR-004).
// Domain packages do not call it; infra passes them resolved IDs.
package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
)

// Zone is a zone the token can see.
type Zone struct {
	ID          string
	Name        string
	AccountID   string
	AccountName string
	// Plan is the zone plan's legacy ID ("free" on the Free plan).
	Plan string
}

type zoneJSON struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Account struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"account"`
	Plan struct {
		LegacyID string `json:"legacy_id"`
	} `json:"plan"`
}

// Zones lists every zone the token can see.
func Zones(ctx context.Context, c *cf.Client) ([]Zone, error) {
	items, err := c.List(ctx, "zones", url.Values{})
	if err != nil {
		return nil, err
	}
	out := make([]Zone, 0, len(items))
	for _, raw := range items {
		var j zoneJSON
		if err := json.Unmarshal(raw, &j); err != nil {
			return nil, fmt.Errorf("a zone cannot be read: %w", err)
		}
		out = append(out, Zone{ID: j.ID, Name: j.Name, AccountID: j.Account.ID, AccountName: j.Account.Name, Plan: j.Plan.LegacyID})
	}
	return out, nil
}

// FindZone picks the zone a manifest names. account may be empty. A token
// limited to some zones cannot tell a zone it does not see from one that
// does not exist, and the error says so.
func FindZone(zones []Zone, name, account string) (Zone, error) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	var found []Zone
	for _, z := range zones {
		if z.Name == name && (account == "" || z.AccountName == account) {
			found = append(found, z)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		if account != "" {
			return Zone{}, fmt.Errorf("zone %s does not exist in account %s, or the token cannot see it", name, account)
		}
		return Zone{}, fmt.Errorf("zone %s does not exist, or the token cannot see it", name)
	}
	return Zone{}, fmt.Errorf("zone %s exists in %d accounts; write metadata.account", name, len(found))
}

// Tunnel is a Tunnel of an account.
type Tunnel struct {
	ID   string
	Name string
	// ConfigSrc is "cloudflare" when Cloudflare holds the ingress, and
	// "local" when cloudflared reads it from a file.
	ConfigSrc string
}

// Tunnels lists the Tunnels of an account that are not deleted.
func Tunnels(ctx context.Context, c *cf.Client, accountID string) ([]Tunnel, error) {
	items, err := c.List(ctx, "accounts/"+accountID+"/cfd_tunnel", url.Values{"is_deleted": {"false"}})
	if err != nil {
		return nil, err
	}
	out := make([]Tunnel, 0, len(items))
	for _, raw := range items {
		var t Tunnel
		var j struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			ConfigSrc string `json:"config_src"`
		}
		if err := json.Unmarshal(raw, &j); err != nil {
			return nil, fmt.Errorf("a tunnel cannot be read: %w", err)
		}
		t.ID, t.Name, t.ConfigSrc = j.ID, j.Name, j.ConfigSrc
		out = append(out, t)
	}
	return out, nil
}

// FindTunnel picks the Tunnel a manifest names.
func FindTunnel(tunnels []Tunnel, name string) (Tunnel, error) {
	var found []Tunnel
	for _, t := range tunnels {
		if t.Name == name {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Tunnel{}, fmt.Errorf("tunnel %s does not exist, or the token cannot see it", name)
	}
	return Tunnel{}, fmt.Errorf("%d tunnels are named %s", len(found), name)
}
