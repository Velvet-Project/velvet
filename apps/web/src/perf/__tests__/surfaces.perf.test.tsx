// React commit-count ratchet for key surfaces (npm run perf:react).
//
// Each scenario renders real pages over a fixture network inside a <Profiler> and counts commits
// (Profiler onRender calls) and component renders (fibers that did work, via the DevTools hook
// installed by setupReactPerf.ts). Counts must match or beat perf/react-commit-baseline.json.
//   PERF_REACT_UPDATE=1                                   lower the baseline
//   PERF_REACT_UPDATE=1 PERF_REACT_ALLOW_REGRESSION=1     accept higher counts
import React, { Profiler } from 'react';
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider, notifyManager } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { mockViewportWidth } from '../../test/mockViewportWidth';

import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import BackgroundProcessorAdmin from '../../app/pages/admin/BackgroundProcessorAdmin';
import { resetScrubberPriorityForTests } from '../../modules/scrubber-priority/useScrubberPriority';
import Homepage from '../../app/pages/Homepage';
import CanonicalScenes from '../../app/pages/CanonicalScenes';
import CanonicalSceneDetail from '../../app/pages/CanonicalSceneDetail';
import { SurfaceProvider } from '../../app/context/SurfaceProvider';
import { SettingsProvider } from '../../app/context/SettingsProvider';
import { FavoritesProvider } from '../../app/context/FavoritesProvider';
import { queryClient as appQueryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';
import { readCommitTotals, resetCommitTotals } from '../reactCommitCounter';
import {
  compareRenderCounts,
  formatRenderComparison,
  nextRenderBaseline,
  type RenderBaseline,
} from '../reactCommitBaseline';
import { PAGE_SIZE, SCENE_ID, createFixtureNetwork } from '../fixtureNetwork';

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'perf-user', roles: [] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

// The player is measured by the bundle budget, not here; keep its internals out of the counts.
vi.mock('../../components/VidstackVideoPlayer', () => ({
  default: () => <div data-testid="perf-player" />,
}));

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

// Vitest runs from apps/web (npm run perf:react); jsdom's import.meta.url is not a file URL.
const BASELINE_PATH = resolve(process.cwd(), 'perf/react-commit-baseline.json');
const results: RenderBaseline = {};

let profilerCommits = 0;
let renderMs = 0;
const onRender: React.ProfilerOnRenderCallback = (_id, _phase, duration) => {
  renderMs += duration;
  profilerCommits += 1;
};

const requests: Record<string, number> = {};
const startPhase = () => {
  vi.mocked(globalThis.fetch).mockClear();
  renderMs = 0;
  profilerCommits = 0;
  resetCommitTotals();
};

/** Waits until React has been idle for several consecutive ticks. */
const settle = async () => {
  let last = -1;
  let idleTicks = 0;
  for (let i = 0; i < 200 && idleTicks < 5; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 10));
    });
    const commits = readCommitTotals().commits;
    idleTicks = commits === last ? idleTicks + 1 : 0;
    last = commits;
  }
};

const recordPhase = async (name: string) => {
  await settle();
  // Informational only. Shared runner load and GC make time and heap unsuitable as hard limits.
  console.info(name, {
    renderMs: Math.round(renderMs),
    workerHeapMiB: Math.round(process.memoryUsage().heapUsed / 1048576),
  });
  const calls = vi.mocked(globalThis.fetch).mock.calls;
  requests[name] = calls.length;
  if (name === 'admin-processor:save') {
    const methods = calls.map(([input, init]) =>
      input instanceof Request ? input.method : (init?.method ?? 'GET')
    );
    expect(methods).toEqual(['PATCH']);
  }
  results[name] = {
    commits: profilerCommits,
    componentRenders: readCommitTotals().componentRenders,
  };
};

const renderSurface = (node: React.ReactNode, entry: string) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <Profiler id="surface" onRender={onRender}>
      <QueryClientProvider client={client}>
        <SettingsProvider>
          <SurfaceProvider>
            <FavoritesProvider>
              <TanStackRouterTestProvider initialEntries={[entry]}>
                {node}
              </TanStackRouterTestProvider>
            </FavoritesProvider>
          </SurfaceProvider>
        </SettingsProvider>
      </QueryClientProvider>
    </Profiler>
  );
};

