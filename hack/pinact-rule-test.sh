#!/usr/bin/env bash
# Checks that the ignore rule in .pinact.yaml stays narrow: only the fullsend
# reusable workflows at @main may be unpinned. Each case below is one `uses:`
# reference, checked on its own against a copy of the real .pinact.yaml.
#
# Run by the pinact-rule-test pre-commit hook. Needs pinact on PATH.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/.github/workflows"
cp "$root/.pinact.yaml" "$work/.pinact.yaml"

fail=0

# check WANT REF: WANT is "allow" or "deny"; REF is a `uses:` reference.
check() {
  local want=$1 ref=$2 got=allow
  printf 'name: probe\non: workflow_dispatch\njobs:\n  a:\n    uses: %s\n' "$ref" \
    >"$work/.github/workflows/probe.yml"
  if ! (cd "$work" && pinact run --fix=false --no-api >/dev/null 2>&1); then
    got=deny
  fi
  if [ "$got" = "$want" ]; then
    echo "ok   $want $ref"
  else
    echo "FAIL want $want, got $got: $ref" >&2
    fail=1
  fi
}

# What the fleet-managed workflows call.
check allow fullsend-ai/fullsend/.github/workflows/reusable-dispatch.yml@main
check allow fullsend-ai/fullsend/.github/workflows/reusable-prioritize.yml@main

# Everything else must be pinned to a full commit SHA.
check deny actions/checkout@v4
check deny fullsend-ai/fullsend@main
check deny fullsend-ai/fullsend/.github/actions/setup@main
check deny fullsend-ai/fullsend/.github/workflows/other.yml@main
check deny fullsend-ai/fullsend/.github/workflows/reusable-dispatch.yml@v1
check deny fullsend-ai/fullsend/.github/workflows/reusable-dispatch.yml@a-branch
check deny fullsend-ai/agents/.github/workflows/reusable-x.yml@main
check deny example-org/fullsend/.github/workflows/reusable-dispatch.yml@main
check deny fullsend-ai/fullsend-fork/.github/workflows/reusable-dispatch.yml@main

exit "$fail"
