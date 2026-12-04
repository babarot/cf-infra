package importer

import (
	"context"
	"fmt"
	"strings"

	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/resolve"
	"github.com/babarot/cf-infra/internal/tunnel"
)

func (im *Importer) tunnelByName(ctx context.Context, name string) ([]File, error) {
	var files []File
	found := false
	for _, a := range im.accounts {
		list, err := im.tunnelList(ctx, a.ID)
		if err != nil {
			return nil, fmt.Errorf("tunnels cannot be listed: %w", err)
		}
		for _, t := range list {
			if t.Name != name {
				continue
			}
			found = true
			if t.ConfigSrc != "cloudflare" {
				return nil, fmt.Errorf("tunnel %s reads its ingress from a file on the machine that runs cloudflared (config_src: %s); cf-infra manages Tunnels whose ingress Cloudflare holds", name, t.ConfigSrc)
			}
			f, err := im.tunnel(ctx, a, t, list)
			if err != nil {
				return nil, err
			}
			files = append(files, f...)
		}
	}
	if !found {
		return nil, fmt.Errorf("tunnel %s does not exist, or the token cannot see it", name)
	}
	return files, nil
}

// tunnel writes one Tunnel's ingress: hostname, path and service of each
// rule. The fields it does not model stay with the rule on the next apply.
func (im *Importer) tunnel(ctx context.Context, a resolve.Account, t resolve.Tunnel, list []resolve.Tunnel) ([]File, error) {
	n := 0
	for _, x := range list {
		if x.Name == t.Name {
			n++
		}
	}
	if n > 1 {
		return nil, fmt.Errorf("%d tunnels are named %s; cf-infra names Tunnels uniquely", n, t.Name)
	}
	config, err := tunnel.Fetch(ctx, im.Client, a.ID, t.ID)
	if err != nil {
		return nil, fmt.Errorf("the Tunnel's configuration cannot be read: %w", err)
	}
	account := im.accountLine(a.Name)
	rules, _ := config["ingress"].([]any)
	var left []string
	var b strings.Builder
	if len(rules) == 0 {
		left = append(left, "the Tunnel has no ingress yet, so none is written")
		b.WriteString(header(left, manifest.KindTunnel, t.Name, account) + "spec: {}\n")
	} else {
		b.WriteString(header(nil, manifest.KindTunnel, t.Name, account) + "spec:\n  ingress:\n")
		for _, x := range rules {
			m, _ := x.(map[string]any)
			var fields []string
			for _, k := range []string{"hostname", "path", "service"} {
				if s, ok := m[k].(string); ok && s != "" {
					fields = append(fields, k+": "+quote(s))
				}
			}
			b.WriteString("    - { " + strings.Join(fields, ", ") + " }\n")
		}
	}
	return []File{{
		Path:    "tunnels/" + fileName(t.Name, account, a.Name) + ".yaml",
		Body:    []byte(b.String()),
		Summary: fmt.Sprintf("%d ingress rules", len(rules)),
		Left:    left,
	}}, nil
}
