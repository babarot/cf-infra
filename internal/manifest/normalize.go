package manifest

import (
	"fmt"
	"net/netip"
	"path"
	"strings"
)

// The rules below follow how the API stores values, measured before cf-infra
// was designed: names are lowercase fully
// qualified names without a trailing dot, hostnames in content likewise,
// IPv6 addresses compressed, and TXT content stored as sent. validate, plan
// and import share them.

// ApexName is how a manifest writes the zone apex.
const ApexName = "@"

// FQDN returns the stored form of a record name written in a manifest of
// zone. name may be "@", relative to the zone, or fully qualified.
func FQDN(zone, name string) (string, error) {
	zone = strings.TrimSuffix(strings.ToLower(zone), ".")
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return "", fmt.Errorf("name is empty")
	}
	if n == ApexName {
		return zone, nil
	}
	n = strings.TrimSuffix(n, ".")
	if n == zone || strings.HasSuffix(n, "."+zone) {
		return n, nil
	}
	return n + "." + zone, nil
}

// RelativeName returns how a manifest writes the stored name fqdn of zone:
// "@" for the apex, the part before the zone otherwise, and fqdn itself
// when it is not in the zone.
func RelativeName(zone, fqdn string) string {
	zone = strings.ToLower(zone)
	if fqdn == zone {
		return ApexName
	}
	if rel, ok := strings.CutSuffix(fqdn, "."+zone); ok {
		return rel
	}
	return fqdn
}

// Record types the first version supports.
var supportedTypes = map[string]bool{
	"A": true, "AAAA": true, "CNAME": true, "TXT": true, "MX": true, "NS": true,
}

// SupportedType reports whether cf-infra can manage records of type t.
func SupportedType(t string) bool { return supportedTypes[t] }

// authoritativeTypes are the types authoritative deletes when the manifest
// does not write them. The set is fixed at the types cf-infra wrote when
// the format went to v1beta1, and does not grow when cf-infra learns to
// write more: otherwise a new binary would delete records the same
// manifest used to leave alone. A later type joins only where a
// manifest asks for it.
var authoritativeTypes = map[string]bool{
	"A": true, "AAAA": true, "CNAME": true, "TXT": true, "MX": true, "NS": true,
}

// DeletedByAuthoritative reports whether authoritative deletes the records
// of type t that the manifest does not write.
func DeletedByAuthoritative(t string) bool { return authoritativeTypes[t] }

// hostnameTypes are the types whose content is a hostname.
var hostnameTypes = map[string]bool{"CNAME": true, "MX": true, "NS": true}

// Content returns the stored form of content for a record of type t.
func Content(t, content string) (string, error) {
	switch {
	case t == "A":
		a, err := netip.ParseAddr(strings.TrimSpace(content))
		if err != nil || !a.Is4() {
			return "", fmt.Errorf("%q is not an IPv4 address", content)
		}
		return a.String(), nil
	case t == "AAAA":
		a, err := netip.ParseAddr(strings.TrimSpace(content))
		if err != nil || !a.Is6() || a.Is4In6() {
			return "", fmt.Errorf("%q is not an IPv6 address", content)
		}
		return a.String(), nil
	case hostnameTypes[t]:
		h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(content)), ".")
		if h == "" || strings.ContainsAny(h, " \t/:") {
			return "", fmt.Errorf("%q is not a hostname", content)
		}
		return h, nil
	case t == "TXT":
		if content == "" {
			return "", fmt.Errorf("TXT content is empty")
		}
		return content, nil
	}
	return content, nil
}

// TunnelTarget is the CNAME content of a Tunnel.
func TunnelTarget(tunnelID string) string { return tunnelID + ".cfargotunnel.com" }

// pendingTunnelPrefix starts the content plan gives a CNAME that names a
// Tunnel the same apply creates, whose ID is not known until then. A
// hostname has no colon, so it is never a record's real content; apply
// replaces it before the record is sent.
const pendingTunnelPrefix = "pending-tunnel:"

// PendingTunnel is the content plan gives a CNAME that names a Tunnel the
// same apply creates.
func PendingTunnel(name string) string { return pendingTunnelPrefix + name }

// PendingTunnelName returns the name of the Tunnel a pending content
// names; ok is false for any other content.
func PendingTunnelName(content string) (string, bool) {
	return strings.CutPrefix(content, pendingTunnelPrefix)
}

// Matches reports whether rule matches a record of type t and stored name
// fqdn in zone.
func (rule IgnoreRule) Matches(zone, t, fqdn string) bool {
	if rule.Type != "" && !strings.EqualFold(rule.Type, t) {
		return false
	}
	pattern, err := FQDN(zone, rule.Name)
	if err != nil {
		return false
	}
	ok, err := path.Match(pattern, fqdn)
	return err == nil && ok
}
