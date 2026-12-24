# The tools `make deps-report` and `make scan-images` run in (scripts/deps/README.md): the
# digest-pinned Debian Node image the development check uses, git (Renovate needs it), curl
# (scripts/trivy.sh fetches the pinned, checksum-verified Trivy release), and Renovate installed
# from renovate/package-lock.json, so every package in it is pinned by its integrity hash.
# Install scripts stay off: Renovate falls back from its optional native regex engine.
FROM node:26-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e

# These three Debian packages are not pinned, as in the repository's other Debian images: there is
# no snapshot mirror or version pin to follow, and trixie's security updates are what this image
# should get. apt verifies each package against Debian's signed archive. Nothing they hold is
# trusted for a result: Trivy's archive is checked against its pinned SHA-256 (scripts/trivy.sh),
# and Renovate's packages against package-lock.json. The image is rebuilt only when this file or
# the lockfile changes (its tag is their hash).
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl git \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /opt/velvet-renovate
COPY renovate/package.json renovate/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund && npm cache clean --force
ENV PATH=/opt/velvet-renovate/node_modules/.bin:$PATH
