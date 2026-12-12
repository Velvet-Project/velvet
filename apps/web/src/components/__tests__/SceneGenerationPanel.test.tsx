import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import SceneGenerationPanel from '../SceneGenerationPanel';
import type { CanonicalScene } from '../../platform/velvet/canonicalScenesSdk';
import { queryKeys } from '../../platform/query/keys';
import { sceneCoverTarget } from '../../platform/velvet/catalogArtworkQueries';

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const scene = {
  id: 'scene-1',
  library: { id: 'main', name: 'Main' },
  title: 'Fixture',
  editions: [
    {
      id: 'edition',
      name: 'Original',
      presentations: [
        {
          id: 'presentation',
          renditions: [
            {
              id: 'rendition-1',
              label: 'HD',
              durationMs: 60000,
              videoCodec: 'h264',
              blob: { id: 'blob-1' },
              availability: [{ available: true, source: { enabled: true } }],
              seekAssets: [{ type: 'preview', status: 'ready', assetId: 'preview-1' }],
            },
            {
              id: 'rendition-2',
              label: '4K',
              durationMs: 60000,
              videoCodec: 'hevc',
              blob: { id: 'blob-2' },
              availability: [{ available: true, source: { enabled: true } }],
              seekAssets: [{ type: 'preview', status: 'ready', assetId: 'preview-2' }],
            },
          ],
        },
      ],
    },
  ],
} as unknown as CanonicalScene;

const testClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });

const renderPanel = (
  props: Partial<React.ComponentProps<typeof SceneGenerationPanel>> = {},
  client = testClient()
) =>
  render(
    <QueryClientProvider client={client}>
      <SceneGenerationPanel scene={scene} {...props} />
    </QueryClientProvider>
  );

// Routes fetch calls by request and path.
const serve = (handler: (request: Request, path: string) => Response | Promise<Response>) =>
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    return handler(request, new URL(request.url).pathname);
  });

const sceneWithSeekAssets = (seekAssets: Array<Record<string, string>>) =>
  ({
    ...scene,
    editions: [
      {
        ...scene.editions[0],
        presentations: [
          {
            ...scene.editions[0].presentations[0],
            renditions: [{ ...scene.editions[0].presentations[0].renditions[0], seekAssets }],
          },
        ],
      },
    ],
  }) as unknown as CanonicalScene;

// One output row of the list, found by its name.
const row = (name: string) => within(screen.getByRole('listitem', { name }));

// Serves shown, with each generated asset's own status from statuses (else the summary's).
const serveScene = (
  shown: CanonicalScene,
  cover: Record<string, string>,
  options: {
    statuses?: Record<string, string>;
    reply?: (path: string, body: Record<string, unknown>) => Record<string, unknown>;
    processing?: Record<string, unknown>;
  } = {}
) => {
  const writes: Array<{ path: string; body: Record<string, unknown> }> = [];
  const summaries = new Map<string, string>();
  for (const rendition of shown.editions[0].presentations[0].renditions)
    for (const asset of rendition.seekAssets as Array<{ assetId?: string; status: string }>)
      if (asset.assetId) summaries.set(asset.assetId, asset.status);
  if (cover.assetId) summaries.set(cover.assetId, cover.status);
  serve(async (request, path) => {
    if (request.method === 'POST') {
      const body = await request.json().catch(() => ({}));
      writes.push({ path, body });
      return Response.json(
        options.reply?.(path, body) ?? {
          asset: { id: `asset-${writes.length}`, status: 'pending' },
          job: { id: `job-${writes.length}` },
          created: true,
        }
      );
    }
    if (path.endsWith('/scenes/scene-1')) return Response.json(shown);
    if (path.endsWith('/artwork/scene/scene-1/cover')) return Response.json(cover);
    if (path === '/api/v1/processing' && options.processing)
      return Response.json(options.processing);
    const assetId = path.match(/\/generated-assets\/([^/]+)$/)?.[1];
    if (assetId) {
      const status = options.statuses?.[assetId] ?? summaries.get(assetId) ?? 'pending';
      return Response.json({ id: assetId, status, error: {} });
    }
    return new Response(null, { status: 404 });
  });
  return writes;
};

it('labels generated media and rescans for a film', () => {
  const film = { ...scene, contentType: 'film' as const };
  serveScene(film, { status: 'missing', assetId: '' });
  renderPanel({ scene: film });
  expect(screen.getByRole('heading', { name: 'Generate film media' })).toBeVisible();
  expect(screen.getByRole('button', { name: 'Rescan film' })).toBeVisible();
  expect(screen.getByRole('listitem', { name: 'Thumbnail / film cover' })).toBeVisible();
});

