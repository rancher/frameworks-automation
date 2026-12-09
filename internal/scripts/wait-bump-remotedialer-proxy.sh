#!/usr/bin/env bash
# wait-bump-remotedialer-proxy.sh — bumps remotedialer-proxy in go.mod of a
# locally checked out rancher/rancher repo right away, then waits for the
# rancher-assets automation to update build.yaml, for the
# wait-bump-remotedialer-proxy strategy.
#
# Until the chart is part of rancher/rancher itself, the rancher-assets
# automation owns remoteDialerProxyVersion in build.yaml, but it does not keep
# go.mod in sync. So this strategy never touches build.yaml: it bumps go.mod
# (a PR opens as soon as go.mod needs changing, without waiting for
# rancher-assets), and only reports done once build.yaml carries the version.
#
# The strategy is stateless: the reconciler runs it again on the rancher branch
# after its own PR has merged, and each run decides from the tree alone.
#
# Outcomes (the bumper's strategy contract):
#   exit 0   go.mod needed changing (the bumper opens a PR), or go.mod is
#            already synced and build.yaml carries "+up<version>" (nothing
#            changes, so the bumper reports a no-op and the bump is done).
#   exit 75  go.mod is already synced but build.yaml's remoteDialerProxyVersion
#            doesn't end in "+up<version>" yet. NOT a failure: no PR is opened
#            and the reconciler retries on its next run.
#   other    a real error.
#
# Usage: wait-bump-remotedialer-proxy.sh <new-version>
#   e.g. wait-bump-remotedialer-proxy.sh v0.10.0-rc.6
#
# Required tools in PATH: yq (v4), go, cksum.
set -euo pipefail

NOT_READY=75

if [[ $# -ne 1 ]]; then
    echo "usage: $0 <new-remotedialer-proxy-version>" >&2
    exit 2
fi
NEW_VERSION="$1"
if ! echo "$NEW_VERSION" | grep -qE '^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$'; then
    echo "Error: version $NEW_VERSION must be vX.Y.Z or vX.Y.Z-rc.N" >&2
    exit 1
fi
if [[ ! -f ./build.yaml ]]; then
    echo "Error: ./build.yaml not found — run from a rancher repo root" >&2
    exit 1
fi

CURRENT=$(yq -r '.remoteDialerProxyVersion' ./build.yaml)
if [[ -z "$CURRENT" || "$CURRENT" == "null" ]]; then
    echo "Error: .remoteDialerProxyVersion missing from build.yaml" >&2
    exit 1
fi

# Sync go.mod first. go.mod pins the plain app version (vX.Y.Z[-rc.N]).
# GOFLAGS=-mod=mod lets vendored repos resolve the change; tidy keeps go.sum
# consistent.
sums() { cksum go.mod go.sum 2>/dev/null || true; }
BEFORE=$(sums)
GOFLAGS=-mod=mod go get "github.com/rancher/remotedialer-proxy@${NEW_VERSION}"
GOFLAGS=-mod=mod go mod tidy
if [[ "$(sums)" != "$BEFORE" ]]; then
    echo "wait-bump-remotedialer-proxy: bumped go.mod to ${NEW_VERSION}; build.yaml has ${CURRENT} (rancher-assets syncs it separately)"
    exit 0
fi

# go.mod is already at the version: done once rancher-assets has landed it.
if [[ "$CURRENT" == *"+up${NEW_VERSION#v}" ]]; then
    echo "wait-bump-remotedialer-proxy: go.mod and build.yaml (${CURRENT}) are at ${NEW_VERSION}"
    exit 0
fi

echo "wait-bump-remotedialer-proxy: go.mod is at ${NEW_VERSION}, waiting for rancher-assets to update build.yaml (remoteDialerProxyVersion=${CURRENT})" >&2
exit "$NOT_READY"
