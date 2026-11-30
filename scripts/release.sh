#!/usr/bin/env bash
# Tags a release of the application and of its plugin SDK on the commit of
# origin/main, then pushes both tags. The application tag starts the release
# workflow, which publishes the image.
set -euo pipefail

sdk_dir="pkg/pluginsdk"
semver='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$'
stable='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

fail() {
    echo "release: $*" >&2
    exit 1
}

module_path() {
    awk '$1 == "module" { print $2; exit }' "$1"
}

[ $# -eq 1 ] || fail "usage: $0 patch|minor|major|vX.Y.Z[-prerelease]"
request="$1"

cd "$(git rev-parse --show-toplevel)"

[ "$(git branch --show-current)" = main ] || fail "check out main first"
git diff --quiet && git diff --cached --quiet || fail "commit or stash the changes to tracked files first"
git fetch --quiet origin main --tags
[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || fail "main and origin/main differ: pull or push first"

latest="$(git tag --list 'v*' | grep -E "$stable" | sort -V | tail -n 1 || true)"
IFS=. read -r major minor patch <<<"${latest:-v0.0.0}"
major="${major#v}"

case "$request" in
    patch) version="v$major.$minor.$((patch + 1))" ;;
    minor) version="v$major.$((minor + 1)).0" ;;
    major) version="v$((major + 1)).0.0" ;;
    *)
        [[ "$request" =~ $semver ]] || fail "$request is neither patch, minor, major nor a vX.Y.Z[-prerelease] version"
        version="$request"
        ;;
esac

[[ "$version" =~ $semver ]]
target_core="${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.${BASH_REMATCH[3]}"
target_major="${BASH_REMATCH[1]}"
prerelease="${BASH_REMATCH[4]}"

# A release core must exceed the latest stable release; prereleases of one
# core must also follow each other.
if [ -n "$latest" ]; then
    latest_core="${latest#v}"
    if [ "$target_core" = "$latest_core" ] || [ "$(printf '%s\n%s\n' "$latest_core" "$target_core" | sort -V | tail -n 1)" != "$target_core" ]; then
        fail "$version must be greater than the latest release $latest"
    fi
fi
if [ -n "$prerelease" ]; then
    last_pre="$(git tag --list "v$target_core-*" | sort -V | tail -n 1)"
    if [ -n "$last_pre" ] && [ "$(printf '%s\n%s\n' "$last_pre" "$version" | sort -V | tail -n 1)" != "$version" ]; then
        fail "$version must be greater than the prerelease $last_pre"
    fi
fi

# Go resolves a v2+ tag only for a module path ending in its major version.
sdk_module="$(module_path "$sdk_dir/go.mod")"
if [ "$target_major" -ge 2 ] && [ "${sdk_module##*/}" != "v$target_major" ]; then
    fail "$sdk_module has no /v$target_major suffix, so Go cannot use the tag $sdk_dir/$version"
fi

app_tag="$version"
sdk_tag="$sdk_dir/$version"
for tag in "$app_tag" "$sdk_tag"; do
    git rev-parse --quiet --verify "refs/tags/$tag" >/dev/null && fail "tag $tag already exists"
done
[ -z "$(git ls-remote --tags origin "refs/tags/$app_tag" "refs/tags/$sdk_tag")" ] || fail "tag $app_tag or $sdk_tag already exists on origin"

app="$(module_path go.mod)"
app="${app##*/}"
commit="$(git rev-parse --short HEAD)"

echo "Latest release: ${latest:-none}"
echo "Commit:         $commit $(git log -1 --format=%s HEAD)"
echo "Tags:           $app_tag $sdk_tag"
if [ "${RELEASE_YES:-}" != 1 ]; then
    answer=""
    read -r -p "Push $app_tag and $sdk_tag to origin? [y/N] " answer || true
    [[ "$answer" =~ ^[Yy]$ ]] || fail "aborted, no tag created"
fi

git tag -a "$app_tag" -m "$app $version"
git tag -a "$sdk_tag" -m "$app plugin SDK $version"
if ! git push --atomic origin "refs/tags/$app_tag" "refs/tags/$sdk_tag"; then
    git tag -d "$app_tag" "$sdk_tag" >/dev/null
    fail "push failed, local tags removed"
fi

echo "Pushed $app_tag and $sdk_tag: the release workflow now publishes the image."