it('queues a targeted scene rescan from the header, beside the media version', async () => {
  const writes: string[] = [];
  serve(async (request, path) => {
    if (request.method === 'POST' && path.endsWith('/scenes/scene-1/rescan')) {
      writes.push(path);
      return Response.json({
        jobs: [{ id: 'scan-job', type: 'path_scan', status: 'queued' }],
        queued: 1,
        reused: 0,
      });
    }
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/cover')) return Response.json({ status: 'missing', assetId: '' });
    if (path.endsWith('/generated-assets/preview-1'))
      return Response.json({ id: 'preview-1', status: 'ready', error: {} });
    return new Response(null, { status: 404 });
  });
  renderPanel();

  expect(screen.getByLabelText('Media version')).toBeVisible();
  fireEvent.click(screen.getByRole('button', { name: 'Rescan scene' }));

  expect(await screen.findByText('Queued 1 targeted scan.')).toBeVisible();
  expect(writes).toEqual(['/api/v1/libraries/main/scenes/scene-1/rescan']);
});

// One row per output, each with one action named by its state.
it.each([
  ['missing', 'Missing', 'Generate preview', true],
  ['failed', 'Failed', 'Generate preview', true],
  ['ready', 'Ready', 'Regenerate preview', true],
  ['stale', 'Out of date', 'Regenerate preview', true],
  ['pending', 'Queued', 'Move to front: preview', true],
  ['running', 'Running', 'Regenerate preview', false],
])('labels the preview action from its %s state', async (status, badge, action, enabled) => {
  const shown = sceneWithSeekAssets(
    status === 'missing' ? [] : [{ type: 'preview', status, assetId: 'preview-1' }]
  );
  serveScene(shown, { status: 'ready', assetId: 'cover-1' });
  renderPanel({ scene: shown });
  const preview = row('Preview');
  expect(await preview.findByText(badge)).toBeVisible();
  const button = await preview.findByRole('button', { name: action });
  if (enabled) await waitFor(() => expect(button).toBeEnabled());
  else expect(button).toBeDisabled();
  // The visible label is the verb alone; the name says which output it acts on.
  expect(button.textContent).toBe(
    { missing: 'Generate', failed: 'Generate', pending: 'Move to front' }[status] ?? 'Regenerate'
  );
});

it('generates all missing outputs and leaves ready ones alone, with each result in its row', async () => {
  const writes = serveScene(scene, { status: 'missing', assetId: '' });
  renderPanel();

  const generate = screen.getByRole('button', { name: 'Generate all missing' });
  await waitFor(() => expect(generate).toBeEnabled());
  fireEvent.click(generate);

  await waitFor(() => expect(writes).toHaveLength(3));
  expect(writes.map(({ path }) => path)).toEqual([
    '/api/v1/libraries/main/artwork/scene/scene-1/cover',
    '/api/v1/libraries/main/generated-assets/seek',
    '/api/v1/libraries/main/generated-assets/seek',
  ]);
  expect(writes[1].body).toMatchObject({ type: 'sprite', renditionId: 'rendition-1' });
  expect(writes[2].body).toMatchObject({
    type: 'perceptual_fingerprint',
    renditionId: 'rendition-1',
  });
  for (const name of ['Thumbnail / scene cover', 'Scrubber frames and timing', 'Fingerprint'])
    expect(await row(name).findByText('Queued.')).toBeVisible();
  expect(row('Preview').queryByText(/Queued\.|Already/)).toBeNull();
});

