#!/usr/bin/env bash
# Runs a command of the local stack with .env as it is now, so that a change
# of .env reaches the processes modd restarts: make dev loads it only once.
# A variable removed from .env keeps the value make dev started with.
set -euo pipefail
set -a
# shellcheck source=/dev/null
source ./.env
set +a
exec "$@"
