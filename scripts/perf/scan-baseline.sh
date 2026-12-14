#!/bin/sh
# Scan and fingerprint timing baseline for apps/server.
#
# Runs cmd/velvet-scan-baseline against a generated fixture library on
# PostgreSQL, the only database Core supports, and writes a JSON result under
# .tmp/scan-baseline/. No customer media is read; every fixture is generated
# with FFmpeg.
#
# PostgreSQL: when VELVET_TEST_POSTGRES_ADMIN_DSN is unset and Docker is
# available, a disposable PostgreSQL 18 container is started for the run
# and removed afterwards. Set VELVET_SCAN_BASELINE_POSTGRES=none to prevent
# that; the harness then needs VELVET_TEST_POSTGRES_ADMIN_DSN.
#
# Usage: scripts/perf/scan-baseline.sh [harness flags]
#   e.g. scripts/perf/scan-baseline.sh -compare .tmp/scan-baseline/<earlier>.json
#   See apps/server/docs/scan-timing-baseline.md for every flag and metric.
#
# Requires: POSIX sh, Go, FFmpeg and FFprobe; Docker for automatic PostgreSQL.
set -eu

# shellcheck disable=SC1007 # CDPATH= is an intentional empty assignment
repository_root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
server_root="$repository_root/apps/server"
container=""

# shellcheck disable=SC2329 # invoked by the traps below
cleanup() {
  if [ -n "$container" ]; then
    docker rm -f "$container" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT
trap 'cleanup; exit 130' INT TERM

if [ -z "${VELVET_TEST_POSTGRES_ADMIN_DSN:-}" ] && [ "${VELVET_SCAN_BASELINE_POSTGRES:-docker}" = docker ] &&
  command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
  container="velvet-scan-baseline-$$"
  echo "scan-baseline: starting disposable PostgreSQL ($container)" >&2
  docker run -d --rm --name "$container" \
    -e POSTGRES_USER=velvet -e POSTGRES_PASSWORD=scan-baseline -e POSTGRES_DB=velvet \
    -p 127.0.0.1::5432 postgres:18.7-trixie@sha256:64c8b0d31e4ab6ea665e8426ea406a94bf52de3c05b3a4a8bf713704eefa9328 >/dev/null
  # The entrypoint's initialization server listens on the socket only, so a
  # TCP readiness check passes only once the real server is up.
  attempts=0
  until docker exec "$container" pg_isready -q -h 127.0.0.1 -U velvet >/dev/null 2>&1; do
    attempts=$((attempts + 1))
    if [ "$attempts" -gt 60 ]; then
      echo "scan-baseline: PostgreSQL did not become ready" >&2
      exit 1
    fi
    sleep 1
  done
  port=$(docker port "$container" 5432/tcp | head -n 1 | sed 's/.*://')
  VELVET_TEST_POSTGRES_ADMIN_DSN="postgres://velvet:scan-baseline@127.0.0.1:$port/velvet?sslmode=disable"
  export VELVET_TEST_POSTGRES_ADMIN_DSN
fi

# Relative path flags (-out, -compare, ...) mean the caller's directory.
VELVET_SCAN_BASELINE_CALLER_DIR=$(pwd)
export VELVET_SCAN_BASELINE_CALLER_DIR
cd "$server_root"
status=0
go run ./cmd/velvet-scan-baseline "$@" || status=$?
exit "$status"
