#!/usr/bin/env bash
# Builds every Go module in this repository as it is published: each module's
# packages, commands and tests compile from its own go.mod and go.sum alone,
# with no workspace and no replace onto a sibling directory. A requirement or
# a go.sum entry a release lacks then fails here, rather than for whoever
# builds from the release.
#
#   .github/scripts/build-all.sh
#
# It builds every module before failing, and names the ones that did not
# build.
set -uo pipefail
cd "$(dirname "$0")/../.."
export GOFLAGS=-mod=readonly GOWORK=off

group() { if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::group::$1"; else echo "=== $1"; fi; }
endgroup() { if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::endgroup::"; fi; }

failed=()
for gomod in $(find . -name go.mod -not -path './.git/*' -not -path '*/testdata/*' | sort); do
  dir=$(dirname "$gomod")
  dir=${dir#./}
  group "$dir"
  # -o /dev/null discards what it builds, so a module that is one command
  # does not get its binary written into the checkout. go test -run '^$'
  # compiles each package's tests and runs none of them.
  if ! (cd "$dir" && go build -o /dev/null ./... && go test -count=1 -run '^$' ./...); then
    failed+=("$dir")
  fi
  endgroup
done

if [ ${#failed[@]} -gt 0 ]; then
  echo "These modules do not build:" >&2
  printf '  %s\n' "${failed[@]}" >&2
  if [ -n "${GITHUB_ACTIONS:-}" ]; then
    echo "::error::Modules that do not build: ${failed[*]}"
  fi
  exit 1
fi
echo "Every module builds."
