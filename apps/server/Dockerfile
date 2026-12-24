# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# Debian, as every stage that builds or runs our code is. CGO_ENABLED=0 keeps
# the binaries static, so the runtime stage needs no Go libraries.
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build

WORKDIR /src
RUN mkdir /data
COPY go.mod go.sum ./
RUN go mod download
# Only the Go sources: docs, the API spec, SDKs and scripts don't invalidate the build.
COPY cmd/ cmd/
COPY internal/ internal/

# Build the static binaries natively even for a different deployment CPU.
# Media validation and bundled plugins still run on the target platform.
ARG TARGETOS
ARG TARGETARCH
ENV GOOS=$TARGETOS GOARCH=$TARGETARCH

# The tools take no release args, so a new version or build time doesn't rebuild them. The build
# cache mount keeps local rebuilds incremental; it isn't part of any layer.
# velvet-performer-identity is the performer identity backfill's maintenance tool, run with Core
# stopped (docs/operations/performer-identity-backfill.md).
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ \
      ./cmd/velvet-demo-bootstrap ./cmd/velvet-performer-identity ./cmd/velvet-scene-match-transfer

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown
ARG PACKAGE_TYPE=container
ARG SBOM_EVIDENCE=unavailable
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X github.com/Velvet-Project/velvet-server/internal/buildinfo.Version=${VERSION} -X github.com/Velvet-Project/velvet-server/internal/buildinfo.Commit=${COMMIT} -X github.com/Velvet-Project/velvet-server/internal/buildinfo.BuiltAt=${BUILT_AT} -X github.com/Velvet-Project/velvet-server/internal/buildinfo.PackageType=${PACKAGE_TYPE} -X github.com/Velvet-Project/velvet-server/internal/buildinfo.SBOMEvidence=${SBOM_EVIDENCE}" \
    -o /out/velvet-server ./cmd/velvet-server

# A velvet-plugins checkout, passed with
#   --build-context velvet-plugins=<checkout>
# Without it this stage is empty and the image ships bundled-plugins/ as the
# build context holds it.
FROM scratch AS velvet-plugins