it('offers Generate all missing only when something is missing or failed', async () => {
  const complete = sceneWithSeekAssets([
    { type: 'preview', status: 'ready', assetId: 'preview-1' },
    { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
    { type: 'vtt', status: 'ready', assetId: 'vtt-1' },
    { type: 'perceptual_fingerprint', status: 'pending', assetId: 'fingerprint-1' },
  ]);
  serveScene(complete, { status: 'ready', assetId: 'cover-1' });
  renderPanel({ scene: complete });
  await waitFor(() =>
    expect(
      row('Fingerprint').getByRole('button', { name: 'Move to front: fingerprint' })
    ).toBeEnabled()
  );
  expect(screen.getByRole('button', { name: 'Generate all missing' })).toBeDisabled();
  expect(screen.getByRole('button', { name: 'Regenerate all' })).toBeEnabled();
});

it('asks before regenerating every output and does nothing when canceled', async () => {
  const writes = serveScene(scene, { status: 'ready', assetId: 'cover-1' });
  renderPanel();

  const regenerateAll = screen.getByRole('button', { name: 'Regenerate all' });
  await waitFor(() => expect(regenerateAll).toBeEnabled());
  fireEvent.click(regenerateAll);
  const confirmation = within(
    screen.getByRole('group', { name: 'Confirm regenerating all outputs' })
  );
  expect(confirmation.getByText('Replace every output, ready ones too?')).toBeVisible();
  expect(confirmation.getByRole('button', { name: 'Regenerate all' })).toHaveFocus();
  fireEvent.click(confirmation.getByRole('button', { name: 'Cancel' }));
  expect(writes).toEqual([]);
  await waitFor(() => expect(screen.getByRole('button', { name: 'Regenerate all' })).toHaveFocus());

  fireEvent.click(screen.getByRole('button', { name: 'Regenerate all' }));
  fireEvent.click(
    within(screen.getByRole('group', { name: 'Confirm regenerating all outputs' })).getByRole(
      'button',
      { name: 'Regenerate all' }
    )
  );
  await waitFor(() => expect(writes).toHaveLength(4));
  expect(writes.map(({ path }) => path)).toEqual([
    '/api/v1/libraries/main/generated-assets/cover-1/regenerate',
    '/api/v1/libraries/main/generated-assets/preview-1/regenerate',
    '/api/v1/libraries/main/generated-assets/seek',
    '/api/v1/libraries/main/generated-assets/seek',
  ]);
});

it('regenerates stale and failed outputs when generating all missing', async () => {
  const staleScene = sceneWithSeekAssets([
    { type: 'preview', status: 'stale', assetId: 'preview-1' },
    { type: 'sprite', status: 'failed', assetId: 'sprite-1' },
    { type: 'perceptual_fingerprint', status: 'stale', assetId: 'fingerprint-1' },
  ]);
  const writes = serveScene(staleScene, { status: 'ready', assetId: 'cover-1' });
  renderPanel({ scene: staleScene });

  const generate = screen.getByRole('button', { name: 'Generate all missing' });
  await waitFor(() => expect(generate).toBeEnabled());
  fireEvent.click(generate);

  await waitFor(() => expect(writes).toHaveLength(3));
  expect(writes.map(({ path }) => path)).toEqual([
    '/api/v1/libraries/main/generated-assets/preview-1/regenerate',
    '/api/v1/libraries/main/generated-assets/sprite-1/regenerate',
    '/api/v1/libraries/main/generated-assets/fingerprint-1/regenerate',
  ]);
});

// Queued work behind a paused backlog is moved to the front on request (the
// server promotes it on regenerate) and the pause is explained.
it('moves a queued output to the front and explains a paused backlog', async () => {
  const pendingScene = sceneWithSeekAssets([
    { type: 'preview', status: 'pending', assetId: 'preview-1' },
    { type: 'perceptual_fingerprint', status: 'ready', assetId: 'fingerprint-1' },
  ]);
  const writes = serveScene(
    pendingScene,
    { status: 'ready', assetId: 'cover-1' },
    {
      reply: () => ({
        asset: { id: 'preview-1', status: 'pending' },
        job: { id: 'job' },
        created: true,
      }),
      processing: { paused: true, mode: 'standard', queued: 140011, running: 0, failed: 0 },
    }
  );
  renderPanel({ scene: pendingScene });

  const promote = row('Preview').getByRole('button', { name: 'Move to front: preview' });
  await waitFor(() => expect(promote).toBeEnabled());
  fireEvent.click(promote);

  expect(await row('Preview').findByText('Moved to the front.')).toBeVisible();
  expect(
    await screen.findByText('Background processing is paused; these requests still run now.')
  ).toBeVisible();
  expect(writes.map(({ path }) => path)).toEqual([
    '/api/v1/libraries/main/generated-assets/preview-1/regenerate',
  ]);
});

it('leaves running outputs alone and says so in their row', async () => {
  const runningScene = sceneWithSeekAssets([
    { type: 'preview', status: 'running', assetId: 'preview-1' },
  ]);
  const writes = serveScene(runningScene, { status: 'ready', assetId: 'cover-1' });
  renderPanel({ scene: runningScene });

  const generate = screen.getByRole('button', { name: 'Generate all missing' });
  await waitFor(() => expect(generate).toBeEnabled());
  expect(row('Preview').getByRole('button', { name: 'Regenerate preview' })).toBeDisabled();
  fireEvent.click(generate);

  expect(await row('Preview').findByText('Already running.')).toBeVisible();
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes.some(({ path }) => path.includes('preview-1'))).toBe(false);
});

