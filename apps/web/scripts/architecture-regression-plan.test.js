import { existsSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import {
  ARCHITECTURE_DOCKER_PORT,
  architectureRegressionPlan,
  createArchitectureRegressionCommands,
  findMissingArchitecturePaths,
} from './architecture-regression-plan.js';

// Vitest runs from apps/web, the root the plan's paths are relative to.
const webRoot = process.cwd();

describe('architectureRegressionPlan', () => {
  it('keeps a focused test target for every deepened Module Interface', () => {
    expect(architectureRegressionPlan.moduleInterfaceTests.map((entry) => entry.module)).toEqual([
      'Stash Migration Bridge',
      'Headset Library',
      'User Data Plugin Host',
      'Playback Trust',
      'Mini-Player Continuity',
      'Scene Playback',
      'Desktop Browse Query',
      'Client Search Session',
    ]);
    for (const entry of architectureRegressionPlan.moduleInterfaceTests) {
      expect(entry.tests.length).toBeGreaterThan(0);
    }
  });

  it('covers root ESM Modules and route Adapters with syntax checks', () => {
    expect(architectureRegressionPlan.serverSyntaxCheckFiles).toEqual(
      expect.arrayContaining([
        'src/server/server.js',
        'src/server/stash-migration-api-bridge.js',
        'src/server/velvet-server-gateway.js',
        'src/modules/webxr/server/headset-library.js',
        'src/modules/webxr/server/deovr-protocol-routes.js',
        'src/modules/webxr/server/heresphere-protocol-routes.js',
        'src/modules/jellyfin/server/jellyfin-routes.js',
        'src/server/hls-manifest.js',
      ])
    );
  });

  it('points every listed test and syntax-check file at a file that exists', () => {
    expect(findMissingArchitecturePaths(webRoot)).toEqual([]);
  });

  it('reports listed paths that no longer exist', () => {
    const missing = findMissingArchitecturePaths(webRoot, {
      moduleInterfaceTests: [{ module: 'Gone', tests: ['src/gone.test.ts'] }],
      serverSyntaxCheckFiles: ['src/server/server.js', 'src/server/gone.js'],
    });

    expect(missing).toEqual(['src/gone.test.ts', 'src/server/gone.js']);
    expect(existsSync(`${webRoot}/src/server/server.js`)).toBe(true);
  });

  it('syntax-checks every server file, not only the first one', () => {
    const syntax = createArchitectureRegressionCommands()[1].command;

    for (const file of architectureRegressionPlan.serverSyntaxCheckFiles) {
      expect(syntax).toContain(`node --check ${file}`);
    }
  });

  it('documents the local Docker runtime path with the high-port override', () => {
    expect(ARCHITECTURE_DOCKER_PORT).toBe(15301);
    expect(architectureRegressionPlan.dockerRuntime.env).toEqual({ APP_PORT: '15301' });
    expect(architectureRegressionPlan.dockerRuntime.configCommand).toBe(
      'APP_PORT=15301 docker compose config --quiet'
    );
    expect(architectureRegressionPlan.dockerRuntime.bootCommand).toBe(
      'APP_PORT=15301 docker compose up --build --detach'
    );
  });

  it('builds the default verification command list without booting Docker containers', () => {
    const commands = createArchitectureRegressionCommands();

    expect(commands.map((command) => command.label)).toEqual([
      'Architecture Module Interface tests',
      'Root ESM syntax checks',
      'Production build',
      'Docker compose high-port config check',
    ]);
    expect(commands[0].command).toContain('npm test --');
    expect(commands[1].command).toContain('node --check');
    expect(commands[2].command).toBe('npm run build');
    expect(commands[3]).toMatchObject({
      command: 'docker compose config --quiet',
      env: { APP_PORT: '15301' },
    });
  });

  it('adds the explicit Docker runtime boot command only when requested', () => {
    const commands = createArchitectureRegressionCommands({ includeDockerRuntime: true });

    expect(commands.at(-1)).toMatchObject({
      label: 'Docker compose high-port runtime boot',
      command: 'docker compose up --build --detach',
      env: { APP_PORT: '15301' },
    });
  });
});
