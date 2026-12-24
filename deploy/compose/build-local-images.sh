#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../.." && pwd)
SERVER_REPO="$REPO_ROOT/apps/server"
WEB_REPO="$REPO_ROOT/apps/web"
test -f "$SERVER_REPO/Dockerfile" || { echo "apps/server is missing" >&2; exit 1; }
test -f "$WEB_REPO/Dockerfile" || { echo "apps/web is missing" >&2; exit 1; }
test -z "$(git -C "$REPO_ROOT" status --porcelain --untracked-files=normal)" || { echo "Commit monorepo changes before building exact images" >&2; exit 1; }

REVISION=$(git -C "$REPO_ROOT" rev-parse HEAD)
SHORT_REVISION=$(git -C "$REPO_ROOT" rev-parse --short=12 HEAD)
SERVER_REVISION="$REVISION"
WEB_REVISION="$REVISION"
SERVER_TAG="velvet-server:local-$SHORT_REVISION"
WEB_TAG="velvet-web:local-$SHORT_REVISION"
BUILT_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# Keep these defaults identical to the multi-architecture index digests pinned in compose.yaml.
POSTGRES_IMAGE=${VELVET_POSTGRES_IMAGE:-postgres:17-trixie@sha256:00bac32e99d4924150fa2a55aa5ae7ef0cea493b04f9484af55219ca20152a57}
VALKEY_IMAGE=${VELVET_VALKEY_IMAGE:-valkey/valkey:8-alpine@sha256:082126f460d612af52b7266ca1b20e870a2f03487c680fabd1d6c053f6d2d6b1}
INIT_IMAGE=${VELVET_INIT_IMAGE:-debian:13-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979}
TARGET_PLATFORM=${VELVET_TARGET_PLATFORM:-linux/amd64}
# Whatever the environment set them to, the service images must be exactly ones the release gate
# scans (scripts/deps/third-party-images.txt): exit 2 here, before anything is built or pulled.
sh "$REPO_ROOT/scripts/deps/require-listed-images.sh" \
  VELVET_POSTGRES_IMAGE "$POSTGRES_IMAGE" VELVET_VALKEY_IMAGE "$VALKEY_IMAGE" VELVET_INIT_IMAGE "$INIT_IMAGE"
# A SemVer version, so plugin catalogs can check minServerVersion; build
# metadata marks a local build without lowering its precedence.
BUILD_VERSION=${VELVET_BUILD_VERSION:-0.2.0-beta.1+local}
BUILD_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/velvet-build.XXXXXX")
trap 'rm -rf "$BUILD_ROOT"' EXIT INT TERM
mkdir -p "$BUILD_ROOT/server" "$BUILD_ROOT/web"
git -C "$REPO_ROOT" archive HEAD apps/server | tar -x --strip-components=2 -C "$BUILD_ROOT/server"
git -C "$REPO_ROOT" archive HEAD apps/web | tar -x --strip-components=2 -C "$BUILD_ROOT/web"
# The published server image bundles the first-party plugins, built from a
# committed velvet-plugins checkout named by VELVET_PLUGINS_REPO (by default the
# sibling checkout of this monorepo). Without one the image is built with
# BUNDLED_PLUGINS=optional: it offers no bundled plugins and everything else works.
VELVET_PLUGINS_REPO=${VELVET_PLUGINS_REPO:-$REPO_ROOT/../velvet-plugins}
mkdir -p "$BUILD_ROOT/velvet-plugins"
if [ -f "$VELVET_PLUGINS_REPO/package.json" ]; then
  test -z "$(git -C "$VELVET_PLUGINS_REPO" status --porcelain --untracked-files=normal)" || { echo "Commit velvet-plugins changes before bundling them" >&2; exit 1; }
  git -C "$VELVET_PLUGINS_REPO" archive HEAD | tar -x -C "$BUILD_ROOT/velvet-plugins"
  BUNDLED_PLUGINS=required
else
  echo "No velvet-plugins checkout at $VELVET_PLUGINS_REPO: building the server image without bundled plugins (BUNDLED_PLUGINS=optional)" >&2
  BUNDLED_PLUGINS=optional
fi