// Generate selected said "3 already ready. 1 already queued —
// moved to the front." while every output showed Ready. The batch decided from the scene
// summary, polled every 5 s, while each row showed its asset's own status, polled every 2 s
// while it processed: a fingerprint that finished between scene polls was still "pending" to
// the batch, which regenerated it and called that a move to the front. The badge and every
// action now read the asset's own status.
it('acts on the status each row shows, not a lagging scene summary', async () => {
  const lagging = sceneWithSeekAssets([
    { type: 'preview', status: 'ready', assetId: 'preview-1' },
    { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
    { type: 'vtt', status: 'ready', assetId: 'vtt-1' },
    { type: 'perceptual_fingerprint', status: 'pending', assetId: 'fingerprint-1' },
  ]);
  const writes = serveScene(
    lagging,
    { status: 'missing', assetId: '' },
    { statuses: { 'fingerprint-1': 'ready' } }
  );
  renderPanel({ scene: lagging });

  const fingerprint = row('Fingerprint');
  expect(await fingerprint.findByText('Ready')).toBeVisible();
  expect(fingerprint.getByRole('button', { name: 'Regenerate fingerprint' })).toBeVisible();
  const generate = screen.getByRole('button', { name: 'Generate all missing' });
  await waitFor(() => expect(generate).toBeEnabled());
  fireEvent.click(generate);

  expect(await row('Thumbnail / scene cover').findByText('Queued.')).toBeVisible();
  expect(writes.map(({ path }) => path)).toEqual([
    '/api/v1/libraries/main/artwork/scene/scene-1/cover',
  ]);
  expect(screen.queryByText(/moved to the front/i)).toBeNull();
});

it('shows what a request queued in its row at once, before the next poll', async () => {
  const shown = sceneWithSeekAssets([{ type: 'preview', status: 'ready', assetId: 'preview-1' }]);
  serveScene(
    shown,
    { status: 'ready', assetId: 'cover-1' },
    {
      statuses: { 'preview-1': 'ready' },
      reply: () => ({
        asset: { id: 'preview-1', status: 'pending' },
        job: { id: 'job' },
        created: true,
      }),
    }
  );
  renderPanel({ scene: shown });
  const preview = row('Preview');
  const regenerate = await preview.findByRole('button', { name: 'Regenerate preview' });
  await waitFor(() => expect(regenerate).toBeEnabled());
  fireEvent.click(regenerate);

  expect(await preview.findByText('Queued.')).toBeVisible();
  expect(preview.getByText('Queued')).toBeVisible();
  expect(preview.queryByText('Ready')).toBeNull();
});

it('generates a scene cover from the current playback frame in the thumbnail row', async () => {
  let submitted: Record<string, unknown> | undefined;
  serve(async (request, path) => {
    if (request.method === 'POST') {
      submitted = await request.json();
      return Response.json({
        artwork: { assetId: 'frame-cover', status: 'pending' },
        asset: { id: 'frame-cover', status: 'pending' },
        job: { id: 'job' },
      });
    }
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/cover')) return Response.json({ status: 'missing', assetId: '' });
    return new Response(null, { status: 404 });
  });
  renderPanel({
    activeRenditionId: 'rendition-2',
    playbackPosition: { renditionId: 'rendition-2', timestampMs: 12_345 },
  });

  const thumbnail = row('Thumbnail / scene cover');
  const button = await thumbnail.findByRole('button', { name: 'Use current frame at 0:12' });
  expect(button).toHaveTextContent('Use current frame · 0:12');
  await waitFor(() => expect(button).toBeEnabled());
  fireEvent.click(button);

  await waitFor(() =>
    expect(submitted).toMatchObject({ renditionId: 'rendition-2', timestampMs: 12_345 })
  );
  expect(await thumbnail.findByText('Current frame queued.')).toBeVisible();
  // The separate default-thumbnail button is gone: Generate thumbnail is the same request.
  expect(screen.queryByRole('button', { name: /default thumbnail/i })).toBeNull();
});

it('does not use a stale playback frame after the active rendition changes', async () => {
  serve(async (request, path) => {
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/cover')) return Response.json({ status: 'missing', assetId: '' });
    return new Response(null, { status: 404 });
  });
  renderPanel({
    activeRenditionId: 'rendition-1',
    playbackPosition: { renditionId: 'rendition-2', timestampMs: 12_345 },
  });

  expect(await screen.findByRole('button', { name: 'Use current frame at 0:12' })).toBeDisabled();
});

it('regenerates only the chosen rendition preview and shows its queued state', async () => {
  vi.stubGlobal('crypto', { getRandomValues: crypto.getRandomValues.bind(crypto) });
  const writes: string[] = [];
  let queued = false;
  serve(async (request, path) => {
    if (request.method === 'POST') {
      writes.push(path);
      queued = true;
      return Response.json({
        asset: { id: 'preview-2', status: 'pending', error: {} },
        job: { id: 'job-1' },
      });
    }
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/artwork/scene/scene-1/cover'))
      return Response.json({ status: 'missing', assetId: '' });
    if (path.includes('/generated-assets/'))
      return Response.json({
        id: path.split('/').at(-1),
        status: queued ? 'pending' : 'ready',
        error: {},
      });
    return new Response(null, { status: 404 });
  });
  renderPanel();
  fireEvent.change(screen.getByLabelText('Media version'), { target: { value: 'rendition-2' } });
  const button = await screen.findByRole('button', { name: 'Regenerate preview' });
  await waitFor(() => expect(button).toBeEnabled());
  fireEvent.click(button);
  await waitFor(() =>
    expect(writes).toEqual(['/api/v1/libraries/main/generated-assets/preview-2/regenerate'])
  );
  expect(await row('Preview').findByText('Queued')).toBeInTheDocument();
  expect(row('Preview').getByRole('button', { name: 'Move to front: preview' })).toBeVisible();
});

it('creates only scrubber frames and leaves dependent timing to the server', async () => {
  const writes: Array<Record<string, unknown>> = [];
  serve(async (request, path) => {
    if (request.method === 'POST') {
      writes.push(await request.json());
      return Response.json({ asset: { id: 'sprite-new', status: 'pending' }, job: { id: 'job' } });
    }
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/cover')) return Response.json({ status: 'missing', assetId: '' });
    return Response.json({ id: path.split('/').at(-1), status: 'ready', error: {} });
  });
  renderPanel();
  fireEvent.click(screen.getByRole('button', { name: 'Generate scrubber' }));
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toMatchObject({
    type: 'sprite',
    renditionId: 'rendition-1',
    blobId: 'blob-1',
    width: 160,
    height: 90,
    intervalMs: 10000,
    columns: 6,
    rows: 1,
  });
  expect(await row('Scrubber frames and timing').findByText('Queued')).toBeVisible();
});

it('regenerates the scrubber from its frames once frames and timing are ready', async () => {
  const shown = sceneWithSeekAssets([
    { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
    { type: 'vtt', status: 'ready', assetId: 'vtt-1' },
  ]);
  const writes = serveScene(shown, { status: 'ready', assetId: 'cover-1' });
  renderPanel({ scene: shown });
  const regenerate = row('Scrubber frames and timing').getByRole('button', {
    name: 'Regenerate scrubber',
  });
  await waitFor(() => expect(regenerate).toBeEnabled());
  fireEvent.click(regenerate);
  await waitFor(() =>
    expect(writes.map(({ path }) => path)).toEqual([
      '/api/v1/libraries/main/generated-assets/sprite-1/regenerate',
    ])
  );
});

it('regenerates the current cover after metadata replaces a previously regenerated cover', async () => {
  const client = testClient();
  let coverId = 'cover-a';
  const writes: string[] = [];
  const reads: string[] = [];
  serve(async (request, path) => {
    if (request.method === 'POST') {
      writes.push(path);
      return Response.json({
        asset: { id: path.split('/').at(-2), status: 'ready' },
        job: { id: 'job' },
      });
    }
    reads.push(path);
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/cover')) return Response.json({ assetId: coverId, status: 'ready' });
    return Response.json({ id: path.split('/').at(-1), status: 'ready', error: {} });
  });
  renderPanel({}, client);
  const button = await screen.findByRole('button', { name: 'Regenerate thumbnail' });
  await waitFor(() => expect(button).toBeEnabled());
  fireEvent.click(button);
  await waitFor(() => expect(writes).toHaveLength(1));
  coverId = 'cover-b';
  await client.invalidateQueries({
    queryKey: queryKeys.catalogArtwork(sceneCoverTarget(scene.library.id, scene.id)),
  });
  await waitFor(() => expect(reads).toContain('/api/v1/libraries/main/generated-assets/cover-b'));
  await waitFor(() => expect(button).toBeEnabled());
  fireEvent.click(button);
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1]).toBe('/api/v1/libraries/main/generated-assets/cover-b/regenerate');
  coverId = '';
  await client.invalidateQueries({
    queryKey: queryKeys.catalogArtwork(sceneCoverTarget(scene.library.id, scene.id)),
  });
  expect(await screen.findByRole('button', { name: 'Generate thumbnail' })).toBeEnabled();
});

