// Package tunnel plans and applies a Tunnel's ingress, and creates a
// Tunnel a manifest writes that does not exist (ADR-011).
//
// The configuration is replaced as a whole on PUT,
// so an update reads it, replaces only the ingress and sends the rest back.
// A rule keeps the fields cf-infra does not model (originRequest) when a
// remote rule has the same hostname and path. Just before sending, the
// configuration is read again and compared with what plan read.
package tunnel

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"sort"
	"strings"

	"github.com/babarot/cf-infra/internal/cf"
	"github.com/babarot/cf-infra/internal/manifest"
	"github.com/babarot/cf-infra/internal/write"
)

// Rule is an ingress rule as the plan shows it.
type Rule struct {
	Hostname, Path, Service string
}

// Show is how a rule reads: its hostname and path, or "*".
func (r Rule) Show() string {
	s := r.Hostname
	if r.Path != "" {
		s += r.Path
	}
	if s == "" {
		return "*"
	}
	return s
}

// Line is one rule of the new ingress, or a removed one: Op is "=", "+"
// or "-".
type Line struct {
	Op   string
	Rule Rule
}

// Plan is the planned change of one Tunnel's ingress, and its creation
// when it does not exist.
type Plan struct {
	Name string
	// ID is empty when Create is set.
	ID string
	// Create says the Tunnel does not exist and apply creates it, with its
	// ingress held by Cloudflare (config_src: cloudflare), before sending
	// the ingress.
	Create bool
	Lines  []Line
	// Ingress is the ingress to send, in API form.
	Ingress []any
	// Before is the configuration as plan read it.
	Before map[string]any
	Errors []string
	// Notes say what removed rules held that cf-infra does not model and
	// that goes with them.
	Notes []string
}

// HasChanges reports whether the Tunnel is created or its ingress changes.
func (p *Plan) HasChanges() bool {
	if p == nil || len(p.Errors) > 0 {
		return false
	}
	return p.Create || p.IngressChanges()
}

// IngressChanges reports whether the ingress changes.
func (p *Plan) IngressChanges() bool {
	if p == nil || len(p.Errors) > 0 {
		return false
	}
	for _, l := range p.Lines {
		if l.Op != "=" {
			return true
		}
	}
	return false
}

// Counts returns the rules added and removed. A Tunnel created is one
// change, its ingress included.
func (p *Plan) Counts() (create, update, del int) {
	if !p.HasChanges() {
		return
	}
	if p.Create {
		return 1, 0, 0
	}
	for _, l := range p.Lines {
		switch l.Op {
		case "+":
			create++
		case "-":
			del++
		case "~":
			update = 1 // the same rules in a new order
		}
	}
	return
}

// Writes returns how many writes apply sends when each succeeds: the
// creation, then the ingress.
func (p *Plan) Writes() int {
	n := 0
	if p.Create {
		n++
	}
	if p.IngressChanges() {
		n++
	}
	return n
}

// Permissions the token needs.
const (
	ReadPermission  = "Cloudflare Tunnel Read"
	WritePermission = "Cloudflare Tunnel Write"
)

// ConfigSource is where a Tunnel cf-infra creates holds its ingress.
const ConfigSource = "cloudflare"

func tunnelsPath(accountID string) string { return "accounts/" + accountID + "/cfd_tunnel" }

func configPath(accountID, id string) string {
	return "accounts/" + accountID + "/cfd_tunnel/" + id + "/configurations"
}

// Fetch reads a Tunnel's configuration: the "config" object, nil when the
// Tunnel has none yet.
func Fetch(ctx context.Context, c *cf.Client, accountID, id string) (map[string]any, error) {
	raw, err := c.Get(ctx, configPath(accountID, id))
	if err != nil {
		return nil, err
	}
	var r struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("the Tunnel's configuration cannot be read: %w", err)
	}
	return r.Config, nil
}

