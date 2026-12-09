# ADR-004: Manifests name things, and the API token comes from the environment

## Status

Accepted

## Context

Access and Tunnel calls need an account ID, DNS calls a zone ID, and a CNAME that points to a Tunnel contains the Tunnel's UUID. Writing these IDs in manifests makes them unreadable and puts identifiers into repositories.

gh-infra reuses the GitHub CLI's login. The Cloudflare CLI (`cf`) also stores a login, but at the time of this decision it had no public command to print a token, and how it stores the login is not a documented interface. CI needs a token regardless.

## Decision

- cf-infra authenticates only with an API token from `CLOUDFLARE_API_TOKEN`. It does not read the `cf` CLI's stored login.
- The token is sent only to the Cloudflare API at `https://api.cloudflare.com/client/v4/`. No environment variable, flag or setting changes where requests go, so a variable slipped into CI cannot send the token elsewhere. Tests and the demo recordings point a client at a fake API from code (`cf.Options.BaseURL`), in programs that are not released.
- Manifests refer to accounts, zones, Tunnels and Access policies by name. `plan` resolves names to IDs. A name that matches more than one object, or that matches nothing in Cloudflare and nothing the same plan creates, is an error for the targets that use it. A reference to an object the same plan creates stays a name in the execution plan and is filled with the ID once that object exists; every other value in the execution plan is fixed at plan. A CNAME can name a Tunnel instead of writing its address.
- The commands state the permissions they need. `validate` needs none, `plan` and `import` need read permissions only, and `apply` needs write permissions for the kinds the manifests contain.

## Alternatives

- Reading the `cf` CLI's stored login. Rejected: it depends on an undocumented format of a CLI in beta. If `cf` gains a public command that prints a token, calling it can be added as a second source.
- An environment variable for the API's address. Rejected: it would let the token be sent to any host, and nothing cf-infra users need depends on it; the demo recordings use a build of their own instead.
- Passing the account ID in an environment variable. Rejected: one repository could not hold more than one account, and Tunnel CNAMEs would still contain UUIDs.

## Consequences

- A zone the token cannot see and a zone that does not exist look the same; errors say "does not exist or is not visible to the token".
- Manifests and plan output contain email addresses in Access policies, internal service URLs in Tunnel ingress, and which hostnames go through which Tunnel. They are meant for private repositories and private CI logs; cf-infra has no feature to mask them.
