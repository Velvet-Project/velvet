import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import BackgroundTaskMonitor from '../BackgroundTaskMonitor';

afterEach(() => vi.restoreAllMocks());

const renderMonitor = (monitor: unknown) => {
  vi.spyOn(globalThis, 'fetch').mockImplementation(async () => Response.json(monitor));
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <BackgroundTaskMonitor />
    </QueryClientProvider>
  );
};

const idle = { paused: false, mode: 'standard', queued: 0, running: 0, failed: 0, activeJobs: [] };

const runningJob = (id: string, type: string, current: number, total: number, unit: string) => ({
  id,
  libraryId: 'library-1',
  type,
  idempotencyKey: id,
  parentJobId: '',
  status: 'running',
  progress: { current, total, unit },
  attempt: 1,
  maxAttempts: 3,
  cancellationRequestedAt: null,
  result: null,
  error: { code: '', message: '' },
  startedAt: null,
  completedAt: null,
  createdAt: '2026-11-19T10:00:00Z',
  updatedAt: '2026-11-19T10:00:00Z',
  subtasks: [],
});

it('shows exact queue totals and changes controls only after the server accepts them', async () => {
  const writes: unknown[] = [];
  let fail = true;
  const current = {
    paused: false,
    mode: 'standard',
    queued: 137,
    running: 2,
    failed: 1,
    activeJobs: [],
  };
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    if (request.method === 'PATCH') {
      const body = await request.json();
      writes.push(body);
      if (fail)
        return Response.json(
          { error: { code: 'processing_update_failed', message: 'Unavailable' } },
          { status: 503 }
        );
      // The server keeps the fields a save names.
      Object.assign(current, body);
      return Response.json(current);
    }
    return Response.json(current);
  });
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <BackgroundTaskMonitor />
    </QueryClientProvider>
  );
  fireEvent.click(
    await screen.findByRole('button', { name: /Background activity.*137 queued.*2 running/ })
  );
  expect(await screen.findByText('137 queued')).toBeVisible();
  expect(screen.getByText('2 running')).toBeVisible();
  expect(screen.getByText('1 failed in the last 24 hours')).toBeVisible();
  fireEvent.click(screen.getByRole('button', { name: 'Pause GPU/CPU background work' }));
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Could not save processing settings. Try again.'
  );
  expect(screen.getByRole('button', { name: 'Pause GPU/CPU background work' })).toBeEnabled();
  expect(screen.queryByRole('button', { name: 'Resume GPU/CPU work' })).not.toBeInTheDocument();
  fail = false;
  fireEvent.click(screen.getByRole('button', { name: 'Pause GPU/CPU background work' }));
  expect(await screen.findByRole('button', { name: 'Resume GPU/CPU work' })).toBeVisible();
  expect(
    screen.getByRole('button', {
      name: /Background activity.*137 queued.*2 running.*GPU\/CPU work paused/,
    })
  ).toBeVisible();
  fireEvent.change(screen.getByRole('combobox', { name: 'Processing intensity' }), {
    target: { value: 'low' },
  });
  await waitFor(() =>
    expect(writes).toEqual([{ paused: true }, { paused: true }, { mode: 'low' }])
  );
  // The GPU/CPU pause leaves metadata lookups running and says so.
  expect(
    screen.getByText(
      'New GPU/CPU work is paused. Current operations finish safely. Metadata lookups keep running.'
    )
  ).toBeVisible();
  expect(screen.getByRole('button', { name: 'Pause metadata lookups' })).toBeVisible();
  current.queued = 0;
  current.running = 0;
  fireEvent.click(screen.getByRole('button', { name: 'Resume GPU/CPU work' }));
  expect(
    await screen.findByRole('button', { name: 'Pause GPU/CPU background work' })
  ).toBeVisible();
  expect(
    await screen.findByRole('button', { name: /Background activity.*0 queued.*0 running$/ })
  ).toBeVisible();
});

