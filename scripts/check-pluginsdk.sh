#!/usr/bin/env bash
# Enforces the boundary, versions, license headers and neutral generated code
# of the plugin SDK, a nested Apache-2.0 module inside the AGPL repository,
# and that bundled plugins build against the SDK only.
set -euo pipefail

sdk_dir="pkg/pluginsdk"
header="// SPDX-License-Identifier: Apache-2.0"
export GOWORK=off
failed=0

root_module="$(go list -m)"
sdk_module="$(cd "$sdk_dir" && go list -m)"

# 1. The SDK depends on no package of the root module outside the SDK.
if ! dependencies="$(cd "$sdk_dir" && go list -deps -test ./... 2>&1)"; then
    echo "$sdk_dir: go list failed, the SDK must build on its own:" >&2
    echo "$dependencies" >&2
    failed=1
else
    while IFS= read -r package; do
        package="${package%% *}"
        package="${package%.test}"
        if [[ "$package" == "$root_module/"* && "$package" != "$sdk_module" && "$package" != "$sdk_module/"* ]]; then
            echo "$sdk_dir must not depend on a root module package: $package" >&2
            failed=1
        fi
    done <<< "$dependencies"
fi

# 1b. Every bundled plugin builds against the SDK only, like a private one
# built outside this repository: no root module package outside the SDK and
# its own directory, tests included, so no plugin imports another. Third-party
# modules stay allowed. The listing covers Linux and this machine's system,
# with and without cgo and the integration tag, so a file behind one of these
# constraints, such as a test make test-integration runs, is not missed.
# Arguments name other plugin directories to check instead, as
# scripts/test-check-pluginsdk.sh does with its fixture.
if (($#)); then
    plugin_dirs=("$@")
else
    plugin_dirs=(plugins/*/)
fi
plugin_systems="linux"
[[ "$(go env GOOS)" == linux ]] || plugin_systems="linux $(go env GOOS)"
for plugin_dir in "${plugin_dirs[@]}"; do
    [[ -d "$plugin_dir" ]] || continue
    plugin_dir="${plugin_dir%/}"
    plugin_package="$root_module/$plugin_dir"
    dependencies=""
    for system in $plugin_systems; do
        for cgo in 0 1; do
            for tags in "" integration; do
                if ! listed="$(CGO_ENABLED=$cgo GOOS="$system" go list -tags "$tags" -deps -test "./$plugin_dir/..." 2>&1)"; then
                    echo "$plugin_dir: go list failed for $system (cgo=$cgo, tags=$tags):" >&2
                    echo "$listed" >&2
                    failed=1
                fi
                dependencies+="$listed"$'\n'
            done
        done
    done
    while IFS= read -r package; do
        package="${package%% *}"
        package="${package%.test}"
        if [[ "$package" == "$root_module/"* && "$package" != "$sdk_module" && "$package" != "$sdk_module/"* && "$package" != "$plugin_package" && "$package" != "${plugin_package}_test" && "$package" != "$plugin_package/"* ]]; then
            echo "$plugin_dir must build against the plugin SDK only: $package" >&2
            failed=1
        fi
    done <<< "$dependencies"
done

# 2. The SDK and the root agree on the Go version and the plugin stack.
root_go="$(go mod edit -json | sed -n 's/^\t"Go": "\(.*\)",$/\1/p')"
sdk_go="$(cd "$sdk_dir" && go mod edit -json | sed -n 's/^\t"Go": "\(.*\)",$/\1/p')"
if [[ "$root_go" != "$sdk_go" ]]; then
    echo "$sdk_dir/go.mod declares go $sdk_go, the root declares go $root_go" >&2
    failed=1
fi
for dependency in github.com/hashicorp/go-plugin google.golang.org/grpc google.golang.org/protobuf; do
    sdk_version="$(cd "$sdk_dir" && go list -m -e -f '{{if not .Error}}{{.Version}}{{end}}' "$dependency")"
    root_version="$(go list -m -e -f '{{if not .Error}}{{.Version}}{{end}}' "$dependency")"
    # The root selects these modules once it imports the SDK or a tool needs them.
    if [[ -n "$sdk_version" && -n "$root_version" && "$sdk_version" != "$root_version" ]]; then
        echo "$dependency is $sdk_version in $sdk_dir and $root_version in the root" >&2
        failed=1
    fi
done

files=()
while IFS= read -r -d '' file; do
    files+=("$file")
done < <(git ls-files -z --cached --others --exclude-standard)

for file in "${files[@]}"; do
    [[ -f "$file" ]] || continue
    case "$file" in
    "$sdk_dir"/*.pb.go)
        # 5. Generated code names no module path, so it stays identical in
        # every renamed project; the import path comes from buf.gen.yaml.
        code="$(grep -v '^[[:space:]]*//' "$file" || true)"
        if [[ "$code" == *"$root_module"* ]]; then
            echo "$file contains the module path $root_module outside a comment" >&2
            failed=1
        fi
        ;;
    "$sdk_dir"/*.proto)
        # File options such as go_package would embed product identity in
        # the descriptor of the generated code.
        # Remove comments in one pass, in source order, so neither kind can
        # hide the other, then look for the option keyword.
        statements="$(awk '
            {
                line = $0; out = ""
                while (line != "") {
                    if (block) {
                        end = index(line, "*/")
                        if (end == 0) { line = ""; break }
                        line = substr(line, end + 2); block = 0; out = out " "
                        continue
                    }
                    open = index(line, "/*"); slash = index(line, "//")
                    if (slash > 0 && (open == 0 || slash < open)) { out = out substr(line, 1, slash - 1); break }
                    if (open > 0) { out = out substr(line, 1, open - 1); line = substr(line, open + 2); block = 1; continue }
                    out = out line; line = ""
                }
                printf "%s ", out
            }' "$file")"
        if grep -qwE 'option' <<< "$statements"; then
            echo "$file must not declare options; buf.gen.yaml maps the import path" >&2
            failed=1
        fi
        ;;&
    "$sdk_dir"/*.go | "$sdk_dir"/*.proto)
        # 3. Every hand-written SDK source starts with the Apache-2.0 SPDX header.
        if [[ "$(head -n 1 "$file")" != "$header" ]]; then
            echo "$file must start with: $header" >&2
            failed=1
        fi
        ;;
    "$sdk_dir"/*) ;;
    *)
        # 4. No file outside the SDK carries an SPDX header: the core relies
        # on LICENSE.md. Only the leading lines count, so documents may quote one.
        if head -n 5 "$file" | grep -q 'SPDX-License-Identifier'; then
            echo "$file must not carry an SPDX header outside $sdk_dir" >&2
            failed=1
        fi
        ;;
    esac
done

exit "$failed"
