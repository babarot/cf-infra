# ADR-007: Manifests are read with go.yaml.in/yaml/v4

## Status

Accepted

## Context

Manifest reading must reject unknown keys with a line number, read several documents from one file, and tell a field that is not written from one that is written empty, because ADR-001's second principle rests on that distinction.

gh-infra depends on `github.com/goccy/go-yaml`, which has had no commit since April 2026 while issues and pull requests go unanswered (gh-infra issue #338). A fork of it was once tried on a gh-infra branch and dropped before merge. `gopkg.in/yaml.v3` has had no release since 2022; the YAML organization maintains its successor at `go.yaml.in/yaml`, which released v4.0.0 in November 2026.

## Decision

- cf-infra reads manifests with `go.yaml.in/yaml/v4`, strict about unknown keys.
- Each document is read into a node tree, its `kind` is read, and the node is then loaded into the type of that kind with unknown keys rejected. Tried with v4.0.0, this rejects an unknown key with its line in the file, while the node tree's `Decode` method does not reject it.
- Fields whose presence matters are pointers or carry an explicit presence flag; a zero value never means "not written".
- The library is used only inside the manifest package, so that it can be replaced.
- cf-infra does not edit existing manifest files in place. `import` writes new files only.

## Alternatives

- `github.com/goccy/go-yaml`. Rejected: unmaintained.
- `gopkg.in/yaml.v3`. Rejected: superseded by the maintained `go.yaml.in` module.
- `sigs.k8s.io/yaml`, which converts YAML to JSON. Rejected: the conversion stands between the YAML and the error, and it adds a JSON layer cf-infra does not need.

## Consequences

- Editing manifests in place while keeping comments (gh-infra's `import --into`) would need another decision, likely about a different library.