// Build compares the manifest's ingress with the Tunnel's configuration.
func Build(name, id string, spec manifest.TunnelSpec, config map[string]any) *Plan {
	p := &Plan{Name: name, ID: id, Before: config}
	if spec.Ingress == nil {
		return p
	}
	remote := remoteRules(config)
	used := make([]bool, len(remote))
	for _, w := range *spec.Ingress {
		r := Rule{Hostname: deref(w.Hostname), Path: deref(w.Path), Service: w.Service}
		rule := map[string]any{"service": r.Service}
		if r.Hostname != "" {
			rule["hostname"] = r.Hostname
		}
		if r.Path != "" {
			rule["path"] = r.Path
		}
		op := "+"
		for i, x := range remote {
			if used[i] || x.Hostname != r.Hostname || x.Path != r.Path {
				continue
			}
			// Keep what cf-infra does not model, such as originRequest.
			for k, v := range x.raw {
				if _, ok := rule[k]; !ok && k != "service" {
					rule[k] = v
				}
			}
			if x.Service == r.Service {
				op = "="
			}
			used[i] = true
			break
		}
		p.Ingress = append(p.Ingress, rule)
		p.Lines = append(p.Lines, Line{Op: op, Rule: r})
	}
	// Removed rules, and rules whose service changes (shown as removed
	// and added), follow the new ingress.
	for i, x := range remote {
		replaced := false
		for _, w := range *spec.Ingress {
			replaced = replaced || (used[i] && deref(w.Hostname) == x.Hostname && deref(w.Path) == x.Path && w.Service != x.Service)
		}
		if !used[i] || replaced {
			p.Lines = append(p.Lines, Line{Op: "-", Rule: x.Rule})
		}
		if used[i] {
			continue
		}
		// A removed rule's unmodeled fields are not carried to any rule.
		// Access settings protect the origin, so dropping them is refused.
		var keys []string
		for k := range x.raw {
			if k != "hostname" && k != "path" && k != "service" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if orq, _ := x.raw["originRequest"].(map[string]any); orq["access"] != nil {
			p.Errors = append(p.Errors, fmt.Sprintf("ingress rule %s has originRequest.access, which protects its origin; removing the rule or changing its hostname or path would drop it, so change it in the dashboard first", x.Show()))
		}
		if len(keys) > 0 {
			p.Notes = append(p.Notes, fmt.Sprintf("the removed rule %s holds %s, which no rule keeps", x.Show(), strings.Join(keys, ", ")))
		}
	}
	// The order matters: the same rules in another order are a change.
	if !p.HasChanges() && !sameOrder(remote, *spec.Ingress) {
		for i := range p.Lines {
			p.Lines[i].Op = "~"
		}
	}
	return p
}

type remoteRule struct {
	Rule
	raw map[string]any
}

func remoteRules(config map[string]any) []remoteRule {
	list, _ := config["ingress"].([]any)
	out := make([]remoteRule, 0, len(list))
	for _, x := range list {
		m, _ := x.(map[string]any)
		h, _ := m["hostname"].(string)
		p, _ := m["path"].(string)
		s, _ := m["service"].(string)
		out = append(out, remoteRule{Rule: Rule{Hostname: h, Path: p, Service: s}, raw: m})
	}
	return out
}

func sameOrder(remote []remoteRule, want []manifest.IngressRule) bool {
	if len(remote) != len(want) {
		return false
	}
	for i, w := range want {
		if remote[i].Hostname != deref(w.Hostname) || remote[i].Path != deref(w.Path) {
			return false
		}
	}
	return true
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Apply reads the configuration again, checks that it has not changed
// since plan, and sends it back with the new ingress. The response must
// hold the configuration sent.
func Apply(ctx context.Context, c *cf.Client, accountID string, p *Plan) write.Outcome {
	now, err := Fetch(ctx, c, accountID, p.ID)
	if err != nil {
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("it could not be read again before sending: %w", err)}
	}
	if !reflect.DeepEqual(p.Before, now) {
		return write.Outcome{Result: write.Failed, Err: fmt.Errorf("its configuration changed after plan; nothing was sent; run plan again")}
	}
	config := map[string]any{}
	maps.Copy(config, now)
	config["ingress"] = p.Ingress
	sent, _ := normalize(config).(map[string]any)
	// A PUT replaces the configuration with the same body each time, so a
	// resend is harmless.
	raw, err := c.Write(ctx, http.MethodPut, configPath(accountID, p.ID), map[string]any{"config": config}, cf.Idempotent)
	if err != nil {
		return write.FromError(err)
	}
	var r struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("the response cannot be read: %w", err)}
	}
	for k, v := range sent {
		if !reflect.DeepEqual(v, r.Config[k]) {
			b, _ := json.Marshal(r.Config[k])
			return write.Outcome{Result: write.Mismatched, Mismatches: []string{fmt.Sprintf("%s came back as %s", k, b)}}
		}
	}
	return write.Outcome{Result: write.Succeeded}
}

// Create creates the Tunnel and returns its ID. The API makes its secret
// (no tunnel_secret is sent). The response also holds the connector token
// and the credentials file; they are not decoded, so nothing can show,
// store or log them (ADR-011). Creating is not idempotent: a resend would
// fail as a duplicate (1013) and hide that the first request created it,
// so the client resends only after 429.
func Create(ctx context.Context, c *cf.Client, accountID, name string) (string, write.Outcome) {
	body := map[string]any{"name": name, "config_src": ConfigSource}
	raw, err := c.Write(ctx, http.MethodPost, tunnelsPath(accountID), body, cf.NonIdempotent)
	if err != nil {
		return "", write.FromError(err)
	}
	var r struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		ConfigSrc string `json:"config_src"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", write.Outcome{Result: write.Mismatched, Err: fmt.Errorf("the response cannot be read: %w", err)}
	}
	var m []string
	if r.Name != name {
		m = append(m, fmt.Sprintf("name came back as %q", r.Name))
	}
	if r.ConfigSrc != ConfigSource {
		m = append(m, fmt.Sprintf("config_src came back as %q", r.ConfigSrc))
	}
	if r.ID == "" {
		m = append(m, "the response has no id")
	}
	if len(m) > 0 {
		return "", write.Outcome{Result: write.Mismatched, Mismatches: m}
	}
	return r.ID, write.Outcome{Result: write.Succeeded}
}

func normalize(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}