# Builds the bundled plugins (scripts/bundle-plugins.mjs) from the
# velvet-plugins checkout when one was passed.
#
# The upgrade migration moves TMDB and stash-box providers onto these
# plugins, so the production image refuses to build without both of them.
# Only a development or conformance build that is never released may opt out
# with
#   --build-arg BUNDLED_PLUGINS=optional
# and its migrated providers then report their plugin as not installed.
# The bundler builds the Go plugins and runs on Node: Debian's Go image, with
# Debian's nodejs and npm. The toolchain is its own layer, so a plugin change or a new build time
# doesn't reinstall it.
FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS plugins-toolchain
RUN apt-get update && apt-get install -y --no-install-recommends nodejs npm && \
    rm -rf /var/lib/apt/lists/*

FROM plugins-toolchain AS plugins-bundle

WORKDIR /src
COPY scripts/bundle-plugins.mjs scripts/bundle-plugins.mjs
COPY bundled-plugins/ bundled-plugins/
COPY --from=velvet-plugins / /velvet-plugins/
# A release timestamp changes the catalog, not the plugin dependencies.
RUN --mount=type=cache,target=/root/.npm \
    if [ -f /velvet-plugins/package.json ]; then \
      npm --prefix /velvet-plugins ci --ignore-scripts --no-audit --no-fund; \
    fi
ARG BUILT_AT=unknown
ARG BUNDLED_PLUGINS=required
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    if [ -f /velvet-plugins/package.json ]; then \
      released_at=$(case "$BUILT_AT" in [0-9][0-9][0-9][0-9]-*) echo "$BUILT_AT";; *) date -u +%Y-%m-%dT%H:%M:%SZ;; esac) && \
      node scripts/bundle-plugins.mjs /velvet-plugins --released-at "$released_at" && \
      test -f bundled-plugins/index.json; \
    fi && \
    case "$BUNDLED_PLUGINS" in \
      optional) ;; \
      required) \
        for plugin in '"app.velvetproject.metadata.tmdb"' '"app.velvetproject.metadata.stashbox"' '"app.velvetproject.metadata.timestamp-trade"' '"app.velvetproject.metadata.babepedia"' '"app.velvetproject.metadata.boobpedia"'; do \
          grep -qF "$plugin" bundled-plugins/index.json 2>/dev/null || { \
            echo "The production image must bundle the first-party plugins but $plugin is missing." >&2; \
            echo "Pass --build-context velvet-plugins=<velvet-plugins checkout>, or --build-arg BUNDLED_PLUGINS=optional for a build that is never released." >&2; \
            exit 1; }; \
        done ;; \
      *) echo "BUNDLED_PLUGINS must be required or optional" >&2; exit 1 ;; \
    esac

# The media and runtime base, built and published from Velvet-Project/velvet-base: distroless
# Debian 13, the pinned FFmpeg at /opt/velvet-media/bin, the GPU runtimes it opens (Mesa's VA-API
# drivers; on amd64 Intel's iHD driver and VPL runtime built from source) with their license
# notices, dpkg records and /usr/share/velvet records, and the nonroot user 65532. NVIDIA's and
# AMD's AMF runtimes come from the host. Pinned by tag and multi-architecture index digest; Renovate
# proposes bumps. A local base is passed with
#   --build-context velvet-base=docker-image://velvet-base:local
# or, on a docker-container builder, --build-context velvet-base=oci-layout://<OCI layout dir>.
# Change the tag and digest here and in scripts/deps/third-party-images.txt together.
FROM ghcr.io/velvet-project/velvet-base:2026.12.12@sha256:7f6058d16b8cb6f8f6e2c7bb1b86f152d4b6f5d624ccdd404fd1834955c9b5fe AS velvet-base

# The image's root filesystem, before its closure is checked: the base plus the server's own
# license texts and static binaries.
FROM velvet-base AS runtime-rootfs
COPY LICENSE /usr/share/licenses/velvet-server/AGPL-3.0-only.txt
COPY LICENSING.md /usr/share/licenses/velvet-server/LICENSING.md
COPY --chown=65532:65532 --from=build /data /data
COPY --link --from=build /out/velvet-performer-identity /velvet-performer-identity
COPY --link --from=build /out/velvet-scene-match-transfer /velvet-scene-match-transfer
# Last: it changes most often.
COPY --link --from=build /out/velvet-server /velvet-server

# Checks the root filesystem from outside, since it has no shell: Debian holds it at /rootfs.
# The base's FFmpeg must be the one this server's code and tests expect: its lock must match
# internal/buildinfo/ffmpeg.lock.json (Stash parity, which only this repository proves, aside), so
# a base bump cannot change FFmpeg silently. scripts/check-rootfs.sh then runs the image's own
# dynamic linker on every ELF file in it, the Velvet binaries included, and fails on a shell, apt
# or dpkg, or a package without its notice; the base's FFmpeg must run as the image's user. The
# image then ships this lock, Stash parity records included, in place of the base's copy.
FROM debian:trixie-slim@sha256:a29215f6a35e51e22adffa17f89e9d2ef06214e64a2bad10d765c46aea49f11f AS runtime-check
RUN apt-get update && apt-get install -y --no-install-recommends binutils jq && rm -rf /var/lib/apt/lists/*
COPY internal/buildinfo/ffmpeg.lock.json /tmp/ffmpeg.lock.json
COPY scripts/check-rootfs.sh /usr/local/bin/check-rootfs
# The root filesystem is bind-mounted read-only, not copied: no rootfs-sized layer per build.
RUN --mount=type=bind,from=runtime-rootfs,target=/rootfs \
    pins='del(.artifacts[].stashParity)' && \
    jq -S "$pins" /tmp/ffmpeg.lock.json > /tmp/expected.json && \
    jq -S "$pins" /rootfs/usr/share/velvet/ffmpeg.lock.json > /tmp/base.json && \
    { cmp -s /tmp/expected.json /tmp/base.json || { \
      echo "velvet-base ships another FFmpeg than internal/buildinfo/ffmpeg.lock.json pins:" >&2; \
      diff /tmp/expected.json /tmp/base.json >&2; exit 1; }; } && \
    check-rootfs /rootfs /out && \
    install -m 0644 /tmp/ffmpeg.lock.json /out/usr/share/velvet/ffmpeg.lock.json && \
    chroot --userspec=65532:65532 /rootfs /usr/bin/nice -n 19 /usr/bin/ionice -c 3 -t /opt/velvet-media/bin/ffmpeg -hide_banner -version | \
      grep -q "^ffmpeg version $(jq -r .version /tmp/ffmpeg.lock.json)"

# The checked root filesystem with the closure report and lock the check wrote. Copying the check's
# output makes every build of this stage run the checks above.
FROM runtime-rootfs AS runtime-base
COPY --from=runtime-check /out/ /

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown
LABEL org.opencontainers.image.title="Velvet Server" \
      org.opencontainers.image.description="Self-hosted Velvet media server" \
      org.opencontainers.image.source="https://github.com/Velvet-Project/velvet" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILT_AT}" \
      org.opencontainers.image.licenses="AGPL-3.0-only AND GPL-3.0-or-later"

USER 65532:65532
ENV VELVET_HTTP_ADDR=:8080 \
    VELVET_DATABASE_DRIVER=postgres \
    VELVET_DATABASE_DSN="host=postgres port=5432 user=velvet dbname=velvet sslmode=disable" \
    VELVET_FFPROBE_PATH=/opt/velvet-media/bin/ffprobe \
    VELVET_FFMPEG_PATH=/opt/velvet-media/bin/ffmpeg \
    LIBVA_DRIVERS_PATH=/opt/velvet-media/dri \
    VELVET_GENERATED_ASSET_DIR=/data/generated \
    VELVET_EXTENSION_DIR=/data/extensions \
    VELVET_BACKUP_DIR=/data/backups \
    VELVET_MANAGED_MEDIA_ROOT=/data/velvet \
    VELVET_RUNTIME_DIR=/tmp \
    VELVET_GENERATED_ASSET_TIMEOUT=30s \
    VELVET_GENERATED_TRANSCODE_TIMEOUT=6h
EXPOSE 8080
VOLUME ["/data"]
STOPSIGNAL SIGTERM
# Allow the server's migration deadline on large upgrades. The first
# successful readiness probe ends the grace period immediately.
HEALTHCHECK --interval=10s --timeout=5s --start-period=10m --retries=5 \
  CMD ["/velvet-server", "healthcheck", "http://127.0.0.1:8080/readyz"]

FROM runtime-base AS demo

LABEL org.opencontainers.image.description="Isolated Velvet public demo server" \
      org.velvet-project.deployment-mode="demo" \
      org.velvet-project.telemetry-policy="disabled" \
      org.velvet-project.distribution-policy="local-conformance-only"
COPY --link --from=build /out/velvet-demo-bootstrap /velvet-demo-bootstrap
COPY demo/corpus/manifest.json /usr/share/velvet/demo/manifest.json
ENV VELVET_DEPLOYMENT_MODE=demo \
    VELVET_DEMO_DATA_ROOT=/data \
    VELVET_DATABASE_DRIVER=postgres \
    VELVET_DATABASE_DSN="host=/data/instance/postgres dbname=velvet_demo user=velvet_demo sslmode=disable" \
    VELVET_DEMO_CORPUS_MANIFEST=/usr/share/velvet/demo/manifest.json \
    VELVET_DEMO_CORPUS_ROOT=/media/demo
ENTRYPOINT ["/velvet-demo-bootstrap"]
CMD ["serve"]

FROM runtime-base AS production

LABEL org.velvet-project.deployment-mode="production" \
      org.velvet-project.distribution-policy="signed-release"
# Plugins built by scripts/bundle-plugins.mjs in the plugins-bundle stage,
# which fails unless the bundle carries both first-party metadata plugins or
# the build opted out (then without an index.json the server offers no
# bundled source).
COPY --link --from=plugins-bundle /src/bundled-plugins/ /usr/share/velvet/plugins/
ENV VELVET_BUNDLED_PLUGINS_DIR=/usr/share/velvet/plugins
ENTRYPOINT ["/velvet-server"]
