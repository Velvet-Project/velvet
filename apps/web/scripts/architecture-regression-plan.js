import { existsSync } from 'node:fs';
import path from 'node:path';

export const ARCHITECTURE_DOCKER_PORT = 15301;

export const architectureRegressionPlan = {
  moduleInterfaceTests: [
    {
      module: 'Stash Migration Bridge',
      tests: [
        'src/server/__tests__/stash-migration-api-bridge.test.js',
        'src/server/__tests__/stash-migration-boundary.test.js',
      ],
    },
    {
      module: 'Headset Library',
      tests: [
        'src/modules/webxr/server/headset-library.test.js',
        'src/modules/webxr/server/headset-presentation.test.js',
        'src/modules/webxr/server/headset-media.test.js',
        'src/modules/webxr/server/headset-media-access.test.js',
        'src/modules/webxr/server/headset-section-names.test.js',
        'src/modules/webxr/server/headset-content-rules.test.js',
        'src/modules/webxr/server/headset-user-data.test.js',
        'src/modules/webxr/server/headset-playback-events.test.js',
        'src/modules/webxr/server/failed-login-limiter.test.js',
        'src/modules/webxr/server/deovr-library.golden.test.js',
        'src/modules/webxr/server/deovr-video.golden.test.js',
        'src/modules/webxr/server/heresphere-transform.test.js',
        'src/modules/webxr/server/heresphere-library.golden.test.js',
        'src/modules/webxr/server/heresphere-video.golden.test.js',
        'src/modules/webxr/server/heresphere-protocol-routes.test.js',
      ],
    },
    {
      module: 'User Data Plugin Host',
      tests: [
        'src/modules/user-data/__tests__/userDataHome.test.ts',
        'src/server/__tests__/plugin-runtime.test.js',
        'src/server/__tests__/personalization-data.test.js',
        'src/server/__tests__/server-user-data-boundary.test.js',
        'src/platform/discovery/__tests__/personalizationData.test.ts',
      ],
    },
    {
      module: 'Playback Trust',
      tests: ['src/utils/__tests__/playbackTrust.test.ts'],
    },
    {
      module: 'Mini-Player Continuity',
      tests: ['src/utils/__tests__/miniPlayerContinuity.test.ts'],
    },
    {
      module: 'Scene Playback',
      tests: [
        'src/modules/playback/__tests__/scenePlayback.test.ts',
        'src/modules/playback/__tests__/sceneResume.test.ts',
      ],
    },
    {
      module: 'Desktop Browse Query',
      tests: [
        'src/modules/browse/__tests__/sceneBrowseQuery.test.ts',
        'src/modules/browse/__tests__/sceneBrowseRouteState.test.ts',
      ],
    },
    {
      module: 'Client Search Session',
      tests: [
        'src/modules/search/__tests__/searchSession.test.ts',
        'src/modules/search/__tests__/searchClient.test.ts',
      ],
    },
  ],
  serverSyntaxCheckFiles: [
    'src/server/server.js',
    'src/server/stash-migration-api-bridge.js',
    'src/server/stash-migration-boundary.js',
    'src/server/velvet-server-gateway.js',
    'src/server/session-store.js',
    'src/modules/webxr/server/headset-library.js',
    'src/modules/webxr/server/headset-presentation.js',
    'src/modules/webxr/server/headset-media.js',
    'src/modules/webxr/server/headset-media-access.js',
    'src/modules/webxr/server/headset-section-names.js',
    'src/modules/webxr/server/headset-user-data.js',
    'src/modules/webxr/server/headset-playback-events.js',
    'src/server/plugin-runtime.js',
    'src/server/personalization-data.js',
    'src/modules/webxr/server/deovr-protocol-routes.js',
    'src/modules/webxr/server/deovr-transform.js',
    'src/modules/webxr/server/heresphere-protocol-routes.js',
    'src/modules/webxr/server/heresphere-transform.js',
    'src/modules/jellyfin/server/jellyfin-routes.js',
    'src/modules/jellyfin/server/jellyfin-transform.js',
    'src/server/hls-manifest.js',
  ],
  dockerRuntime: {
    env: { APP_PORT: String(ARCHITECTURE_DOCKER_PORT) },
    configCommand: `APP_PORT=${ARCHITECTURE_DOCKER_PORT} docker compose config --quiet`,
    bootCommand: `APP_PORT=${ARCHITECTURE_DOCKER_PORT} docker compose up --build --detach`,
  },
};

export function getArchitectureModuleTestFiles(plan = architectureRegressionPlan) {
  return plan.moduleInterfaceTests.flatMap((entry) => entry.tests);
}

// Vitest drops filters that match no file, and a stale path would otherwise pass silently.
export function findMissingArchitecturePaths(root, plan = architectureRegressionPlan) {
  return [...getArchitectureModuleTestFiles(plan), ...plan.serverSyntaxCheckFiles].filter(
    (file) => !existsSync(path.join(root, file))
  );
}

export function createArchitectureRegressionCommands({ includeDockerRuntime = false } = {}) {
  const commands = [
    {
      label: 'Architecture Module Interface tests',
      command: `npm test -- ${getArchitectureModuleTestFiles().join(' ')}`,
    },
    {
      label: 'Root ESM syntax checks',
      // `node --check a b` only checks `a`, so check each file on its own.
      command: architectureRegressionPlan.serverSyntaxCheckFiles
        .map((file) => `node --check ${file}`)
        .join(' && '),
    },
    {
      label: 'Production build',
      command: 'npm run build',
    },
    {
      label: 'Docker compose high-port config check',
      command: 'docker compose config --quiet',
      env: architectureRegressionPlan.dockerRuntime.env,
    },
  ];

  if (includeDockerRuntime) {
    commands.push({
      label: 'Docker compose high-port runtime boot',
      command: 'docker compose up --build --detach',
      env: architectureRegressionPlan.dockerRuntime.env,
    });
  }

  return commands;
}
