#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
fail() {
  echo "$1" >&2
  exit 1
}

resolved="$(bash "$ROOT_DIR/scripts/resolve-cli-version.sh")"
product="$(sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "$ROOT_DIR/apps/web/package.json" | head -n 1)"

[ -n "$resolved" ] || fail "resolver printed an empty version"
[ "$resolved" != "dev" ] || fail "resolver fell back to the unstamped default dev"
[ "$resolved" != "DEV" ] || fail "resolver fell back to DEV"

if git -C "$ROOT_DIR" describe --tags --match 'v[0-9]*' >/dev/null 2>&1; then
  described="$(git -C "$ROOT_DIR" describe --tags --match 'v[0-9]*' --dirty)"
  [ "$resolved" = "$described" ] || fail "expected tagged describe $described, got $resolved"
else
  [ "$resolved" = "$product" ] || fail "expected product version $product, got $resolved"
fi

explicit="$(VERSION=1.2.3 bash "$ROOT_DIR/scripts/resolve-cli-version.sh")"
[ "$explicit" = "1.2.3" ] || fail "VERSION=1.2.3 should win, got $explicit"

dev_override="$(VERSION=dev bash "$ROOT_DIR/scripts/resolve-cli-version.sh")"
[ "$dev_override" != "dev" ] || fail "VERSION=dev should resolve to a formal version"
[ "$dev_override" = "$resolved" ] || fail "VERSION=dev should match the default formal version, got $dev_override"

echo "resolve-cli-version: $resolved"