describe('React commit counts', () => {
  let network: ReturnType<typeof createFixtureNetwork>;

  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    vi.stubGlobal('IntersectionObserver', InertIntersectionObserver);
    network = createFixtureNetwork();
    // React Query delivers state changes to components on its own setTimeout(0). That timer races
    // the fixture's one-response-per-macrotask release, so whether a query update shares a commit
    // with the next response followed wall-clock timing (home rails landed anywhere from 655 to 669).
    // Deliver notifications in the microtask after the change so each response commits on its own.
    notifyManager.setScheduler(queueMicrotask);
    // SessionAuthProvider (mocked here) loads the shared session query before any page asks
    // isSessionAuthenticated() for favorites or Core continue. Seed it signed out, matching the
    // fixture's /auth/user, on a clean shared client so no scenario depends on test order.
    appQueryClient.clear();
    appQueryClient.setQueryData(queryKeys.session(), null);
    vi.spyOn(globalThis, 'fetch').mockImplementation(network.fetch);
  });

  afterEach(() => {
    cleanup();
    // Discard debounced scene work before installing the next fixture network.
    resetScrubberPriorityForTests();
    notifyManager.setScheduler((callback) => setTimeout(callback, 0));
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    expect(network.unhandled).toEqual([]);
  });

  it('canonical scenes browse: initial grid, one filter change, next page', async () => {
    mockViewportWidth(390);
    startPhase();
    renderSurface(<CanonicalScenes />, '/scenes');
    expect(await screen.findByText(`${PAGE_SIZE * 3} scenes`)).toBeInTheDocument();
    await recordPhase('scenes-browse:initial');

    startPhase();
    fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
    fireEvent.change(await screen.findByRole('combobox', { name: 'Length' }), {
      target: { value: 'short' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));
    expect(await screen.findByText(`${PAGE_SIZE + 6} scenes`)).toBeInTheDocument();
    await recordPhase('scenes-browse:filter');

    startPhase();
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    // The grid renders only the rows in view; the button leaves once the last page is in.
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument()
    );
    await recordPhase('scenes-browse:next-page');
  });

  it('scene detail: initial render', async () => {
    startPhase();
    renderSurface(<CanonicalSceneDetail requestedSceneId={SCENE_ID} />, `/scene/${SCENE_ID}`);
    expect(await screen.findByRole('heading', { name: 'Fixture scene 1' })).toBeInTheDocument();
    expect(await screen.findByTestId('perf-player')).toBeInTheDocument();
    await recordPhase('scene-detail:initial');
  });

  it('home rails: initial render', async () => {
    startPhase();
    renderSurface(<Homepage />, '/');
    await waitFor(() =>
      expect(screen.getAllByRole('link', { name: /^Open Fixture scene/ }).length).toBeGreaterThan(0)
    );
    await recordPhase('home-rails:initial');
  });

  it('admin processor settings: initial load and update', async () => {
    startPhase();
    renderSurface(<BackgroundProcessorAdmin />, '/admin');
    const input = await screen.findByRole('spinbutton', { name: /up to 50%/ });
    await recordPhase('admin-processor:initial');

    startPhase();
    fireEvent.change(input, { target: { value: '35' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByRole('spinbutton', { name: /up to 35%/ })).toHaveValue(35);
    await recordPhase('admin-processor:save');
  });

  it('matches or beats the checked-in baseline', () => {
    const stored: { scenarios?: RenderBaseline } = existsSync(BASELINE_PATH)
      ? JSON.parse(readFileSync(BASELINE_PATH, 'utf8'))
      : {};
    const baseline = stored.scenarios ?? {};
    console.info('Requests per phase', JSON.stringify(requests));
    const limits = JSON.parse(
      readFileSync(resolve(process.cwd(), 'perf/request-limits.json'), 'utf8')
    );
    expect(Object.keys(requests).sort()).toEqual(Object.keys(limits).sort());
    for (const [name, count] of Object.entries(requests)) {
      expect(count, name).toBeLessThanOrEqual(limits[name]);
    }
    const rows = compareRenderCounts(results, baseline);
    console.info(`React commit counts\n${formatRenderComparison(rows)}`);

    const allowRegression = process.env.PERF_REACT_ALLOW_REGRESSION === '1';
    if (process.env.PERF_REACT_UPDATE === '1') {
      const scenarios = nextRenderBaseline(results, baseline, { allowRegression });
      writeFileSync(
        BASELINE_PATH,
        `${JSON.stringify(
          {
            description:
              'React commits and component renders per scenario (src/perf/__tests__/surfaces.perf.test.tsx). Lower is better.',
            scenarios,
          },
          null,
          2
        )}\n`
      );
    }

    const regressed = rows.filter((row) => row.status === 'regressed');
    if (!allowRegression) {
      expect(regressed.map((row) => `${row.scenario}.${row.metric}`)).toEqual([]);
    }
    const missing = rows.filter((row) => row.status === 'new');
    if (process.env.PERF_REACT_UPDATE !== '1') {
      expect(missing.map((row) => `${row.scenario}.${row.metric}`)).toEqual([]);
    }
  });
});