# The server starts from the velvet-base digest apps/server/Dockerfile pins. VELVET_BASE_CONTEXT
# builds it on another base instead, a BuildKit context such as docker-image://velvet-base:local.
docker buildx build --load --platform "$TARGET_PLATFORM" --provenance=false --target production --build-arg VERSION="$BUILD_VERSION" --build-arg COMMIT="$SERVER_REVISION" --build-arg BUILT_AT="$BUILT_AT" --build-arg BUNDLED_PLUGINS="$BUNDLED_PLUGINS" --build-context velvet-plugins="$BUILD_ROOT/velvet-plugins" ${VELVET_BASE_CONTEXT:+--build-context velvet-base="$VELVET_BASE_CONTEXT"} -t "$SERVER_TAG" "$BUILD_ROOT/server"
# No VITE_DISABLE_AUTH build argument: the Web image's fallback, used only when /api/config cannot
# be read, keeps sign-in on. Whether sign-in is on is the deployment's choice (VELVET_DISABLE_AUTH in
# compose.yaml), never baked into the image.
docker buildx build --load --platform "$TARGET_PLATFORM" --provenance=false --target production --build-arg VERSION="$BUILD_VERSION" --build-arg COMMIT="$WEB_REVISION" --build-arg BUILT_AT="$BUILT_AT" -t "$WEB_TAG" "$BUILD_ROOT/web"
# The release vulnerability gate (docs/ci.md): a fixable HIGH or CRITICAL vulnerability in either
# image or its lockfiles, or in a third-party image the deploy runs (scripts/deps/third-party-images.txt,
# for the target platform), an expired exception, or a scan that could not run stops the build
# here, before release.env pins the images for a deploy.
VELVET_SCAN_PLATFORM="$TARGET_PLATFORM" sh "$REPO_ROOT/scripts/deps/scan-images.sh" "$SERVER_TAG" "$WEB_TAG"
docker pull --platform "$TARGET_PLATFORM" "$POSTGRES_IMAGE"
docker pull --platform "$TARGET_PLATFORM" "$VALKEY_IMAGE"
docker pull --platform "$TARGET_PLATFORM" "$INIT_IMAGE"

TRANSFER_ARCHIVE="$BUILD_ROOT/application-images.tar"
docker image save -o "$TRANSFER_ARCHIVE" "$SERVER_TAG" "$WEB_TAG"
transfer_image_id() {
  tar -xOf "$TRANSFER_ARCHIVE" manifest.json | node -e '
    const tag = process.argv[1];
    let input = "";
    process.stdin.on("data", chunk => { input += chunk; });
    process.stdin.on("end", () => {
      // Some engines qualify local tags on export. Match only the two exact names.
      const matches = JSON.parse(input).filter(item => Array.isArray(item.RepoTags) &&
        item.RepoTags.some(name => name === tag || name === "docker.io/library/" + tag));
      const entry = matches.length === 1 ? matches[0] : undefined;
      const config = typeof entry?.Config === "string" ? entry.Config : "";
      // Docker 24 uses <digest>.json; newer OCI archives use blobs/sha256/<digest>.
      const digest = /^(?:blobs\/sha256\/([a-f0-9]{64})|([a-f0-9]{64})\.json)$/.exec(config);
      if (!digest) {
        process.stderr.write("Missing or invalid image config digest for " + tag + "\n");
        process.exit(1);
      }
      process.stdout.write("sha256:" + (digest[1] || digest[2]));
    });
  ' "$1"
}
SERVER_IMAGE_ID=$(transfer_image_id "$SERVER_TAG")
WEB_IMAGE_ID=$(transfer_image_id "$WEB_TAG")
repo_digest() {
  docker image inspect --format '{{index .RepoDigests 0}}' "$1" | sed 's/.*@//'
}
POSTGRES_IMAGE_ID=$(repo_digest "$POSTGRES_IMAGE")
VALKEY_IMAGE_ID=$(repo_digest "$VALKEY_IMAGE")
INIT_IMAGE_ID=$(repo_digest "$INIT_IMAGE")

umask 077
{
  echo "VELVET_SERVER_IMAGE=$SERVER_TAG"
  echo "VELVET_WEB_IMAGE=$WEB_TAG"
  echo "VELVET_SERVER_REVISION=$SERVER_REVISION"
  echo "VELVET_WEB_REVISION=$WEB_REVISION"
  echo "VELVET_SERVER_IMAGE_ID=$SERVER_IMAGE_ID"
  echo "VELVET_WEB_IMAGE_ID=$WEB_IMAGE_ID"
  echo "VELVET_POSTGRES_IMAGE=$POSTGRES_IMAGE"
  echo "VELVET_POSTGRES_IMAGE_ID=$POSTGRES_IMAGE_ID"
  echo "VELVET_VALKEY_IMAGE=$VALKEY_IMAGE"
  echo "VELVET_VALKEY_IMAGE_ID=$VALKEY_IMAGE_ID"
  echo "VELVET_INIT_IMAGE=$INIT_IMAGE"
  echo "VELVET_INIT_IMAGE_ID=$INIT_IMAGE_ID"
} > "$SCRIPT_DIR/release.env"
echo "Wrote exact local image pins to $SCRIPT_DIR/release.env"
