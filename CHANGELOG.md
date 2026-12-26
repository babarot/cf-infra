# Changelog

## [v0.1.1](https://github.com/babarot/cf-infra/compare/v0.1.0...v0.1.1) - 2026-12-26

### Bug fixes
- Show the version of a go install build by @babarot in https://github.com/babarot/cf-infra/pull/6
- Show implied-only changes in the markdown plan by @babarot in https://github.com/babarot/cf-infra/pull/9
### Refactorings
- Split internal/infra into files by role by @babarot in https://github.com/babarot/cf-infra/pull/8

## [v0.1.0](https://github.com/babarot/cf-infra/commits/v0.1.0) - 2026-12-09

The first release of cf-infra, which manages a Cloudflare account from YAML with no state file. The manifest format is `cf-infra/v1alpha1` and may change incompatibly in later releases.

- Commands
  - `plan` reads the live state and shows what `apply` would change, as text, JSON or Markdown, with `--detailed-exitcode` for CI
  - `apply` does what `plan` showed and nothing else, with a confirmation or `--auto-approve`
  - `import` writes manifests from what the account holds, on which `plan` shows no changes right after
  - `validate` checks manifests without calling the API
- Kinds
  - `Zone`: DNS records, owned per type and name, and an allowlist of zone settings
  - `AccessPolicy` and `AccessApplication`: reusable policies, and self-hosted applications that refer to them by name
  - `Tunnel`: a Tunnel's existence and its ingress, when Cloudflare holds its configuration
  - `Worker`: a Worker's existence, routes and custom domains, not its code
  - `R2Bucket`: location, CORS, lifecycle, r2.dev access and custom domains
  - `D1Database`: existence and read replication
- Safety
  - What a manifest does not write is neither compared nor changed; deletions come only from values written whole and from `reconcile: authoritative`
  - Tunnels, Workers, buckets and databases are created when a manifest names one that does not exist, and never deleted
  - Access is applied before the ingress, routes, custom domains and records it protects, and a Worker reachable without Access (workers.dev, previews) is an error at plan
  - Access applications, Tunnel configurations and Workers are read again just before they are written, and every write is checked against what `plan` predicted
  - A token without a permission fails with the permission it needs; identifiers in API messages are masked
- Install
  - Homebrew (`brew install babarot/tap/cf-infra`), babarot/nur-packages, release binaries for macOS, Linux and Windows, or `go install`