it('shows a failed output with its reason and refreshes the scene when the retry completes', async () => {
  let status = 'failed';
  const client = testClient();
  let sceneReads = 0;
  serve(async (request, path) => {
    if (request.method === 'POST') {
      status = 'pending';
      return Response.json({ asset: { id: 'preview-1', status }, job: { id: 'job' } });
    }
    if (path.endsWith('/scenes/scene-1')) {
      sceneReads++;
      return Response.json(scene);
    }
    if (path.endsWith('/cover')) return Response.json({ status: 'missing', assetId: '' });
    return Response.json({
      id: path.split('/').at(-1),
      status,
      error: { message: status === 'failed' ? 'Encoder exited before writing the preview.' : '' },
    });
  });
  renderPanel({}, client);
  const preview = row('Preview');
  expect(await preview.findByText('Encoder exited before writing the preview.')).toBeVisible();
  expect(preview.getByText('Failed')).toHaveAttribute(
    'title',
    'Encoder exited before writing the preview.'
  );
  fireEvent.click(preview.getByRole('button', { name: 'Generate preview' }));
  expect(await preview.findByText('Queued')).toBeVisible();
  const readsBeforeCompletion = sceneReads;
  status = 'ready';
  await client.invalidateQueries({ queryKey: queryKeys.generatedAsset('main', 'preview-1') });
  expect(await preview.findByText('Ready')).toBeVisible();
  await waitFor(() => expect(sceneReads).toBeGreaterThan(readsBeforeCompletion));
});

