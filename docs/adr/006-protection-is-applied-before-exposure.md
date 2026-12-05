# ADR-006: Protection is applied before exposure

## Status

Accepted

## Context

One `apply` can create an Access application for a new hostname, add the hostname to a Tunnel's ingress, and create its DNS record. If the route or the record lands before the application, the hostname is reachable without Access in between. A wildcard record that already points to a Tunnel makes the hostname reachable as soon as the ingress names it. Order alone does not protect when the protecting step fails or its outcome is unknown.

## Decision

- `apply` runs targets in this order, and `plan` lists them in it: Access policies, Access applications, Tunnels (their creation, then their ingress), Workers, R2 buckets, D1 databases, zones. A Worker depends on the Access applications whose domain matches a route or custom domain it writes, as Tunnel ingress does, and an R2 bucket on those whose domain matches a custom domain it writes. An r2.dev address cannot be protected by Access, so a bucket without custom domains depends on nothing. D1 databases depend on nothing, and nothing depends on buckets or databases. Inside a zone, settings are sent before DNS records. Creating a zone runs before all of them ([ADR-011](011-cf-infra-declares-what-exists.md)).
- Dependencies between targets are explicit: a policy to the applications that use it; an application to the zone its domain belongs to and to the Tunnels whose ingress names its domain; a Tunnel to the zones that refer to it or whose hostnames its ingress names.
- A target runs only if every target it depends on succeeded. Failed, unknown, applied with a different result, or partly applied all stop it. A target left out at plan stops its dependents at plan.
- Results are reported per operation, and a target whose operations were only partly applied says which were.
- `apply` runs targets one at a time. Reading the state runs in parallel.

## Alternatives

- Order without dependency edges. Rejected: a failed application would not stop the route or record that exposes its hostname.
- Running targets of the same rank in parallel. Rejected for now: with tens of targets it saves seconds, while serial runs keep the order of `apply` identical to the plan and avoid concurrent writes to one target.

## Consequences

- Moving an application's domain and its DNS record in one `apply` leaves the old hostname's record unprotected until the batch runs. Keeping both would need two DNS batches and give up per-zone atomicity; the plan warns instead.
- Deleting Access applications and policies would need the reverse order (stop exposure, then remove protection). The first version does not delete them.
