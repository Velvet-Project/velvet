#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <velvet-server-image> <output-directory>" >&2
  exit 64
fi

server_source=$1
output_directory=$2
# Defaults match the multi-architecture index digests pinned in compose.yaml.
postgres_source=${VELVET_POSTGRES_IMAGE:-postgres:17-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325}
valkey_source=${VELVET_VALKEY_IMAGE:-valkey/valkey:8-alpine@sha256:bed06242130285d540e3ab29a3a4128b72a05aeef0753d89320d5c1bd9a3998f}
init_source=${VELVET_INIT_IMAGE:-alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e}
# Whatever the environment set them to (an old .env with a bare tag, say), the service images must
# be exactly ones the release gate scans (scripts/deps/third-party-images.txt): exit 2 here, before
# anything is inspected, tagged or saved.
require_listed=$(dirname -- "$0")/../../../scripts/deps/require-listed-images.sh
if [ ! -f "$require_listed" ]; then
  echo "$0: no scripts/deps/require-listed-images.sh beside this checkout; run it from the monorepo, which holds the scanned image list" >&2
  exit 2
fi
sh "$require_listed" \
  VELVET_POSTGRES_IMAGE "$postgres_source" VELVET_VALKEY_IMAGE "$valkey_source" VELVET_INIT_IMAGE "$init_source"
# The bundle is architecture-specific: only the server's platform is present locally for each
# multi-architecture service image, and `docker save` must be told which one to export.
platform=${VELVET_TARGET_PLATFORM:-linux/$(docker version --format '{{.Server.Arch}}')}

# `docker load` cannot restore a digest-only name, so each image is saved under its plain tag and
# images.env selects that tag. The pinned source references are recorded in images.env.
bundle_reference() {
  reference=${1%@sha256:*}
  case "${reference##*/}" in
    *:*) printf '%s\n' "$reference" ;;
    *) echo "$1 must include a tag so the loaded image can be selected" >&2; exit 64 ;;
  esac
}

for image in "$server_source" "$postgres_source" "$valkey_source" "$init_source"; do
  docker image inspect "$image" >/dev/null
done
server_image=$(bundle_reference "$server_source")
postgres_image=$(bundle_reference "$postgres_source")
valkey_image=$(bundle_reference "$valkey_source")
init_image=$(bundle_reference "$init_source")
retag() { test "$1" = "$2" || docker tag "$1" "$2"; }
retag "$server_source" "$server_image"
retag "$postgres_source" "$postgres_image"
retag "$valkey_source" "$valkey_image"
retag "$init_source" "$init_image"

mkdir -p "$output_directory"
# Docker CLIs before 28 (Debian's) have no `save --platform`; their daemons then hold one platform.
platform_flag="--platform $platform"
case "$(docker save --help 2>&1)" in
*--platform* | "") ;;
*) platform_flag= ;;
esac
# shellcheck disable=SC2086
docker save $platform_flag --output "$output_directory/images.tar" \
  "$server_image" "$postgres_image" "$valkey_image" "$init_image"
cp compose.yaml compose.offline.yaml compose.rootless.yaml .env.example docs/deployment.md "$output_directory/"

cat > "$output_directory/images.env" <<EOF
# Images in images.tar ($platform), saved from these pinned sources:
#   $server_source
#   $postgres_source
#   $valkey_source
#   $init_source
VELVET_SERVER_IMAGE=$server_image
VELVET_POSTGRES_IMAGE=$postgres_image
VELVET_VALKEY_IMAGE=$valkey_image
VELVET_INIT_IMAGE=$init_image
EOF

(
  cd "$output_directory"
  sha256sum images.tar images.env compose.yaml compose.offline.yaml compose.rootless.yaml .env.example deployment.md > SHA256SUMS
)

echo "offline bundle created at $output_directory"
