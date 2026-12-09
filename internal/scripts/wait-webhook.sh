#!/usr/bin/env bash
# wait-webhook.sh — waits for webhook to be updated in a locally checked out
# rancher/rancher repo, for the wait-webhook strategy. It never changes the
# tree.
#
# Until the chart is part of rancher/rancher itself, the rancher-assets
# automation owns webhookVersion in build.yaml, and rancher's go.mod does not
# require webhook. So there is nothing for the cascade to bump: it only has to
# know when rancher-assets has landed the new version.
#
# Outcomes (the bumper's strategy contract):
#   exit 0   build.yaml's webhookVersion already ends in "+up<version>" (the
#            chart-prefixed form, e.g. 111.0.2+up0.12.2-rc.1). Nothing changes,
#            so the bumper reports a no-op and the stage is done.
#   exit 75  not there yet. This is NOT a failure: the bumper opens no PR and
#            the reconciler retries on its next run.
#   other    a real error (bad usage, missing build.yaml, ...).
#
# Usage: wait-webhook.sh <webhook-version>
#   e.g. wait-webhook.sh v0.12.2-rc.1
#
# Required tools in PATH: yq (v4).
set -euo pipefail

NOT_READY=75

if [[ $# -ne 1 ]]; then
    echo "usage: $0 <webhook-version>" >&2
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

CURRENT=$(yq -r '.webhookVersion' ./build.yaml)
if [[ -z "$CURRENT" || "$CURRENT" == "null" ]]; then
    echo "Error: .webhookVersion missing from build.yaml" >&2
    exit 1
fi

if [[ "$CURRENT" == *"+up${NEW_VERSION#v}" ]]; then
    echo "wait-webhook: build.yaml already carries webhook ${NEW_VERSION} (${CURRENT})"
    exit 0
fi

echo "wait-webhook: build.yaml has webhookVersion=${CURRENT}, waiting for webhook ${NEW_VERSION} (rancher-assets)" >&2
exit "$NOT_READY"
