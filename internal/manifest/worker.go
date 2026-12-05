package manifest

// KindWorker is a Worker: its existence, routes and custom domains
// (ADR-011). Code, bindings, variables, cron triggers, workers.dev and
// preview URLs belong to the application's tool (wrangler, cf), which must
// not list the routes and custom domains a Worker document declares.
// cf-infra creates Workers, without code, and never deletes them.
const KindWorker = "Worker"

// Worker is a Worker and what cf-infra manages on it.
type Worker struct {
	APIVersion string           `yaml:"apiVersion"`
	Kind       string           `yaml:"kind"`
	Metadata   WorkerMetadata   `yaml:"metadata"`
	Reconcile  *WorkerReconcile `yaml:"reconcile"`
	Spec       WorkerSpec       `yaml:"spec"`
}

// WorkerMetadata names a Worker, and optionally its account.
type WorkerMetadata struct {
	Name string `yaml:"name"`
	// Account is the account's name. It is needed only when the token can
	// see several accounts.
	Account string `yaml:"account"`
}

// WorkerReconcile says, per collection, whether routes and custom domains
// of the Worker that the manifest does not write are deleted
// (authoritative) or left alone (additive, the default).
type WorkerReconcile struct {
	Routes        string `yaml:"routes"`
	CustomDomains string `yaml:"custom_domains"`
}

// WorkerSpec holds the collections cf-infra manages. Each is nil when it
// is not written, and then neither compared nor changed (ADR-001).
type WorkerSpec struct {
	Routes        *[]WorkerRoute        `yaml:"routes"`
	CustomDomains *[]WorkerCustomDomain `yaml:"custom_domains"`
}

// WorkerRoute is a route: a pattern of the zone its hostname is in.
type WorkerRoute struct {
	Pattern string `yaml:"pattern"`
}

// WorkerCustomDomain is a custom domain: a hostname the Worker answers
// for, with the DNS record and certificate the API makes for it.
type WorkerCustomDomain struct {
	Hostname string `yaml:"hostname"`
}

// RoutesMode returns the reconcile mode of routes.
func (w *Worker) RoutesMode() string {
	if w.Reconcile == nil || w.Reconcile.Routes == "" {
		return Additive
	}
	return w.Reconcile.Routes
}

// CustomDomainsMode returns the reconcile mode of custom domains.
func (w *Worker) CustomDomainsMode() string {
	if w.Reconcile == nil || w.Reconcile.CustomDomains == "" {
		return Additive
	}
	return w.Reconcile.CustomDomains
}

// RouteList returns the written routes, or none.
func (s WorkerSpec) RouteList() []WorkerRoute {
	if s.Routes == nil {
		return nil
	}
	return *s.Routes
}

// CustomDomainList returns the written custom domains, or none.
func (s WorkerSpec) CustomDomainList() []WorkerCustomDomain {
	if s.CustomDomains == nil {
		return nil
	}
	return *s.CustomDomains
}

// PatternHost returns the hostname part of a route pattern, wildcards
// kept, and its path.
func PatternHost(pattern string) (host, path string) {
	i := 0
	for i < len(pattern) && pattern[i] != '/' {
		i++
	}
	return pattern[:i], pattern[i:]
}

// WorkerDoc is a Worker with where it was read from.
type WorkerDoc struct {
	Worker
	Source Source
}
