package cffake

import (
	"net/http"
	"strings"
)

// tunnelConfig is a Tunnel's configuration: nil until it is first
// written.
type tunnelConfig struct {
	config  map[string]any
	version int
}

// AddTunnelWithSource adds a Tunnel whose ingress is held where configSrc
// says ("cloudflare" or "local").
func (f *Fake) AddTunnelWithSource(accountID, name, configSrc string) Tunnel {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := Tunnel{ID: f.id("tunnel"), Name: name, ConfigSrc: configSrc}
	f.tunnels[accountID] = append(f.tunnels[accountID], t)
	return t
}

// SetTunnelConfig stores a Tunnel's configuration as given.
func (f *Fake) SetTunnelConfig(tunnelID string, config map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.tunnelConfig(tunnelID)
	c.config = copyMap(config)
	c.version++
}

// TunnelConfig returns a copy of a Tunnel's configuration.
func (f *Fake) TunnelConfig(tunnelID string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.tunnelConfig(tunnelID); c.config != nil {
		return copyMap(c.config)
	}
	return nil
}

func (f *Fake) tunnelConfig(id string) *tunnelConfig {
	if f.tunnelConfigs == nil {
		f.tunnelConfigs = map[string]*tunnelConfig{}
	}
	c := f.tunnelConfigs[id]
	if c == nil {
		c = &tunnelConfig{}
		f.tunnelConfigs[id] = c
	}
	return c
}

// serveTunnelConfig answers accounts/{id}/cfd_tunnel/{id}/configurations.
func (f *Fake) serveTunnelConfig(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) != 5 || parts[0] != "accounts" || parts[2] != "cfd_tunnel" || parts[4] != "configurations" {
		return false
	}
	found := false
	for _, t := range f.tunnels[parts[1]] {
		found = found || t.ID == parts[3]
	}
	if !found {
		fail(w, http.StatusNotFound, 1003, "tunnel not found")
		return true
	}
	c := f.tunnelConfig(parts[3])
	result := func() map[string]any {
		var config any
		if c.config != nil {
			config = c.config
		}
		return map[string]any{"tunnel_id": parts[3], "version": float64(c.version), "config": config, "source": "cloudflare", "created_at": "2026-12-04T00:00:00Z"}
	}
	switch r.Method {
	case http.MethodGet:
		ok200(w, result())
	case http.MethodPut:
		body, ok := f.readBody(w, r)
		if !ok {
			return true
		}
		config, _ := body["config"].(map[string]any)
		ingress, _ := config["ingress"].([]any)
		// The last rule must match everything.
		if len(ingress) > 0 {
			last, _ := ingress[len(ingress)-1].(map[string]any)
			if last["hostname"] != nil || last["path"] != nil {
				fail(w, http.StatusBadRequest, 1056, "The last ingress rule must match all URLs")
				return true
			}
		}
		if f.hook(w, r) {
			return true
		}
		// The configuration is replaced; what is left out is gone,
		// except warp-routing, which the API keeps.
		next := copyMap(config)
		if _, ok := next["warp-routing"]; !ok && c.config != nil {
			if wr, ok := c.config["warp-routing"]; ok {
				next["warp-routing"] = wr
			}
		}
		c.config = next
		c.version++
		if f.afterHook(w) {
			return true
		}
		ok200(w, result())
	default:
		// There is no PATCH.
		f.unknown = append(f.unknown, r.Method+" "+strings.Join(parts, "/"))
		fail(w, http.StatusMethodNotAllowed, 10405, "Method not allowed")
	}
	return true
}
