FROM node:26-trixie-slim@sha256:5adad64f9a1fca2d51972caa65983634c8a774eb300d72b20f7f2a0f60368072 AS base

WORKDIR /app

# Build dependencies for native modules while installing and building. They stay
# out of the production image, which only carries node.
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
    python3 \
    make \
    g++ \
    openssl \
    && rm -rf /var/lib/apt/lists/*

ENV CYPRESS_INSTALL_BINARY=0

FROM base AS development

# Copy package files, and the dependency patches the postinstall script applies
COPY package*.json ./
COPY patches ./patches
# Remove local-only tooling from package.json for Docker builds.
# Cypress is only needed for test runners and has been crashing during linux/arm64 image installs.
RUN perl -0pi -e 's/,\n\s*"prepare": "husky"//; s/\n\s*"cypress": "[^"]+",//' package.json

# The npm cache mount keeps reinstalls fast after a dependency change; it isn't part of any layer.
RUN --mount=type=cache,target=/root/.npm npm install --no-audit --no-fund

# Create data directory for SQLite (will be mounted as volume)
RUN mkdir -p /app/data && chmod 755 /app/data

EXPOSE 3000 3443 5173

# Build stage - using Debian-based image for compatibility with distroless final stage
FROM development AS builder

# Copy source code
COPY . .

# Generate version and update package.json
RUN node scripts/generate-version.js > /tmp/version.txt && \
    VERSION=$(cat /tmp/version.txt) && \
    node -e "const pkg=require('./package.json');pkg.version='$VERSION';require('fs').writeFileSync('./package.json',JSON.stringify(pkg,null,2));"

# Pass through Vite variables at build time from build args
ARG VITE_OIDC_AUTHORITY
ARG VITE_OIDC_CLIENT_ID
ARG VITE_DISABLE_AUTH
ARG VITE_APP_NAME
ARG VITE_OIDC_AUTO_REDIRECT

# Expose them to the build environment so Vite can inline them
ENV VITE_OIDC_AUTHORITY=${VITE_OIDC_AUTHORITY}
ENV VITE_OIDC_CLIENT_ID=${VITE_OIDC_CLIENT_ID}
ENV VITE_DISABLE_AUTH=${VITE_DISABLE_AUTH}
ENV VITE_APP_NAME=${VITE_APP_NAME}
ENV VITE_OIDC_AUTO_REDIRECT=${VITE_OIDC_AUTO_REDIRECT}

# Build the application (VITE_ variables are used at build-time)
RUN npm run build

# Production stage - aggressive optimization
FROM base AS production-deps

# Copy package files and install only production dependencies
COPY package*.json ./
# Remove the prepare and postinstall scripts before installing. Their tools are dev
# dependencies, and the patched browser packages reach the image only through dist.
RUN perl -0pi -e 's/\n\s*"postinstall": "patch-package[^"]*",//; s/,\n\s*"prepare": "husky"//' package.json
# Install production deps only. The npm cache lives in the mount, so no cache clean is needed.
RUN --mount=type=cache,target=/root/.npm \
    npm install --omit=dev --no-audit --no-fund && \
    # Aggressively clean node_modules - remove ALL non-essential files
    find /app/node_modules -type f \( \
        \( -iname "*.md" ! -iname "license*" ! -iname "licence*" ! -iname "notice*" \) -o \
        -name "*.ts" -o \
        -name "*.tsx" -o \
        -name "*.flow" -o \
        -name "*.map" -o \
        -name "*.min.js.map" -o \
        -name "*.js.map" -o \
        -name "README*" -o \
        -name "readme*" -o \
        -name "CHANGELOG*" -o \
        -name "changelog*" -o \
        -name "CHANGES*" -o \
        -name "HISTORY*" -o \
        -name ".npmignore" -o \
        -name ".eslint*" -o \
        -name ".prettier*" -o \
        -name ".jshint*" -o \
        -name ".flowconfig" -o \
        -name ".documentup.json" -o \
        -name ".yarn-metadata.json" -o \
        -name ".travis.yml" -o \
        -name "*.coffee" -o \
        -name "*.jst" -o \
        -name "*.tgz" -o \
        -name "*.swp" \
    \) -delete 2>/dev/null || true && \
    # Remove all test/example/docs directories
    find /app/node_modules -type d \( \
        -name "test" -o \
        -name "tests" -o \
        -name "__tests__" -o \
        -name "testing" -o \
        -name "example" -o \
        -name "examples" -o \
        -name "demo" -o \
        -name "demos" -o \
        -name "doc" -o \
        -name "docs" -o \
        -name "documentation" -o \
        -name ".github" -o \
        -name ".vscode" -o \
        -name ".idea" -o \
        -name "coverage" -o \
        -name ".nyc_output" -o \
        -name ".bin" \
    \) -exec rm -rf {} + 2>/dev/null || true && \
    # Remove source files when we have the compiled version
    find /app/node_modules -name "*.min.js" -exec sh -c 'rm -f "${1%.min.js}.js" 2>/dev/null || true' _ {} \;

# Distroless has no shell to create these, so they are made here: /plugins for
# mounted optional plugins, and a node on PATH because distroless installs it at
# /nodejs/bin/node while health checks and smoke scripts call plain `node`.
FROM base AS production-layout
RUN mkdir -p /out/plugins /out/bin && chown 1000:1000 /out/plugins && \
    ln -s /nodejs/bin/node /out/bin/node

# Final stage - node and the built app only: no shell, npm, or package manager.
# Debian 13 underneath, so native modules built in production-deps load as-is.
FROM gcr.io/distroless/nodejs26-debian13@sha256:13e3ac17e2911d238622fea7808a7a161ba6b33a41e542ded6e399387e1dbc84 AS production

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown
LABEL org.opencontainers.image.title="Velvet Web" \
      org.opencontainers.image.description="Velvet browser and protocol gateway" \
      org.opencontainers.image.source="https://github.com/Velvet-Project/velvet" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILT_AT}" \
      org.opencontainers.image.licenses="AGPL-3.0-only"

WORKDIR /app

# The production auth-disable safeguard keys off NODE_ENV. This image does not
# otherwise set it, so bind it here rather than relying on the runtime environment.
ENV NODE_ENV=production

# UID 1000 matches the node user of earlier images, which owns existing data volumes.
COPY --from=production-layout /out/bin/ /usr/local/bin/
COPY --from=production-layout --chown=1000:1000 /out/plugins /plugins
COPY --from=production-deps --chown=1000:1000 /app/node_modules ./node_modules
COPY --from=builder --chown=1000:1000 /app/dist ./dist
COPY --from=builder --chown=1000:1000 /app/src ./src
COPY --from=builder --chown=1000:1000 /app/package.json ./
COPY --chown=1000:1000 scripts/plugin-startup.mjs ./scripts/plugin-startup.mjs
COPY --chown=1000:1000 scripts/start-server.mjs ./scripts/start-server.mjs

# Create data directory for SQLite with proper permissions
# The volume mount will overlay this, but the directory needs to exist
COPY --from=builder --chown=1000:1000 /app/data ./data

USER 1000:1000

# Runtime environment variables are provided via Docker runtime (compose env or .env)

# Expose port
EXPOSE 3000 3443

# Start the server (the image entrypoint is node)
CMD ["scripts/start-server.mjs"]
