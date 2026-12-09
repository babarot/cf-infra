package infra

import (
	"context"
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/tunnel"
)

// planTunnel resolves a Tunnel by name, reads its configuration and plans
// its ingress. Only Tunnels whose ingress Cloudflare holds can be managed
// (ADR-002). A Tunnel that does not exist is created, with its ingress
// held by Cloudflare (ADR-011).
func (e *Engine) planTunnel(ctx context.Context, t *Target, tunnels *tunnelCache) {
	list, err := tunnels.get(ctx, t.account.ID)
	if err != nil {
		t.Err = fmt.Errorf("tunnels cannot be listed: %s", describe(err))
		return
	}
	if !hasTunnel(list, t.Name) {
		// The list holds every Tunnel of the account that is not deleted:
		// Tunnel permissions cover the whole account, so a name missing
		// from it is absent (ADR-011), and the Tunnel is created.
		t.Tunnel = tunnel.Build(t.Name, "", t.tunnelDoc.Spec, nil)
		t.Tunnel.Create = true
		t.Warnings = append(t.Warnings, fmt.Sprintf("tunnel %s answers nothing until cloudflared runs with its connector token; cf-infra does not show the token: get it with `cloudflared tunnel token %s` or from the dashboard", t.Name, t.Name))
		if len(t.Tunnel.Errors) > 0 {
			t.Err = fmt.Errorf("%s", strings.Join(t.Tunnel.Errors, "\n"))
		}
		return
	}
	tun, err := resolve.FindTunnel(list, t.Name)
	if err != nil {
		t.Err = err
		return
	}
	if tun.ConfigSrc != tunnel.ConfigSource {
		t.Err = fmt.Errorf("tunnel %s reads its ingress from a file on the machine that runs cloudflared (config_src: %s); cf-infra manages Tunnels whose ingress Cloudflare holds", t.Name, tun.ConfigSrc)
		return
	}
	config, err := tunnel.Fetch(ctx, e.Client, t.account.ID, tun.ID)
	if err != nil {
		t.Err = fmt.Errorf("the Tunnel's configuration cannot be read: %s", describe(err))
		return
	}
	t.Tunnel = tunnel.Build(t.Name, tun.ID, t.tunnelDoc.Spec, config)
	if len(t.Tunnel.Errors) > 0 {
		t.Err = fmt.Errorf("%s", strings.Join(t.Tunnel.Errors, "\n"))
	}
}

func hasTunnel(list []resolve.Tunnel, name string) bool {
	for _, t := range list {
		if t.Name == name {
			return true
		}
	}
	return false
}

// creating reports whether t is a Tunnel this plan creates.
func creating(t *Target) bool {
	return t.Err == nil && t.Tunnel != nil && t.Tunnel.Create
}
