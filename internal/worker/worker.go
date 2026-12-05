// Package worker plans and applies Workers: their existence, routes and
// custom domains (ADR-011).
//
// A Worker is created by name only, without code, through the Workers API;
// the application's tool deploys the code onto it. A Worker that has never
// been deployed accepts neither a route nor a custom domain, so those of a
// new Worker wait for the plan after its first deploy. Routes are owned
// per pattern and custom domains per hostname: the ones a manifest writes
// are created, and the others are left alone unless the collection is
// authoritative. A route or custom domain of another Worker is never
// moved. Just before writing, what plan read is read again, and nothing is
// sent if it changed (ADR-005). Workers are never deleted.
//
// plan reads with Workers Scripts Read, Workers Routes Read, Zone Read and
// DNS Read (the records of a hostname a custom domain is attached to);
// apply writes with Workers Scripts Write and Workers Routes Write, and
// reads those records again.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"github.com/babarot/cf-infra/internal/cf"
)

// Error codes of the Workers API, as measured.
const (
	// codeNotFound: no Worker of the name read through the Workers API.
	codeNotFound = 10007
	// codeRouteNoWorker: a route for a Worker that does not exist or was
	// never deployed.
	codeRouteNoWorker = 10019
	// codeRouteExists: a route of the pattern exists, for any Worker.
	codeRouteExists = 10020
	// codeDomainInUse: the hostname is another Worker's custom domain.
	codeDomainInUse = 100116
	// codeDomainRecords: the hostname has a DNS record the attach would
	// collide with (A or CNAME, as measured).
	codeDomainRecords = 100117
	// codeDomainNoDeployment: the Worker was never deployed.
	codeDomainNoDeployment = 100124
)

// Permissions are the token permissions Workers need, for error messages.
const (
	ReadPermission        = "Workers Scripts Read"
	RoutesReadPermission  = "Workers Routes Read"
	WritePermission       = "Workers Scripts Write"
	RoutesWritePermission = "Workers Routes Write"
)

func workersPath(accountID string) string { return "accounts/" + accountID + "/workers/workers" }

func workerPath(accountID, name string) string {
	return workersPath(accountID) + "/" + url.PathEscape(name)
}

func scriptsPath(accountID string) string { return "accounts/" + accountID + "/workers/scripts" }

func scriptRoutesPath(accountID, name string) string {
	return scriptsPath(accountID) + "/" + url.PathEscape(name) + "/routes"
}

func zoneRoutesPath(zoneID string) string { return "zones/" + zoneID + "/workers/routes" }

func domainsPath(accountID string) string { return "accounts/" + accountID + "/workers/domains" }

// Worker is a Worker as the Workers API reads it.
type Worker struct {
	Name string
	// Deployed is false for a Worker that has never been deployed
	// (deployed_on is null). DeployedRead is false when the read has no
	// deployed_on, so that a missing field is never taken as either.
	Deployed     bool
	DeployedRead bool
	// WorkersDev and Previews are the workers.dev and preview settings;
	// nil when the read does not hold them.
	WorkersDev *bool
	Previews   *bool
}

// Exposed reports whether workers.dev or preview URLs reach the Worker,
// and false for ok when either cannot be read.
func (w *Worker) Exposed() (exposed, ok bool) {
	if w.WorkersDev == nil || w.Previews == nil {
		return false, false
	}
	return *w.WorkersDev || *w.Previews, true
}

func parseWorker(raw json.RawMessage) (*Worker, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("the Worker cannot be read: %w", err)
	}
	w := &Worker{}
	if err := json.Unmarshal(m["name"], &w.Name); err != nil || w.Name == "" {
		return nil, fmt.Errorf("the Worker cannot be read: it has no name")
	}
	if d, ok := m["deployed_on"]; ok {
		var s *string
		if err := json.Unmarshal(d, &s); err == nil {
			w.DeployedRead = true
			w.Deployed = s != nil && *s != ""
		}
	}
	if s, ok := m["subdomain"]; ok {
		var sub struct {
			Enabled         *bool `json:"enabled"`
			PreviewsEnabled *bool `json:"previews_enabled"`
		}
		if err := json.Unmarshal(s, &sub); err == nil {
			w.WorkersDev, w.Previews = sub.Enabled, sub.PreviewsEnabled
		}
	}
	return w, nil
}

// Lookup reads a Worker by name through the Workers API, which reads
// Workers deployed by any tool. It returns nil without an error when the
// API says no Worker has the name.
func Lookup(ctx context.Context, c *cf.Client, accountID, name string) (*Worker, error) {
	raw, err := c.Get(ctx, workerPath(accountID, name))
	if err != nil {
		if hasCode(err, codeNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return parseWorker(raw)
}

// List returns the names of an account's Workers.
func List(ctx context.Context, c *cf.Client, accountID string) ([]string, error) {
	raw, err := c.Get(ctx, scriptsPath(accountID))
	if err != nil {
		return nil, err
	}
	var items []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("the Workers cannot be read: %w", err)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it.ID == "" {
			return nil, fmt.Errorf("a Worker of the list has no name")
		}
		out = append(out, it.ID)
	}
	return out, nil
}

// Route is a route. The per-Worker list holds the routes of every zone,
// but not their zone.
type Route struct {
	ID      string `json:"id"`
	Pattern string `json:"pattern"`
	Script  string `json:"script"`
}

func parseRoutes(raw json.RawMessage) ([]Route, error) {
	var out []Route
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the routes cannot be read: %w", err)
	}
	for _, r := range out {
		if r.ID == "" || r.Pattern == "" {
			return nil, fmt.Errorf("a route has no ID or pattern")
		}
	}
	return out, nil
}

// ScriptRoutes returns a Worker's routes in every zone, including zones
// the token cannot see (measured with a token limited to one zone).
func ScriptRoutes(ctx context.Context, c *cf.Client, accountID, name string) ([]Route, error) {
	raw, err := c.Get(ctx, scriptRoutesPath(accountID, name))
	if err != nil {
		return nil, err
	}
	return parseRoutes(raw)
}

// ZoneRoutes returns a zone's routes, of every Worker.
func ZoneRoutes(ctx context.Context, c *cf.Client, zoneID string) ([]Route, error) {
	raw, err := c.Get(ctx, zoneRoutesPath(zoneID))
	if err != nil {
		return nil, err
	}
	return parseRoutes(raw)
}

// Domain is a Worker's custom domain.
type Domain struct {
	ID          string `json:"id"`
	Hostname    string `json:"hostname"`
	Service     string `json:"service"`
	ZoneID      string `json:"zone_id"`
	Environment string `json:"environment"`
}

// Domains returns every custom domain of an account's Workers.
func Domains(ctx context.Context, c *cf.Client, accountID string) ([]Domain, error) {
	raw, err := c.Get(ctx, domainsPath(accountID))
	if err != nil {
		return nil, err
	}
	var out []Domain
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the custom domains cannot be read: %w", err)
	}
	for _, d := range out {
		if d.ID == "" || d.Hostname == "" {
			return nil, fmt.Errorf("a custom domain has no ID or hostname")
		}
	}
	return out, nil
}

func hasCode(err error, code int) bool {
	e, ok := errors.AsType[*cf.Error](err)
	return ok && e.HasCode(code)
}
