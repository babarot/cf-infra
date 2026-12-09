# Why cf-infra

cf-infra manages a Cloudflare account from YAML: DNS records, zone settings, Access applications and policies, Tunnels and their ingress, and the existence and routing of Workers, R2 buckets and D1 databases. Every `plan` reads the live state and compares it with the manifests; there is no state file.

## Why not Terraform?

The [Cloudflare Terraform provider](https://registry.terraform.io/providers/cloudflare/cloudflare/latest/docs) can express everything cf-infra manages, and much more. cf-infra is not about doing what Terraform cannot. It is about different assumptions, for an account that a person or a small team owns and still edits in the dashboard.

### What a manifest does not write is left alone

In Terraform, what happens to an attribute the configuration leaves out depends on how the provider defines that attribute (whether it is computed, its default, its plan modifiers): some keep the remote value, and others are planned back to a default or to empty. A DNS record's `proxied` left out is planned back to `false`. An attribute the configuration sets is enforced; a change made to it in the dashboard shows up as drift and the next `apply` reverts it unless `lifecycle.ignore_changes` lists it. Knowing what a resource will keep means reading its schema.

cf-infra has one rule for every kind. A field a manifest does not write is neither compared nor changed, and an object it does not write is not touched ([ADR-001](adr/001-cf-infra-keeps-no-state.md)). Two cases replace what is there, and the plan lists every entry they remove:

- A value written whole is replaced by what the manifest lists: the records of one type and name, an application's list of policies, a Tunnel's ingress. Writing one of two A records for `www` deletes the other.
- Types and names of DNS records a zone's manifest does not write are deleted only when it sets `reconcile: {records: authoritative}` ([ADR-003](adr/003-dns-records-are-owned-per-type-and-name.md)). A Worker's routes and custom domains, and a bucket's custom domains, follow the same rule with `reconcile: {routes: authoritative}` and `reconcile: {custom_domains: authoritative}`.

Inside a Tunnel's ingress, rules are matched by hostname and path, and the fields cf-infra does not model (`originRequest`) are sent back as they were read, since the API replaces the configuration whole on `PUT`. Adding a route in YAML does not drop the origin settings made in the dashboard ([ADR-005](adr/005-the-api-is-used-through-raw-json-and-verified-writes.md)).

### `plan` is the review, so it shows everything

With no state, `plan` is the only review before `apply`. cf-infra keeps three promises ([ADR-001](adr/001-cf-infra-keeps-no-state.md)):

1. `apply` does what `plan` showed and nothing else. A change the API makes on its own as a consequence of a requested one (a record's TTL set to automatic when it becomes proxied, an application's destinations rewritten when its domain changes) is shown in the plan before it happens.
2. What a manifest does not write is left alone.
3. After `apply`, `plan` shows no changes.

Around them:

- Access applications and Tunnel configurations are read again just before they are sent. If they changed after `plan`, `apply` stops instead of overwriting the change. DNS records are not read again before their batch. The response to every write is compared with the result `plan` predicted, and a difference is reported ([ADR-005](adr/005-the-api-is-used-through-raw-json-and-verified-writes.md)).
- Protection is applied before exposure. `apply` runs Access policies, then applications, then Tunnels, Workers, R2 buckets and D1 databases, then zones, and an ingress rule, route, custom domain or record does not go out if the application protecting its hostname failed ([ADR-006](adr/006-protection-is-applied-before-exposure.md)).
- A policy's plan lists every application that uses it, including those no manifest writes, so loosening a shared policy shows what it reaches.
- `cf-infra import` writes manifests on which `plan` shows no changes right after. What it cannot write so that `plan` agrees is left out with a comment, never written partly.

### No state file

There is no backend to set up, no lock, and no state holding secrets. Cloudflare is the only record of what exists. The cost is that cf-infra cannot tell "never managed" from "removed from the manifest": removing an entry from a manifest leaves it in Cloudflare, unless it was part of a value written whole that the manifest still writes (one of the records of a type and name, a policy in an application's list, a rule of an ingress), or an authoritative zone covers it.

### YAML that follows the API

Manifests use the API's field names ([ADR-008](adr/008-manifest-names-follow-the-cloudflare-api.md)) in kinds that match how Cloudflare is managed: `Zone`, `AccessPolicy`, `AccessApplication`, `Tunnel`, `R2Bucket`, `D1Database` and `Worker` ([ADR-002](adr/002-kinds-follow-management-units.md), [ADR-011](adr/011-cf-infra-declares-what-exists.md)). The format is versioned by cf-infra, not by a provider's major versions.

## When to use Terraform instead

cf-infra manages a narrow part of Cloudflare on purpose. Use Terraform if you need:

- Anything outside DNS records, zone settings, self-hosted Access applications, reusable Access policies, Tunnels' existence and ingress, R2 buckets and their custom domains, D1 databases and Workers' existence, routes and custom domains: WAF and rulesets, Workers' code and what deploys with it (bindings, variables, cron triggers, workers.dev), Pages, Gateway, load balancers, redirects.
- Deleting what disappears from the manifests. cf-infra creates Workers, R2 buckets, D1 databases and Tunnels but never deletes them, nor zones or Access objects ([ADR-001](adr/001-cf-infra-keeps-no-state.md), [ADR-011](adr/011-cf-infra-declares-what-exists.md)).
- Creating zones or accounts. cf-infra configures the ones that exist.
- One tool for Cloudflare and the rest of your infrastructure, with references between them.
- Every setting enforced, with dashboard changes to it reverted.

The two can share an account as long as they do not manage the same objects.