it('retires the temporary asset target after a newly generated cover is bound and then cleared', async () => {
  const client = testClient();
  let coverId = '';
  serve(async (request, path) => {
    if (request.method === 'POST') {
      coverId = 'new-cover';
      return Response.json({ asset: { id: coverId, status: 'ready' }, job: { id: 'job' } });
    }
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/cover'))
      return Response.json({ assetId: coverId, status: coverId ? 'ready' : 'missing' });
    return Response.json({ id: path.split('/').at(-1), status: 'ready', error: {} });
  });
  renderPanel({}, client);
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Generate thumbnail' })).toBeEnabled()
  );
  fireEvent.click(screen.getByRole('button', { name: 'Generate thumbnail' }));
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Regenerate thumbnail' })).toBeEnabled()
  );
  await waitFor(() =>
    expect(
      client.getQueryData(queryKeys.catalogArtwork(sceneCoverTarget(scene.library.id, scene.id)))
    ).toMatchObject({
      assetId: 'new-cover',
    })
  );
  coverId = '';
  await client.invalidateQueries({
    queryKey: queryKeys.catalogArtwork(sceneCoverTarget(scene.library.id, scene.id)),
  });
  expect(await screen.findByRole('button', { name: 'Generate thumbnail' })).toBeEnabled();
});

it('does not queue generation for offline locations or unknown asset status', async () => {
  const offline = structuredClone(scene);
  offline.editions[0].presentations[0].renditions.forEach(
    (rendition) => (rendition.availability[0].available = false)
  );
  const writes: string[] = [];
  serve(async (request, path) => {
    if (request.method === 'POST') writes.push(path);
    if (path.endsWith('/scenes/scene-1')) return Response.json(offline);
    return new Response(null, { status: 503 });
  });
  renderPanel({ scene: offline });
  expect(await row('Preview').findByText('Status unavailable')).toBeVisible();
  expect(row('Preview').getByRole('button', { name: 'Retry status check' })).toBeVisible();
  for (const button of screen.getAllByRole('button', {
    name: /^((Re)?[Gg]enerate|Move to front)/,
  }))
    expect(button).toBeDisabled();
  expect(writes).toEqual([]);
});

// The scrubber is the sprite and its timing (seek manifest). With the frames
// ready but the timing missing, its action creates the timing; with the timing queued, it moves
// it to the front. A ready sprite alone is not a ready scrubber.
it('creates the scrubber timing when only the frames are ready', async () => {
  const shown = sceneWithSeekAssets([{ type: 'sprite', status: 'ready', assetId: 'sprite-1' }]);
  const writes = serveScene(shown, { status: 'ready', assetId: 'cover-1' });
  renderPanel({ scene: shown });
  const generate = row('Scrubber frames and timing').getByRole('button', {
    name: 'Generate scrubber',
  });
  await waitFor(() => expect(generate).toBeEnabled());
  fireEvent.click(generate);
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].path).toBe('/api/v1/libraries/main/generated-assets/seek');
  expect(writes[0].body).toMatchObject({
    type: 'vtt',
    spriteAssetId: 'sprite-1',
    renditionId: 'rendition-1',
  });
});

