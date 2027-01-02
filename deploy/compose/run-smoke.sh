#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../.." && pwd)
# Never mount a customer's media tree in the disposable fixture deployment.
: "${SMOKE_FIXTURE_MEDIA_PATH:?Set SMOKE_FIXTURE_MEDIA_PATH to a dedicated synthetic-media directory}"
test -d "$SMOKE_FIXTURE_MEDIA_PATH"
test -f "$SMOKE_FIXTURE_MEDIA_PATH/.velvet-smoke-fixture"
node --test "$SCRIPT_DIR/smoke.test.mjs"
(cd "$REPO_ROOT/apps/server" && go test -p=1 ./internal/jobs ./internal/metadata -run 'TestRecovery|TestStashBoxSceneSearch|TestGalleryImportFailureDoesNotDiscardMatchedMetadata' -count=1)
# The stack below has data folders of its own, so the ones in .env need not exist.
"$SCRIPT_DIR/preflight.sh" --settings-only
SMOKE_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/velvet-smoke.XXXXXX")
SMOKE_ENV="$SMOKE_ROOT/smoke.env"
PROJECT="velvet-smoke-$$"
trap 'compose down -v --remove-orphans >/dev/null 2>&1 || true; rm -rf "$SMOKE_ROOT"' EXIT INT TERM
{
  echo "VELVET_DATA_PATH=$SMOKE_ROOT/data"
  echo "VELVET_WEB_PORT=0"
  # The fixture joins no proxy network and smoke.mjs calls 127.0.0.1:3000 inside Web.
  echo "VELVET_WEB_HOST=0.0.0.0"
  echo "VELVET_MEDIA_PATH=$SMOKE_FIXTURE_MEDIA_PATH"
  # The disposable fixture publishes no port and joins no proxy, and smoke.mjs runs inside Web
  # without a session: it opts in to sign-in off explicitly, whatever .env says.
  echo "VELVET_DISABLE_AUTH=true"
} > "$SMOKE_ENV"
# Locally built images (release.env) when there are any, the published ones otherwise.
RELEASE_ENV=/dev/null
test ! -f "$SCRIPT_DIR/release.env" || RELEASE_ENV="$SCRIPT_DIR/release.env"
compose() {
  VELVET_DATA_PATH="$SMOKE_ROOT/data" VELVET_MEDIA_PATH="$SMOKE_FIXTURE_MEDIA_PATH" VELVET_WEB_PORT=0 VELVET_WEB_HOST=0.0.0.0 \
    VELVET_DISABLE_AUTH=true \
    docker compose --project-name "$PROJECT" --env-file "$SCRIPT_DIR/.env" --env-file "$RELEASE_ENV" --env-file "$SMOKE_ENV" -f "$SCRIPT_DIR/compose.yaml" -f "$SCRIPT_DIR/compose.smoke.yaml" "$@"
}
# Compose creates no data folder, so make the disposable ones here.
mkdir -p "$SMOKE_ROOT/data/postgres" "$SMOKE_ROOT/data/valkey" "$SMOKE_ROOT/data/web"
compose run --rm -T --no-deps data-init
compose up -d --wait
result=$(compose exec -T -e SMOKE_FIXTURE_MODE=isolated -e SMOKE_FIXTURE_ACK=disposable-database-and-media velvet-web node /opt/velvet-smoke/smoke.mjs)
library_id=$(printf '%s' "$result" | node -e "let s='';process.stdin.on('data',d=>s+=d).on('end',()=>console.log(JSON.parse(s.trim().split('\n').pop()).libraryId))")
scene_id=$(printf '%s' "$result" | node -e "let s='';process.stdin.on('data',d=>s+=d).on('end',()=>console.log(JSON.parse(s.trim().split('\n').pop()).sceneId))")
compose run --rm -T velvet-server backup create "$library_id"
compose restart velvet-server velvet-web
compose up -d --wait
compose exec -T -e SMOKE_FIXTURE_MODE=isolated -e SMOKE_FIXTURE_ACK=disposable-database-and-media -e SMOKE_FIXTURE_RESUME=true -e SMOKE_FIXTURE_PREVIOUS_RESULT="$result" velvet-web node /opt/velvet-smoke/smoke.mjs
compose exec -T -e SMOKE_VERIFY_ONLY=true -e SMOKE_SCENE_ID="$scene_id" -e SMOKE_LIBRARY_ID="$library_id" velvet-web node /opt/velvet-smoke/smoke.mjs
echo "Fixture automatic artwork, clean-install, scan, media delivery, backup, restart, unchanged-rescan deduplication, and read-only persistence smoke passed."
