# Why cf-infra

cf-infra manages a Cloudflare account from YAML: DNS records, zone settings, Access applications and policies, and Tunnel ingress. Every `plan` reads the live state and compares it with the manifests; there is no state file.

## Why not Terraform?

The [Cloudflare Terraform provider](https://registry.terraform.io/providers/cloudflare/cloudflare/latest/docs) can express everything cf-infra manages, and much more. cf-infra is not about doing what Terraform cannot. It is about different assumptions, for an account that a person or a small team owns and still edits in the dashboard.

### What a manifest does not write is left alone

Terraform owns every attribute of a resource it manages. A setting changed in the dashboard shows up as drift, and the next `apply` reverts it unless `lifecycle.ignore_changes` lists it.

cf-infra owns only what a manifest writes. A field that is not written is neither compared nor changed, and a resource that is not written is not touched. Deleting what a manifest does not list is opt-in, per zone, with `reconcile: {records: authoritative}` ([ADR-001](adr/001-cf-infra-keeps-no-state.md), [ADR-003](adr/003-dns-records-are-owned-per-type-and-name.md)).

This matters most where the API replaces an object whole. A Tunnel's configuration is sent with `PUT`; a rule's `originRequest` that the configuration does not write would be removed. cf-infra matches each rule by hostname and path and sends back the fields it does not model, so adding a route in YAML does not drop the origin settings made in the dashboard ([ADR-005](adr/005-the-api-is-used-through-raw-json-and-verified-writes.md)).

### `plan` is the review, so it shows everything

With no state, `plan` is the only review before `apply`. cf-infra keeps three promises ([ADR-001](adr/001-cf-infra-keeps-no-state.md)):

1. `apply` does what `plan` showed and nothing else. A change the API makes on its own as a consequence of a requested one (a record's TTL set to automatic when it becomes proxied, an application's destinations rewritten when its domain changes) is shown in the plan before it happens.
2. What a manifest leaves out is left alone.
3. After `apply`, `plan` shows no changes.

Around them:

- Access applications and Tunnel configurations are read again just before they are sent. If they changed after `plan`, `apply` stops instead of overwriting the change. Every write is read back and compared with what was sent ([ADR-005](adr/005-the-api-is-used-through-raw-json-and-verified-writes.md)).
- Protection is applied before exposure. `apply` runs Access policies, then applications, then Tunnel ingress, then DNS records, and a route or record does not go out if the application protecting its hostname failed ([ADR-006](adr/006-protection-is-applied-before-exposure.md)).
- A policy's plan lists every application that uses it, including those no manifest writes, so loosening a shared policy shows what it reaches.
- `cf-infra import` writes manifests on which `plan` shows no changes right after. What it cannot write so that `plan` agrees is left out with a comment, never written partly.

### No state file

There is no backend to set up, no lock, and no state holding secrets. Cloudflare is the only record of what exists. The cost is that cf-infra cannot tell "never managed" from "removed from the manifest": removing an entry from a manifest leaves it in Cloudflare unless an authoritative collection covers it.

### YAML that follows the API

Manifests use the API's field names ([ADR-008](adr/008-manifest-names-follow-the-cloudflare-api.md)) in four kinds that match how Cloudflare is managed: `Zone`, `AccessPolicy`, `AccessApplication` and `Tunnel` ([ADR-002](adr/002-kinds-follow-management-units.md)). The format is versioned by cf-infra, not by a provider's major versions.

## When to use Terraform instead

cf-infra manages a narrow part of Cloudflare on purpose. Use Terraform if you need:

- Anything outside DNS records, zone settings, self-hosted Access applications, reusable Access policies and Tunnel ingress: WAF and rulesets, Workers, R2, Pages, Gateway, load balancers, redirects.
- Creating Tunnels, zones or accounts. cf-infra configures what exists.
- One tool for Cloudflare and the rest of your infrastructure, with references between them.
- Every attribute of a resource enforced, with dashboard changes reverted.

The two can share an account as long as they do not manage the same objects.
