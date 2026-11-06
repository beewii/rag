#!/usr/bin/env bash
# Enforces the dependency direction of packages below internal/core.
set -euo pipefail

module="$(go list -m)"
core_root="$module/internal/core"
failed=0

while IFS= read -r package; do
    relative="${package#"$core_root"}"
    relative="${relative#/}"
    context="${relative%%/*}"
    if [[ "$package" == "$core_root" ]]; then
        context=""
    fi

    while IFS= read -r imported; do
        [[ -n "$imported" ]] || continue

        if [[ "$imported" == "$core_root/"* ]]; then
            imported_relative="${imported#"$core_root/"}"
            imported_context="${imported_relative%%/*}"
            if [[ -z "$context" || "$imported_context" != "$context" ]]; then
                echo "$package must not import another core context: $imported" >&2
                failed=1
            fi
            continue
        fi

        if [[ "$imported" == "$module/"* ]]; then
            echo "$package must not import outside its core context: $imported" >&2
            failed=1
            continue
        fi

        if [[ "$(go list -f '{{.Standard}}' "$imported")" != "true" ]]; then
            echo "$package must not import a framework or external package: $imported" >&2
            failed=1
        fi
    done < <(go list -f '{{range .Imports}}{{.}}{{"\n"}}{{end}}' "$package")
done < <(go list ./internal/core/...)

exit "$failed"
