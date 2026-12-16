# cf-infra

[![Go](https://github.com/babarot/cf-infra/actions/workflows/build.yaml/badge.svg)](https://github.com/babarot/cf-infra/actions/workflows/build.yaml)

Declarative Cloudflare infrastructure management via YAML. Like Terraform, but for one Cloudflare account, and with no state file.

<img src="./docs/demo.gif" alt="cf-infra demo showing apply bringing an account back to its manifests" />

```bash
cf-infra import   # Write manifests from what Cloudflare holds
cf-infra plan     # Show what would change
cf-infra apply    # Apply the changes
```

> [!WARNING]
> cf-infra is in alpha. The manifest format is `cf-infra/v1alpha1` and may change incompatibly between releases.

## Why

The [Cloudflare Terraform provider](https://registry.terraform.io/providers/cloudflare/cloudflare/latest/docs) can express everything cf-infra manages, and much more. cf-infra makes different assumptions, for an account that a person or a small team owns and still edits in the dashboard:

- **No state file.** Every `plan` reads the live state and compares it with the manifests. There is nothing to store, lock or lose.
- **What a manifest does not write is left alone.** A field or an object left out is neither compared nor changed, for every kind.
- **`plan` is the review.** `apply` does what `plan` showed and nothing else, and after `apply`, `plan` shows no changes.
- **Protection before exposure.** Access is applied before the routes, records and ingress it protects, and a Worker that Access would not protect (workers.dev, previews) is an error at plan.
- **It creates, never deletes.** Workers, R2 buckets, D1 databases and Tunnels are created when a manifest names one that does not exist, and never deleted when it disappears.

See [docs/why.md](docs/why.md) for the details, and when to use Terraform instead.

## Install

```bash
brew install babarot/tap/cf-infra
# or
nix profile install github:babarot/nur-packages#cf-infra
# or
go install github.com/babarot/cf-infra/cmd/cf-infra@latest
```

Binaries for macOS, Linux and Windows are on the [releases page](https://github.com/babarot/cf-infra/releases).

## Verifying a release

Each archive of a release, and its checksums file, comes with a [build provenance attestation](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations/using-artifact-attestations-to-establish-provenance-for-builds) made by the release workflow. Check that an archive you downloaded was built by that workflow from this repository with the [GitHub CLI](https://cli.github.com/manual/gh_attestation_verify):

```bash
gh attestation verify cf-infra_darwin_arm64.tar.gz \
  --repo babarot/cf-infra \
  --signer-workflow babarot/cf-infra/.github/workflows/release.yaml \
  --source-ref refs/heads/main
```

A checksum taken from the same release only shows that the download matches that release; the attestation also shows that the archive was built by this repository's release workflow, not uploaded from somewhere else. Releases before the first one with attestations have none.

## Quick Start

### 1. Make a token

Create an [API token](https://dash.cloudflare.com/profile/api-tokens) and put it in `CLOUDFLARE_API_TOKEN`. `plan` and `import` need the Read permission of what the manifests cover, and `apply` needs Edit:

| Scope | Permissions |
|---|---|
| Account | Account Settings Read, Access: Apps and Policies, Access: Service Tokens Read, Cloudflare Tunnel, Workers Scripts, Workers R2 Storage, D1 |
| Zone | Zone Read, DNS, Zone Settings, Workers Routes |

A kind whose permission the token lacks fails at plan with the permission it needs.

### 2. Import what exists

```bash
cf-infra import --dir cloudflare
```

Import writes one file per zone and Tunnel, and one file each for Access, R2, D1 and Workers. Right after it, `plan` shows no changes. Files can be rearranged freely, for example one file per app holding its Worker, bucket and database: cf-infra keeps no state, so where a document lives changes nothing.

### 3. Edit and apply

```yaml
apiVersion: cf-infra/v1alpha1
kind: Zone
metadata:
  name: example.com
spec:
  settings:
    ssl: strict
    always_use_https: "on"
  records:
    - { name: "@", type: A, content: 192.0.2.1, proxied: true }
    - { name: www, type: CNAME, content: example.com, proxied: true }
---
apiVersion: cf-infra/v1alpha1
kind: Worker
metadata:
  name: api
spec:
  routes:
    - pattern: "example.com/api/*"
  custom_domains:
    - hostname: api.example.com
```

```bash
cf-infra plan cloudflare
cf-infra apply cloudflare
```

`plan --detailed-exitcode` exits 2 when there are changes, for CI. `plan -o markdown` writes a plan to post on a pull request.

## Kinds

| Kind | What it manages |
|---|---|
| `Zone` | DNS records and zone settings of one zone |
| `AccessPolicy` | One reusable Access policy |
| `AccessApplication` | One self-hosted Access application, referring to policies by name |
| `Tunnel` | A Tunnel's existence and its ingress, when Cloudflare holds its configuration |
| `Worker` | A Worker's existence, routes and custom domains (not its code) |
| `R2Bucket` | A bucket's location, CORS, lifecycle, r2.dev access and custom domains (not its data) |
| `D1Database` | A database's existence and read replication (not its schema or data) |

Code, data and deploys stay with the tools made for them, such as wrangler. The design decisions are in [docs/adr](docs/adr).

## License

[MIT](LICENSE)
