#!/usr/bin/env bash
set -euo pipefail

repository_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repository_root"
export GOCACHE="${GOCACHE:-$repository_root/.tmp/go-build}"
exec go run ./scripts/rename "$@"