it('moves queued scrubber timing to the front when the frames are ready', async () => {
  const shown = sceneWithSeekAssets([
    { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
    { type: 'vtt', status: 'pending', assetId: 'vtt-1' },
  ]);
  const writes = serveScene(shown, { status: 'ready', assetId: 'cover-1' });
  renderPanel({ scene: shown });
  const promote = row('Scrubber frames and timing').getByRole('button', {
    name: 'Move to front: scrubber',
  });
  await waitFor(() => expect(promote).toBeEnabled());
  fireEvent.click(promote);
  expect(await row('Scrubber frames and timing').findByText('Moved to the front.')).toBeVisible();
  expect(writes.map(({ path }) => path)).toEqual([
    '/api/v1/libraries/main/generated-assets/vtt-1/regenerate',
  ]);
});

it.each([
  [[{ type: 'sprite', status: 'pending', assetId: 'sprite-1' }], 'Queued'],
  [[{ type: 'sprite', status: 'ready', assetId: 'sprite-1' }], 'Missing'],
  [
    [
      { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
      { type: 'vtt', status: 'pending', assetId: 'vtt-1' },
    ],
    'Queued',
  ],
  [
    [
      { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
      { type: 'vtt', status: 'failed', assetId: 'vtt-1' },
    ],
    'Failed',
  ],
  [
    [
      { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
      { type: 'vtt', status: 'ready', assetId: 'vtt-1' },
    ],
    'Ready',
  ],
])(
  'labels the scrubber row from its timing once the frames are ready (%#)',
  async (assets, label) => {
    const shown = sceneWithSeekAssets(assets);
    serveScene(shown, { status: 'ready', assetId: 'cover-1' });
    renderPanel({ scene: shown });
    expect(await row('Scrubber frames and timing').findByText(label)).toBeVisible();
  }
);

// Each row says what the server did, not what the panel asked for. An output
// the server found already ready is not "Queued"; queued work already at a person's priority
// (created=false) is "already queued", not "moved to the front".
it('names what the server did in each row, not what the panel asked for', async () => {
  const pending = sceneWithSeekAssets([
    { type: 'preview', status: 'pending', assetId: 'preview-1' },
    { type: 'sprite', status: 'ready', assetId: 'sprite-1' },
    { type: 'vtt', status: 'ready', assetId: 'vtt-1' },
    { type: 'perceptual_fingerprint', status: 'ready', assetId: 'fingerprint-1' },
  ]);
  const writes = serveScene(
    pending,
    { status: 'missing', assetId: '' },
    {
      reply: (path) =>
        path.endsWith('/cover')
          ? {
              artwork: { status: 'ready', assetId: 'cover-1' },
              asset: { id: 'cover-1', status: 'ready' },
              job: { id: 'job' },
              created: false,
            }
          : { asset: { id: 'preview-1', status: 'pending' }, job: { id: 'job' }, created: false },
    }
  );
  renderPanel({ scene: pending });
  const generate = screen.getByRole('button', { name: 'Generate all missing' });
  await waitFor(() => expect(generate).toBeEnabled());
  fireEvent.click(generate);

  expect(await row('Thumbnail / scene cover').findByText('Already ready.')).toBeVisible();
  expect(await row('Preview').findByText('Already queued.')).toBeVisible();
  expect(screen.queryByText(/moved to the front|Queued\./)).toBeNull();
  expect(writes.map(({ path }) => path)).toEqual([
    '/api/v1/libraries/main/artwork/scene/scene-1/cover',
    '/api/v1/libraries/main/generated-assets/preview-1/regenerate',
  ]);
});

it('retries a cover status that could not be loaded from the thumbnail row', async () => {
  let coverFails = true;
  serve(async (_request, path) => {
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/cover'))
      return coverFails
        ? new Response(null, { status: 503 })
        : Response.json({ status: 'ready', assetId: 'cover-1' });
    return Response.json({ id: path.split('/').at(-1), status: 'ready', error: {} });
  });
  renderPanel();
  const thumbnail = row('Thumbnail / scene cover');
  expect(await thumbnail.findByText('Cover status could not be loaded.')).toBeVisible();
  expect(thumbnail.getByRole('button', { name: 'Generate thumbnail' })).toBeDisabled();
  coverFails = false;
  fireEvent.click(thumbnail.getByRole('button', { name: 'Retry cover status' }));
  const regenerate = await thumbnail.findByRole('button', { name: 'Regenerate thumbnail' });
  await waitFor(() => expect(regenerate).toBeEnabled());
});

// The thumbnail row offers the automatic frame cover over a cover a metadata agent
// supplied or a current frame set, and nowhere else: with no cover the row's own Generate
// makes it, and the automatic frame needs no second way to ask for it.
const automaticFrame = () =>
  row('Thumbnail / scene cover').queryByRole('group', { name: 'Automatic frame cover' });

// Catches the option missing over an agent's cover or a current frame, or losing its Missing
// badge, its state-named action or Use current frame beside it. About 0.1 s per case.
it.each([
  ['a metadata agent', 'provider-scene-cover-v1'],
  ['Use current frame', 'scene-current-frame-v1'],
])(
  'offers the automatic frame cover when the cover came from %s',
  async (_source, recipeVersion) => {
    serveScene(scene, { status: 'ready', assetId: 'cover-1', recipeVersion });
    renderPanel();
    const option = within(
      await row('Thumbnail / scene cover').findByRole('group', { name: 'Automatic frame cover' })
    );
    expect(option.getByText('Missing')).toBeVisible();
    const button = option.getByRole('button', { name: 'Generate automatic frame cover' });
    expect(button).toHaveTextContent('Generate');
    await waitFor(() => expect(button).toBeEnabled());
    // Use current frame stays beside it.
    expect(
      row('Thumbnail / scene cover').getByRole('button', {
        name: 'Play the scene to choose a current frame',
      })
    ).toBeVisible();
  }
);

// Catches the option offered where it would repeat the cover in use or the row's own Generate.
// About 0.1 s per case.
it.each([
  [
    'the cover is already the automatic frame',
    { status: 'ready', assetId: 'cover-1', recipeVersion: 'scene-cover-v1' },
  ],
  ['there is no cover', { status: 'missing', assetId: '', recipeVersion: '' }],
])('does not offer the automatic frame cover when %s', async (_case, cover) => {
  serveScene(scene, cover);
  renderPanel();
  const thumbnail = row('Thumbnail / scene cover');
  await waitFor(() =>
    expect(thumbnail.getByRole('button', { name: /^(Re)?[Gg]enerate thumbnail$/ })).toBeEnabled()
  );
  expect(automaticFrame()).toBeNull();
});

// Catches the option sending a frame (which would be a current-frame cover), its badge and
// action not following its own request (Queued, Move to front, Running), and the option staying
// once the server binds the frame. About 0.3 s.
it('asks for the automatic frame cover without a frame and follows its request', async () => {
  const client = testClient();
  let coverRecipe = 'provider-scene-cover-v1';
  let frameStatus = 'pending';
  const writes: Array<{ path: string; body: Record<string, unknown> }> = [];
  serve(async (request, path) => {
    if (request.method === 'POST') {
      const body = await request.json();
      writes.push({ path, body });
      return Response.json({
        artwork: { assetId: 'cover-1', status: 'ready', recipeVersion: 'provider-scene-cover-v1' },
        asset: { id: 'frame-1', status: 'pending' },
        job: { id: `job-${writes.length}` },
        created: true,
      });
    }
    if (path.endsWith('/scenes/scene-1')) return Response.json(scene);
    if (path.endsWith('/artwork/scene/scene-1/cover'))
      return Response.json(
        coverRecipe === 'scene-cover-v1'
          ? { assetId: 'frame-1', status: 'ready', recipeVersion: coverRecipe }
          : { assetId: 'cover-1', status: 'ready', recipeVersion: coverRecipe }
      );
    if (path.endsWith('/generated-assets/frame-1'))
      return Response.json({ id: 'frame-1', status: frameStatus, error: {} });
    return Response.json({ id: path.split('/').at(-1), status: 'ready', error: {} });
  });
  renderPanel({}, client);
  const group = await row('Thumbnail / scene cover').findByRole('group', {
    name: 'Automatic frame cover',
  });
  const option = within(group);
  const generate = option.getByRole('button', { name: 'Generate automatic frame cover' });
  await waitFor(() => expect(generate).toBeEnabled());
  fireEvent.click(generate);

  // The request names no frame: the server makes the scene's automatic frame.
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0].path).toBe('/api/v1/libraries/main/artwork/scene/scene-1/cover');
  expect(Object.keys(writes[0].body)).toEqual(['idempotencyKey']);
  expect(await option.findByText('Queued.')).toBeVisible();
  expect(option.getByText('Queued')).toBeVisible();
  // The row's own badge still shows the cover in use, the agent's.
  expect(row('Thumbnail / scene cover').getAllByText('Ready')).toHaveLength(1);

  // Queued, its action moves it to the front through the asset's own regenerate.
  const promote = option.getByRole('button', { name: 'Move to front: automatic frame cover' });
  await waitFor(() => expect(promote).toBeEnabled());
  fireEvent.click(promote);
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1].path).toBe('/api/v1/libraries/main/generated-assets/frame-1/regenerate');
  expect(await option.findByText('Moved to the front.')).toBeVisible();

  frameStatus = 'running';
  await client.invalidateQueries({ queryKey: queryKeys.generatedAsset('main', 'frame-1') });
  expect(await option.findByText('Running')).toBeVisible();
  expect(option.getByRole('button', { name: 'Regenerate automatic frame cover' })).toBeDisabled();

  // Once the frame is ready the server binds it, and the option goes.
  frameStatus = 'ready';
  coverRecipe = 'scene-cover-v1';
  await client.invalidateQueries({ queryKey: queryKeys.generatedAsset('main', 'frame-1') });
  await waitFor(() => expect(automaticFrame()).toBeNull());
  expect(writes).toHaveLength(2);
});

