#!/usr/bin/env bash
# Record the demo GIFs with VHS in Docker and copy demo*.gif to docs/.
#
# Usage: demo.sh [-e KEY=VAL ...] [NAME ...]
#   NAME  a tape to record, without .tape (demo, ...); all when none
#   -e    an environment variable for the recording containers, such as
#         DEMO_DELAY=0.5 (seconds each fake API request waits)
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
tapes_dir="$root/docs/tapes"

names=()
args=("$@")
while [[ $# -gt 0 ]]; do
  case "$1" in
    -e) shift 2 ;;
    *) names+=("$1"); shift ;;
  esac
done

if ! docker info > /dev/null 2>&1; then
  echo "Docker is not running; start it and try again." >&2
  exit 1
fi

echo "Building cf-infra-demo for Linux..."
CGO_ENABLED=0 GOOS=linux GOARCH="$(docker info --format '{{.Architecture}}' | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')" \
  go build -ldflags "$("$root/scripts/ldflags.sh")" -trimpath -o "$tapes_dir/.cf-infra-demo" "$root/docs/tapes/cf-infra-demo/"
trap 'rm -f "$tapes_dir/.cf-infra-demo"' EXIT

"$tapes_dir/vhs.sh" ${args[@]+"${args[@]}"}

if [[ ${#names[@]} -eq 0 ]]; then
  for tape in "$tapes_dir"/*.tape; do
    names+=("$(basename "$tape" .tape)")
  done
fi

echo "Copying the GIFs to docs/..."
for name in "${names[@]}"; do
  case "$name" in demo*) cp "$tapes_dir/$name.gif" "$root/docs/" ;; esac
done
