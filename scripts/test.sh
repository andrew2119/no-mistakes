#!/usr/bin/env bash
# Authoritative unit/integration test entrypoint (`make test`).
#
# It exists so the suite has ONE place that establishes the credential
# pre-guard before `go test` starts. The per-package contract in
# internal/testenv is what actually isolates each test binary; this wrapper
# makes sure nothing in the toolchain tree ever saw a real token either.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

# shellcheck source=scripts/hermetic-env.sh
source "$ROOT/scripts/hermetic-env.sh"

if [[ "$#" -eq 0 ]]; then
  set -- -race ./...
fi

exec go test "$@"
