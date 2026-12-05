# ADR-002: Kinds follow units of management, not API resources

## Status

Accepted

## Context

A manifest kind could map one to one onto a Cloudflare API resource, which would let kinds be generated from the OpenAPI description. But the knowledge needed to keep the principles of ADR-001 differs field by field and resource by resource, and generation does not provide it: how an entry is identified, which defaults the API fills in, which values cannot be read back, whether an update is partial or replaces the whole object, and which resources other systems create.

Access policies are account-level objects shared by applications. In the account cf-infra was designed against, every policy was reusable: 12 applications referred to 4 policies, 14 times in all.

## Decision

- Kinds are cut by what a person manages as one thing:
  - `Zone`: the DNS records and the zone settings of one zone.
  - `AccessPolicy`: one reusable Access policy.
  - `AccessApplication`: one Access application, which refers to policies by name.
  - `Tunnel`: the ingress of one Tunnel whose configuration Cloudflare manages.
- DNS records live inside `Zone`, because the batch that applies them, the checks between records, and the scope of `reconcile` are all per zone. One zone is written by one `Zone` document; a second one is an error.
- An `AccessApplication` lists policies by name. The list is ordered and declared as a whole. A policy's content is written only in its `AccessPolicy` document, and the plan of a policy shows every application that refers to it, including applications no manifest declares.
- An application's hostnames are written only as `domain`, one hostname without a path. Its destinations (each public hostname of the application, a Worker, or a private address) are not modeled in v1beta1: they are sent back as read, and the dependencies of ADR-006 use every hostname they hold. An application whose destinations cannot be written as one `domain` is managed in its other fields only, and import leaves its `domain` out with a comment saying why and that the manifest cannot recreate it. A path in `domain` and a `destinations` field may be added later, compatibly, once Worker and private destinations are measured.
- An Access application is identified by `metadata.name`, not by its domain, so that the domain can change without recreating the application. Names are not unique in the API; two remote applications with the same name are an error at plan.
- What cf-infra creates and what it only changes:
  - Zones and Tunnels are not created or deleted. A name that does not exist is an error at plan. Creating a Tunnel produces a secret, and deleting one cannot be undone. Superseded for creation by [ADR-011](011-cf-infra-declares-what-exists.md): zones and Tunnels are created, never deleted.
  - DNS records and Access applications and policies are created. Access applications and policies are not deleted by the first version.
  - Write-only values (service tokens, identity provider secrets, Tunnel secrets) are out of scope, because they cannot be read back and compared.
- Only Tunnels whose configuration Cloudflare manages are managed. A manifest that names a Tunnel configured locally is an error at plan for that Tunnel, and the run exits non-zero. Skipping it with a warning was rejected: a manifest that is never applied would keep passing CI.
- A Tunnel's ingress is an ordered list declared as a whole, and its last rule must match every request. A rule is matched to the remote rule with the same hostname and path, and keeps the fields cf-infra does not model. A rule that is removed, or whose hostname or path changes, loses them; the plan names them, and losing `originRequest.access`, which protects the origin, is an error at plan.
- Every kind shares one `apiVersion`, which says how stable the manifest format is, in Kubernetes' stages:
  - `cf-infra/v1alpha1` until the four kinds above are implemented. The format may change incompatibly, and older versions are not accepted.
  - `cf-infra/v1beta1` once the four kinds are implemented and in use. An incompatible change keeps accepting the previous version, with a warning, for a while.
  - `cf-infra/v1` once beta has gone a while without changes. A stage may be skipped.
- Adding a kind means writing its spec type and its table of identity, ignored fields and update method. Coverage of the whole API is not a goal.

## Alternatives

- Kinds generated from the API, one per resource. Rejected: it gives breadth without the per-field knowledge the principles need.
- Access policies written inside each application. Rejected: a change written in one application would change the access of others, and two applications writing different content for one policy would overwrite each other on every apply.
- A separate kind for DNS records. Rejected: `authoritative` would need the union of every document for a zone, with rules for documents that disagree.
- One account-level `Access` kind holding policies and applications. Not chosen: one object per document, as gh-infra has, keeps a failure to one application and keeps each document small.

## Consequences

- A kind cannot be added by generation; each needs its spec and table written by hand.
- Applications that use non-reusable policies are not supported by the first version: any change to such an application is an error at plan, since sending it back would replace its own policies.
- Only self-hosted applications are managed. An application of another type, or one with SCIM provisioning, is an error at plan: those hold values the API does not read back, such as a SaaS application's secret, which sending the object back would break.
- Showing a policy's reach requires listing all applications in the account, an exception to reading only what manifests declare.

## Not decided here

- `ZoneSet`, a kind that applies the same defaults to several zones as gh-infra's `RepositorySet` does for repositories. It is planned after the first version and gets its own ADR when it is implemented. Record names relative to the zone are allowed in manifests so that a `ZoneSet` can reuse them.
- Kinds beyond the four above (rulesets, R2, KV and so on). Workers and the resources bound to them stay with each application's `cloudflare.config.ts`. Superseded for Workers, R2 and D1 by [ADR-011](011-cf-infra-declares-what-exists.md).
