// Package r2 plans and applies R2 buckets: their existence, the location
// and jurisdiction they are created with, CORS, lifecycle rules, r2.dev
// access and custom domains (ADR-011).
//
// A bucket is named by its jurisdiction and name, and every call for a
// bucket outside the default jurisdiction carries the jurisdiction in a
// header. CORS and lifecycle rules are replaced as a whole on PUT, so a
// manifest that writes them declares them whole (ADR-001). Just before each
// write, what it replaces is read again and compared with what plan read;
// after it, the result is read back and compared with the prediction
// (ADR-005). Buckets are never deleted. Custom domains are owned per
// domain; attaching one makes the API add a read-only CNAME of the
// hostname to public.r2.dev, and detaching it removes the record.
//
// plan reads with the Workers R2 Storage Read permission; apply writes with
// Workers R2 Storage Write. Attaching a custom domain also needs Zone Read
// and DNS Read, for the zone and the hostname's records; neither needs DNS
// Write.
package r2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"github.com/babarot/cf-infra/internal/cf"
)

// Jurisdictions. A manifest writes default or eu; fedramp is only looked up
// before a creation.
const (
	Default = "default"
	EU      = "eu"
	FedRAMP = "fedramp"
)

// jurisdictionHeader names a bucket's jurisdiction on every call for it.
// It is left out for the default jurisdiction.
const jurisdictionHeader = "cf-r2-jurisdiction"

// Error codes of the R2 API, as measured.
const (
	// codeNoBucket: the bucket does not exist in the jurisdiction read.
	codeNoBucket = 10006
	// codeAccessDenied: what a jurisdiction the account cannot use answers
	// (fedramp), and also what a token without the permission could.
	codeAccessDenied = 10003
	// codeNoCORS: the bucket has no CORS configuration.
	codeNoCORS = 10059
	// CodeDomainInUse: the hostname is a custom domain already, of this
	// bucket or another.
	CodeDomainInUse = 10052
	// CodeDomainHasRecord: the hostname has an A, AAAA or CNAME record.
	CodeDomainHasRecord = 10056
)

// Permissions are the token permissions R2 needs, for error messages.
const (
	ReadPermission  = "Workers R2 Storage Read"
	WritePermission = "Workers R2 Storage Write"
)

func options(jurisdiction string) []cf.Option {
	if jurisdiction == "" || jurisdiction == Default {
		return nil
	}
	return []cf.Option{cf.WithHeader(jurisdictionHeader, jurisdiction)}
}

func bucketsPath(accountID string) string { return "accounts/" + accountID + "/r2/buckets" }

func bucketPath(accountID, name string) string {
	return bucketsPath(accountID) + "/" + url.PathEscape(name)
}

// Bucket is a bucket as a read of it returns.
type Bucket struct {
	Name         string `json:"name"`
	Location     string `json:"location"`
	Jurisdiction string `json:"jurisdiction"`
}

// Lookup reads a bucket by name in a jurisdiction. It returns nil without
// an error when the API says the bucket does not exist there.
func Lookup(ctx context.Context, c *cf.Client, accountID, jurisdiction, name string) (*Bucket, error) {
	raw, err := c.Get(ctx, bucketPath(accountID, name), options(jurisdiction)...)
	if err != nil {
		if hasCode(err, codeNoBucket) {
			return nil, nil
		}
		return nil, err
	}
	var b Bucket
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("the bucket cannot be read: %w", err)
	}
	return &b, nil
}

// AccessDenied reports whether err is the API's Access Denied (10003).
func AccessDenied(err error) bool { return hasCode(err, codeAccessDenied) }

func hasCode(err error, code int) bool {
	e, ok := errors.AsType[*cf.Error](err)
	return ok && e.HasCode(code)
}

// List returns the names of a jurisdiction's buckets. The list holds names
// and creation dates only; a bucket's location is read one by one.
func List(ctx context.Context, c *cf.Client, accountID, jurisdiction string) ([]string, error) {
	items, err := c.ListCursor(ctx, bucketsPath(accountID), url.Values{}, "buckets", options(jurisdiction)...)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, raw := range items {
		var b struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &b); err != nil || b.Name == "" {
			return nil, fmt.Errorf("a bucket of the list cannot be read")
		}
		out = append(out, b.Name)
	}
	return out, nil
}

func rulesOf(raw json.RawMessage) ([]any, error) {
	var r struct {
		Rules []any `json:"rules"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("the rules cannot be read: %w", err)
	}
	return r.Rules, nil
}

// FetchCORS reads a bucket's CORS rules: nil when it has no CORS
// configuration, which the API answers with an error (10059).
func FetchCORS(ctx context.Context, c *cf.Client, accountID, jurisdiction, name string) ([]any, error) {
	raw, err := c.Get(ctx, bucketPath(accountID, name)+"/cors", options(jurisdiction)...)
	if err != nil {
		if hasCode(err, codeNoCORS) {
			return nil, nil
		}
		return nil, err
	}
	return rulesOf(raw)
}

// FetchLifecycle reads a bucket's lifecycle rules, in the order the API
// keeps them: by id.
func FetchLifecycle(ctx context.Context, c *cf.Client, accountID, jurisdiction, name string) ([]any, error) {
	raw, err := c.Get(ctx, bucketPath(accountID, name)+"/lifecycle", options(jurisdiction)...)
	if err != nil {
		return nil, err
	}
	return rulesOf(raw)
}

// FetchManagedDomain reads whether the bucket's r2.dev address is enabled.
// The address itself holds the bucket's ID and is not kept.
func FetchManagedDomain(ctx context.Context, c *cf.Client, accountID, jurisdiction, name string) (bool, error) {
	raw, err := c.Get(ctx, bucketPath(accountID, name)+"/domains/managed", options(jurisdiction)...)
	if err != nil {
		return false, err
	}
	return managedEnabled(raw)
}

func managedEnabled(raw json.RawMessage) (bool, error) {
	var r struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || r.Enabled == nil {
		return false, fmt.Errorf("the r2.dev setting cannot be read")
	}
	return *r.Enabled, nil
}

// CustomDomain is a custom domain of a bucket as the API lists it.
// MinTLS is empty when none was set, which the API then leaves out.
type CustomDomain struct {
	Domain   string `json:"domain"`
	Enabled  bool   `json:"enabled"`
	MinTLS   string `json:"minTLS"`
	ZoneID   string `json:"zoneId"`
	ZoneName string `json:"zoneName"`
}

// FetchCustomDomains reads a bucket's custom domains. The list also holds
// each one's certificate and ownership status, which is not kept: it moves
// on its own after an attach, and is not compared.
func FetchCustomDomains(ctx context.Context, c *cf.Client, accountID, jurisdiction, name string) ([]CustomDomain, error) {
	raw, err := c.Get(ctx, customDomainsPath(accountID, name), options(jurisdiction)...)
	if err != nil {
		return nil, err
	}
	var r struct {
		Domains []CustomDomain `json:"domains"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("the custom domains cannot be read: %w", err)
	}
	out := make([]CustomDomain, 0, len(r.Domains))
	for _, d := range r.Domains {
		if d.Domain == "" {
			return nil, fmt.Errorf("a custom domain of the list has no domain")
		}
		out = append(out, d)
	}
	return out, nil
}

func customDomainsPath(accountID, name string) string {
	return bucketPath(accountID, name) + "/domains/custom"
}
