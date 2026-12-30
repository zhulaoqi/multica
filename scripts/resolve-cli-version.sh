#!/usr/bin/env bash
# Print the version stamped into server and CLI binaries.
#
# A tagged `git describe` wins when a vX.Y.Z tag is reachable. Otherwise the
# product version from apps/web/package.json is used so daemons report a
# parseable release instead of the unstamped default "dev".
set -euo pipefail

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

product_version() {
  local version
  version="$(sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "$root_dir/apps/web/package.json" | head -n 1)"
  if [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    printf '%s\n' "$version"
    return 0
  fi
  echo "could not read a formal version from apps/web/package.json" >&2
  exit 1
}

requested="${VERSION:-}"
# "dev" is the unstamped default, not a release. Treat it as unset so
# pipelines that still pass VERSION=dev ship a formal version.
if [[ -n "$requested" && ! "$requested" =~ ^[Dd][Ee][Vv]$ ]]; then
  printf '%s\n' "$requested"
  exit 0
fi

described="$(git -C "$root_dir" describe --tags --match 'v[0-9]*' --dirty 2>/dev/null || true)"
if [[ -n "$described" ]]; then
  printf '%s\n' "$described"
  exit 0
fi

product_version