it('shows GPUs paused after a stall and the last playback stall', async () => {
  const monitor = {
    paused: false,
    mode: 'standard',
    queued: 0,
    running: 0,
    failed: 0,
    activeJobs: [],
    hardwareStall: {
      pausedDevices: [
        {
          device: '/dev/dri/renderD128',
          trippedAt: '2026-11-13T06:04:00Z',
          softwareUntil: '2026-11-13T06:34:00Z',
        },
      ],
      lastStall: null,
      lastPlaybackStall: {
        device: '/dev/dri/renderD128',
        source: 'playback',
        stage: 'mid_stream',
        sessionId: 'session-1',
        sceneId: 'scene-1',
        reason: 'no new segment for 30s while a viewer waited',
        at: '2026-11-13T06:04:00Z',
      },
    },
  };
  vi.spyOn(globalThis, 'fetch').mockImplementation(async () => Response.json(monitor));
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <BackgroundTaskMonitor />
    </QueryClientProvider>
  );
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  const status = await screen.findByRole('region', { name: 'GPU status' });
  expect(within(status).getByText('/dev/dri/renderD128', { selector: 'code' })).toBeVisible();
  // An older server sends no cause: the panel still says when, and what runs meanwhile.
  expect(status).toHaveTextContent(/Paused at .* after a GPU run stopped responding\./);
  expect(status).toHaveTextContent(/its work runs on another healthy GPU, else in software\./);
  expect(status).toHaveTextContent(/Last playback stall: mid-stream on \/dev\/dri\/renderD128/);
  expect(status).toHaveTextContent(/the session was ended for restart/);
  expect(status).not.toHaveTextContent(/viewer restarted/);
});

it('says nothing about GPUs when none is paused and no playback stalled', async () => {
  vi.spyOn(globalThis, 'fetch').mockImplementation(async () =>
    Response.json({
      paused: false,
      mode: 'standard',
      queued: 0,
      running: 0,
      failed: 0,
      activeJobs: [],
      hardwareStall: { pausedDevices: [], lastStall: null, lastPlaybackStall: null },
    })
  );
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <BackgroundTaskMonitor />
    </QueryClientProvider>
  );
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  expect(await screen.findByText('No background work queued.')).toBeVisible();
  expect(screen.queryByRole('region', { name: 'GPU status' })).not.toBeInTheDocument();
});

it('pauses metadata lookups separately from GPU/CPU work', async () => {
  const writes: unknown[] = [];
  const current = {
    paused: true,
    mode: 'low',
    metadataLookupsPaused: false,
    queued: 3,
    running: 0,
    failed: 0,
    activeJobs: [],
  };
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    if (request.method === 'PATCH') {
      const body = await request.json();
      writes.push(body);
      Object.assign(current, body);
    }
    return Response.json(current);
  });
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <BackgroundTaskMonitor />
    </QueryClientProvider>
  );
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  const controls = await screen.findByRole('region', { name: 'Controls' });
  // Each pause shows its state as text beside its action.
  expect(within(controls).getByText('Metadata lookups').nextSibling).toHaveTextContent('Running');
  expect(within(controls).getByText('GPU/CPU work').nextSibling).toHaveTextContent('Paused');
  fireEvent.click(await screen.findByRole('button', { name: 'Pause metadata lookups' }));
  expect(await screen.findByRole('button', { name: 'Resume metadata lookups' })).toBeVisible();
  expect(within(controls).getByText('Metadata lookups').nextSibling).toHaveTextContent('Paused');
  expect(
    screen.getByText('New metadata lookups are paused. Forced lookups still run.')
  ).toBeVisible();
  expect(
    screen.getByRole('button', {
      name: /Background activity.*GPU\/CPU work paused.*Metadata lookups paused/,
    })
  ).toBeVisible();
  // The GPU/CPU pause is still on: only the metadata field changed.
  expect(writes).toEqual([{ metadataLookupsPaused: true }]);
});

// The panel's summary reads at a glance.
it('formats totals with thousands separators', async () => {
  renderMonitor({ ...idle, queued: 136551, running: 9 });
  fireEvent.click(await screen.findByRole('button', { name: /136,551 queued, 9 running/ }));
  expect(await screen.findByText('136,551 queued')).toBeVisible();
  expect(screen.getByText('9 running')).toBeVisible();
});

