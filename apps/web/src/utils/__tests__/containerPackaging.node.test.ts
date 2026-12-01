// @vitest-environment node

import fs from 'fs';
import path from 'path';
import { fileURLToPath } from 'url';

import { describe, expect, it } from 'vitest';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '../../..');

function readRepoFile(relativePath: string) {
  return fs.readFileSync(path.join(repoRoot, relativePath), 'utf8');
}

describe('container packaging configuration', () => {
  it('uses a single live-editing compose file', () => {
    const composeFile = readRepoFile('docker-compose.yml');

    expect(composeFile).toContain('target: development');
    expect(composeFile).toContain('./src:/app/src');
    expect(composeFile).not.toContain('caddy:');
  });

  it('does not keep a separate docker-compose.dev.yml file', () => {
    expect(fs.existsSync(path.join(repoRoot, 'docker-compose.dev.yml'))).toBe(false);
  });

  it('does not keep a Caddyfile', () => {
    expect(fs.existsSync(path.join(repoRoot, 'Caddyfile'))).toBe(false);
  });

  it('copies the server runtime tree into the production image', () => {
    const dockerfile = readRepoFile('Dockerfile');

    expect(dockerfile).toContain('COPY --from=builder --chown=1000:1000 /app/src ./src');
  });

  it('labels production images with their exact source revision', () => {
    const dockerfile = readRepoFile('Dockerfile');
    expect(dockerfile).toContain('ARG COMMIT=unknown');
    expect(dockerfile).toContain('org.opencontainers.image.revision="${COMMIT}"');
  });

  it('preserves dependency license and notice files in production images', () => {
    const dockerfile = readRepoFile('Dockerfile');
    expect(dockerfile).not.toMatch(/-name "LICENSE\*"\s+-o/);
    expect(dockerfile).not.toMatch(/-name "LICENCE\*"\s+-o/);
    expect(dockerfile).toContain('! -iname "license*"');
    expect(dockerfile).toContain('! -iname "licence*"');
    expect(dockerfile).toContain('! -iname "notice*"');
  });

  it('mounts the server runtime tree in the single compose app container', () => {
    const composeFile = readRepoFile('docker-compose.yml');

    expect(composeFile).toContain('./src:/app/src');
    expect(composeFile).not.toContain('./src/server:/app/src/server');
  });

  it('mounts deovr-request-logging.js in the single compose app container', () => {
    const composeFile = readRepoFile('docker-compose.yml');

    expect(composeFile).not.toContain('./deovr-request-logging.js:/app/deovr-request-logging');
  });

  it('defines a dedicated development target in the shared Dockerfile', () => {
    const dockerfile = readRepoFile('Dockerfile');

    expect(dockerfile).toContain('FROM base AS development');
  });

  it('uses the shared Dockerfile development target for the single compose file', () => {
    const composeFile = readRepoFile('docker-compose.yml');

    expect(composeFile).toContain('dockerfile: Dockerfile');
    expect(composeFile).toContain('target: development');
  });

  it('does not keep a separate Dockerfile.dev', () => {
    expect(fs.existsSync(path.join(repoRoot, 'Dockerfile.dev'))).toBe(false);
  });

  it('does not declare SQLite as a core application dependency', () => {
    const manifest = JSON.parse(readRepoFile('package.json'));
    const lockfile = JSON.parse(readRepoFile('package-lock.json'));

    expect(manifest.dependencies).not.toHaveProperty('better-sqlite3');
    expect(manifest.optionalDependencies || {}).not.toHaveProperty('better-sqlite3');
    expect(lockfile.packages['']).not.toHaveProperty('dependencies.better-sqlite3');
    expect(lockfile.packages['node_modules/better-sqlite3']).toBeUndefined();
  });
});
