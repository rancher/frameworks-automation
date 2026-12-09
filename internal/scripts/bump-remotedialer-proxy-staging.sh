#!/usr/bin/env bash
# bump-remotedialer-proxy-staging.sh — bumps remotedialer-proxy in a locally
# checked out rancher/rancher repo to a chart staged by charts v2 (Rancher
# 2.16 and later), for the bump-remotedialer-proxy-staging strategy.
#
# remotedialer-proxy's release workflow stages the remotedialer-proxy chart,
# and rancher/charts indexes it on its staging branch. That index holds every
# Rancher release line, so the chart version is the entry whose appVersion is
# the new remotedialer-proxy version and whose
# catalog.cattle.io/rancher-version starts at RANCHER_MINOR (">= 2.17.0-0 <
# 2.18.0-0" for 2.17). Exactly one entry must match. Until the release
# workflow has staged the chart there is none, the script fails, and the
# reconciler retries on its next run.
#
# Same edit as bump-remotedialer-proxy.sh once the chart version is known:
# build.yaml and go.mod are both updated.
#
# Bumper contract: no git operations (the bumper commits once after every
# script in the bundle), and exit 0 without changes when build.yaml and go.mod
# already carry the version (the bumper detects the no-op with `git status`).
#
# Usage: RANCHER_MINOR=<X.Y> bump-remotedialer-proxy-staging.sh <new-version>
#   e.g. RANCHER_MINOR=2.17 bump-remotedialer-proxy-staging.sh v0.10.0-rc.6
#
# Required tools in PATH: yq (v4), curl, go (for `go get` and `go generate`).
set -euo pipefail

if [[ $# -ne 1 ]]; then
    echo "usage: RANCHER_MINOR=<X.Y> $0 <new-remotedialer-proxy-version>" >&2
    exit 2
fi
NEW_VERSION="$1"
RANCHER_MINOR="${RANCHER_MINOR:-}"

if ! echo "$NEW_VERSION" | grep -qE '^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$'; then
    echo "Error: version $NEW_VERSION must be vX.Y.Z or vX.Y.Z-rc.N" >&2
    exit 1
fi
if ! echo "$RANCHER_MINOR" | grep -qE '^[0-9]+\.[0-9]+$'; then
    echo "Error: RANCHER_MINOR env var must be the Rancher minor as X.Y (e.g. 2.17), got '${RANCHER_MINOR}'" >&2
    exit 1
fi

NEW_SHORT="${NEW_VERSION#v}"

# rancher/charts is public, so no auth is needed for raw.githubusercontent.com.
INDEX_URL="https://raw.githubusercontent.com/rancher/charts/staging/index.yaml"
MATCHES=$(curl -fsSL "$INDEX_URL" \
    | yq -r ".entries.\"remotedialer-proxy\"[]
        | select(.appVersion == \"${NEW_SHORT}\")
        | select((.annotations.\"catalog.cattle.io/rancher-version\" // \"\") | sub(\" \"; \"\") | test(\"^>=${RANCHER_MINOR}[.]\"))
        | .version")
if [[ -z "$MATCHES" ]]; then
    echo "Error: no remotedialer-proxy entry with appVersion=${NEW_SHORT} for Rancher ${RANCHER_MINOR} in ${INDEX_URL} — wait for remotedialer-proxy's release workflow to stage the chart" >&2
    exit 1
fi
if [[ $(echo "$MATCHES" | wc -l) -gt 1 ]]; then
    echo "Error: more than one remotedialer-proxy entry with appVersion=${NEW_SHORT} for Rancher ${RANCHER_MINOR} in ${INDEX_URL}:" >&2
    echo "$MATCHES" >&2
    exit 1
fi
NEW_FULL="$MATCHES"

if [[ ! -f ./build.yaml ]]; then
    echo "Error: ./build.yaml not found — run from a rancher repo root" >&2
    exit 1
fi

PREV_FULL=$(yq -r '.remoteDialerProxyVersion' ./build.yaml)
if [[ -z "$PREV_FULL" || "$PREV_FULL" == "null" ]]; then
    echo "Error: .remoteDialerProxyVersion missing from build.yaml" >&2
    cat ./build.yaml >&2
    exit 1
fi
if [[ "$PREV_FULL" != "$NEW_FULL" ]]; then
    yq --inplace ".remoteDialerProxyVersion = \"${NEW_FULL}\"" ./build.yaml
fi

# Keep go.mod in sync with build.yaml. go.mod pins the plain app version
# (vX.Y.Z[-rc.N]), not the chart-prefixed one. This runs even when build.yaml
# was already current so a previously drifted go.mod gets repaired.
# GOFLAGS=-mod=mod lets vendored repos resolve the change; tidy keeps go.sum
# consistent for the `go generate` below.
GOFLAGS=-mod=mod go get "github.com/rancher/remotedialer-proxy@${NEW_VERSION}"
GOFLAGS=-mod=mod go mod tidy

if [[ "$PREV_FULL" == "$NEW_FULL" ]]; then
    echo "bump-remotedialer-proxy-staging: build.yaml already at $NEW_FULL; go.mod synced"
    exit 0
fi

go generate ./...

echo "bump-remotedialer-proxy-staging: bumped build.yaml and go.mod to ${NEW_FULL} (${NEW_VERSION})"