// Rate-limited lookups retry on their own, so they are not failures.
it('counts rate-limited lookups apart and breaks the real failures down by reason', async () => {
  renderMonitor({
    ...idle,
    failed: 1039,
    rateLimited: 1409,
    failedReasons: [
      { code: 'provider_failed', count: 514 },
      { code: 'upstream_unavailable', count: 238 },
      { code: 'media_damaged', count: 4 },
      { code: 'rate_limited', count: 3 },
      { code: 'brand_new_code', count: 1 },
    ],
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  const failures = await screen.findByText('1,039 failed in the last 24 hours');
  expect(screen.queryByText(/2,448/)).not.toBeInTheDocument();
  expect(screen.getByText('1,409 lookups wait to retry after provider rate limits')).toBeVisible();
  fireEvent.click(failures);
  const reasons = screen.getByRole('list', { name: 'Failures by reason' });
  expect(within(reasons).getByText('Metadata provider errors').nextSibling).toHaveTextContent(
    '514'
  );
  expect(within(reasons).getByText('Damaged media')).toBeVisible();
  // A rate-limited lookup with no retry scheduled is a failure, and says so.
  expect(
    within(reasons).getByText('Provider rate limit (not retried)').nextSibling
  ).toHaveTextContent('3');
  expect(within(reasons).getByText('brand new code')).toBeVisible();
  expect(screen.getByRole('link', { name: 'View failures' })).toHaveAttribute(
    'href',
    '/admin?status=failed#operational-jobs'
  );
});

// Two identical one-item runs are one row with a spinner, not two 0 / 1 bars.
it('merges identical runs and shows a bar only when there is something to count', async () => {
  renderMonitor({
    ...idle,
    running: 9,
    activeJobs: [
      runningJob('a', 'metadata_provider', 0, 1, 'entity'),
      runningJob('b', 'metadata_provider', 0, 1, 'entity'),
      {
        ...runningJob('c', 'generated_asset', 12, 40, 'frames'),
        assetType: 'perceptual_fingerprint',
      },
    ],
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  const runs = await screen.findByRole('region', { name: 'Running now' });
  expect(within(runs).getAllByRole('listitem')).toHaveLength(2);
  expect(within(runs).getByText('Metadata refresh, 2 running')).toBeVisible();
  expect(within(runs).queryByRole('progressbar', { name: /Metadata refresh/ })).toBeNull();
  expect(within(runs).getByRole('progressbar', { name: 'Fingerprinting' })).toHaveAttribute(
    'max',
    '40'
  );
  expect(within(runs).getByText('Showing 3 of 9 running')).toBeVisible();
});

// "we need to know why it's paused".
it('says why a GPU is paused in plain words, with only the device path in monospace', async () => {
  renderMonitor({
    ...idle,
    hardwareStall: {
      pausedDevices: [
        {
          device: '/dev/dri/renderD128',
          trippedAt: '2026-11-19T10:47:00Z',
          softwareUntil: '2026-11-19T11:17:00Z',
          cause: {
            device: '/dev/dri/renderD128',
            source: 'generated_assets',
            reason: 'stereo preview decode still running after the stall timeout',
            at: '2026-11-19T10:47:00Z',
            trigger: 'stall_timeout',
            operation: 'stereo_preview',
            media: { codec: 'hevc', width: 7680, height: 3840, vr: true },
            stallTimeoutSeconds: 90,
          },
        },
      ],
      lastStall: null,
      lastPlaybackStall: null,
    },
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  const status = await screen.findByRole('region', { name: 'GPU status' });
  const sentence = within(status).getByText(/after a VR preview decode/);
  expect(sentence).toHaveTextContent(
    /^Paused at .+ after a VR preview decode \(8K HEVC\) stopped responding for 90 seconds\. Until .+, its work runs on another healthy GPU, else in software\.$/
  );
  expect(sentence.className).not.toMatch(/break-all/);
  expect(within(status).getByText('/dev/dri/renderD128').tagName).toBe('CODE');
  // Vendor-neutral copy.
  expect(status).not.toHaveTextContent(/VAAPI|Intel|i915/);
});

// The breaker keeps its last playback stall after the cooldown;
// once every GPU is healthy again the panel says nothing about GPUs.
it('hides GPU status once every GPU has recovered, even with a past playback stall', async () => {
  renderMonitor({
    ...idle,
    hardwareStall: {
      pausedDevices: [],
      lastStall: null,
      lastPlaybackStall: {
        device: '/dev/dri/renderD128',
        source: 'playback',
        stage: 'mid_stream',
        reason: 'no new segment for 30s while a viewer waited',
        at: '2026-11-13T06:04:00Z',
      },
    },
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  expect(await screen.findByText('No background work queued.')).toBeVisible();
  expect(screen.queryByRole('region', { name: 'GPU status' })).not.toBeInTheDocument();
  expect(screen.queryByText(/Last playback stall/)).not.toBeInTheDocument();
});

it('shows a playback stall only beside the GPU it paused', async () => {
  renderMonitor({
    ...idle,
    hardwareStall: {
      pausedDevices: [
        {
          device: 'cuda:0',
          trippedAt: '2026-11-19T10:47:00Z',
          softwareUntil: '2026-11-19T11:17:00Z',
        },
      ],
      lastStall: null,
      lastPlaybackStall: {
        device: '/dev/dri/renderD128',
        source: 'playback',
        stage: 'mid_stream',
        reason: 'no new segment for 30s while a viewer waited',
        at: '2026-11-13T06:04:00Z',
      },
    },
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  const status = await screen.findByRole('region', { name: 'GPU status' });
  expect(within(status).getByText('cuda:0')).toBeVisible();
  expect(status).not.toHaveTextContent(/Last playback stall/);
});

it('counts the files kept off the GPU and links to their list', async () => {
  renderMonitor({
    ...idle,
    hardwareStall: {
      pausedDevices: [],
      lastStall: null,
      lastPlaybackStall: null,
      quarantinedFiles: 3,
      quarantineAwaitingReview: 2,
    },
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  const line = await screen.findByRole('link', {
    name: 'Files kept off the GPU: 3, 2 awaiting review',
  });
  expect(line).toHaveAttribute('href', '/admin#operational-jobs');
  // One heavy file is not a paused GPU.
  expect(screen.queryByRole('region', { name: 'GPU status' })).not.toBeInTheDocument();
});

it('says nothing about quarantined files when the list is empty', async () => {
  renderMonitor({
    ...idle,
    hardwareStall: {
      pausedDevices: [],
      lastStall: null,
      lastPlaybackStall: null,
      quarantinedFiles: 0,
      quarantineAwaitingReview: 0,
    },
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  expect(await screen.findByText('No background work queued.')).toBeVisible();
  expect(screen.queryByText(/Files kept off the GPU/)).not.toBeInTheDocument();
});

it('says when the GPU quarantine list has not loaded yet', async () => {
  renderMonitor({
    ...idle,
    hardwareStall: {
      pausedDevices: [],
      lastStall: null,
      lastPlaybackStall: null,
      quarantinedFiles: 0,
      quarantineAwaitingReview: 0,
      quarantineListNotLoaded: true,
    },
  });
  fireEvent.click(await screen.findByRole('button', { name: /Background activity/ }));
  expect(
    await screen.findByText(
      'GPU quarantine list not loaded yet: every file decodes in software until it loads.'
    )
  ).toBeVisible();
  expect(screen.queryByRole('link', { name: /Files kept off the GPU/ })).not.toBeInTheDocument();
});

it('polls the closed badge sparingly and refreshes immediately when opened', async () => {
  vi.useFakeTimers();
  try {
    renderMonitor(idle);
    await React.act(async () => vi.advanceTimersByTimeAsync(10_000));
    expect(fetch).toHaveBeenCalledTimes(1);
    const button = screen.getByRole('button', { name: /Background activity/ });
    fireEvent.click(button);
    await React.act(async () => vi.advanceTimersByTimeAsync(100));
    expect(fetch).toHaveBeenCalledTimes(2);
    await React.act(async () => vi.advanceTimersByTimeAsync(5_000));
    expect(fetch).toHaveBeenCalledTimes(3);
    fireEvent.click(button);
    await React.act(async () => vi.advanceTimersByTimeAsync(20_000));
    expect(fetch).toHaveBeenCalledTimes(3);
    await React.act(async () => vi.advanceTimersByTimeAsync(10_000));
    expect(fetch).toHaveBeenCalledTimes(4);
  } finally {
    vi.useRealTimers();
  }
});
