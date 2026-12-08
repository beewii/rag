#!/usr/bin/env bash
# Proves that check-pluginsdk.sh refuses a plugin importing a root package
# other than the SDK, here from tests behind the integration tag and cgo.
set -euo pipefail

export GOWORK=off
fixture="scripts/testdata/forbidden-plugin"
root_module="$(go list -m)"

if output="$(./scripts/check-pluginsdk.sh "$fixture" 2>&1)"; then
    echo "check-pluginsdk.sh accepted $fixture" >&2
    exit 1
fi
for package in internal/i18n internal/core/search/domain; do
    want="$fixture must build against the plugin SDK only: $root_module/$package"
    if ! grep -qxF "$want" <<< "$output"; then
        echo "check-pluginsdk.sh did not report: $want" >&2
        echo "$output" >&2
        exit 1
    fi
done