// Catches the footer's Generate all missing replacing an agent's ready cover through the option:
// the option is a person's single choice, never part of a batch. About 0.1 s.
it('leaves an agent cover alone when generating all missing outputs', async () => {
  const writes = serveScene(scene, {
    status: 'ready',
    assetId: 'cover-1',
    recipeVersion: 'provider-scene-cover-v1',
  });
  renderPanel();
  await row('Thumbnail / scene cover').findByRole('group', { name: 'Automatic frame cover' });
  const generate = screen.getByRole('button', { name: 'Generate all missing' });
  await waitFor(() => expect(generate).toBeEnabled());
  fireEvent.click(generate);
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes.some(({ path }) => path.endsWith('/artwork/scene/scene-1/cover'))).toBe(false);
  expect(
    within(automaticFrame()!).getByRole('button', { name: 'Generate automatic frame cover' })
  ).toBeVisible();
});

// Catches the option queuing without a video file to take a frame from, or repeating the row's
// reason. About 0.1 s.
it('disables the automatic frame cover without an available video file', async () => {
  const offline = structuredClone(scene);
  offline.editions[0].presentations[0].renditions.forEach(
    (rendition) => (rendition.availability[0].available = false)
  );
  serveScene(offline, {
    status: 'ready',
    assetId: 'cover-1',
    recipeVersion: 'provider-scene-cover-v1',
  });
  renderPanel({ scene: offline });
  const thumbnail = row('Thumbnail / scene cover');
  expect(
    await thumbnail.findByText(
      'An available video file is required. Check this location before retrying.'
    )
  ).toBeVisible();
  const option = within(await thumbnail.findByRole('group', { name: 'Automatic frame cover' }));
  expect(option.getByRole('button', { name: 'Generate automatic frame cover' })).toBeDisabled();
  // The row says why once; the option does not repeat it.
  expect(
    thumbnail.getAllByText(
      'An available video file is required. Check this location before retrying.'
    )
  ).toHaveLength(1);
});
