package manifest

// Access kinds (ADR-002). Policies and applications are named by
// metadata.name; the API does not keep names unique, so plan fails a name
// that two remote objects share.
const (
	KindAccessPolicy      = "AccessPolicy"
	KindAccessApplication = "AccessApplication"
)

// AccessMetadata names an Access object and, optionally, its account.
type AccessMetadata struct {
	Name string `yaml:"name"`
	// Account is the account's name. It is needed only when the token can
	// see several accounts.
	Account string `yaml:"account"`
}

// AccessPolicy is a reusable Access policy.
type AccessPolicy struct {
	APIVersion string           `yaml:"apiVersion"`
	Kind       string           `yaml:"kind"`
	Metadata   AccessMetadata   `yaml:"metadata"`
	Spec       AccessPolicySpec `yaml:"spec"`
}

// AccessPolicySpec holds the fields cf-infra manages. A field that is not
// written keeps the value Cloudflare holds.
type AccessPolicySpec struct {
	Decision        *string `yaml:"decision"`
	SessionDuration *string `yaml:"session_duration"`
	// Include, Exclude and Require are each declared as a whole when
	// written. Their order does not matter to Cloudflare.
	Include *[]AccessRule `yaml:"include"`
	Exclude *[]AccessRule `yaml:"exclude"`
	Require *[]AccessRule `yaml:"require"`
}

// AccessRule is one rule of a policy. Exactly one field is written.
type AccessRule struct {
	Email       *string `yaml:"email"`
	EmailDomain *string `yaml:"email_domain"`
	Everyone    *bool   `yaml:"everyone"`
	// ServiceToken names a service token; plan resolves it to its ID.
	ServiceToken *string `yaml:"service_token"`
}

// AccessApplication is a self-hosted Access application.
type AccessApplication struct {
	APIVersion string                `yaml:"apiVersion"`
	Kind       string                `yaml:"kind"`
	Metadata   AccessMetadata        `yaml:"metadata"`
	Spec       AccessApplicationSpec `yaml:"spec"`
}

// AccessApplicationSpec holds the fields cf-infra manages.
type AccessApplicationSpec struct {
	Domain *string `yaml:"domain"`
	// Policies names reusable policies in the order Cloudflare evaluates
	// them, declared as a whole when written.
	Policies               *[]string `yaml:"policies"`
	SessionDuration        *string   `yaml:"session_duration"`
	AppLauncherVisible     *bool     `yaml:"app_launcher_visible"`
	AutoRedirectToIdentity *bool     `yaml:"auto_redirect_to_identity"`
}

// AccessPolicyDoc is an AccessPolicy with where it was read from.
type AccessPolicyDoc struct {
	AccessPolicy
	Source Source
}

// AccessApplicationDoc is an AccessApplication with where it was read from.
type AccessApplicationDoc struct {
	AccessApplication
	Source Source
}

// Decisions a policy can have.
var Decisions = []string{"allow", "deny", "non_identity", "bypass"}

// KindTunnel is a Tunnel and its ingress (ADR-002). Tunnels are named by
// metadata.name; cf-infra creates one that does not exist, never deletes
// one (ADR-011).
const KindTunnel = "Tunnel"

// Tunnel is a Tunnel whose configuration Cloudflare holds (config_src:
// cloudflare), and its ingress.
type Tunnel struct {
	APIVersion string         `yaml:"apiVersion"`
	Kind       string         `yaml:"kind"`
	Metadata   AccessMetadata `yaml:"metadata"`
	Spec       TunnelSpec     `yaml:"spec"`
}

// TunnelSpec holds the fields cf-infra manages. Ingress is declared as a
// whole, in order: the first rule that matches is used, and the last rule
// matches everything.
type TunnelSpec struct {
	Ingress *[]IngressRule `yaml:"ingress"`
}

// IngressRule is one ingress rule. The last rule has neither hostname nor
// path.
type IngressRule struct {
	Hostname *string `yaml:"hostname"`
	Path     *string `yaml:"path"`
	Service  string  `yaml:"service"`
}

// TunnelDoc is a Tunnel with where it was read from.
type TunnelDoc struct {
	Tunnel
	Source Source
}
