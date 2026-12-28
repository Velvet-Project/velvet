import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

import { mockViewportWidth } from '../../../../test/mockViewportWidth';
import GpuQuarantineAdmin from '../GpuQuarantineAdmin';

vi.mock('@tanstack/react-router', () => ({
  Link: ({
    children,
    to,
    params,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & {
    to: string;
    params?: Record<string, string>;
  }) => (
    <a href={to.replace('$id', params?.id ?? '')} {...props}>
      {children}
    </a>
  ),
}));

afterEach(() => vi.restoreAllMocks());

interface Entry {
  blobId: string;
  decision: string;
  [key: string]: unknown;
}

const heavy: Entry = {
  blobId: 'blob-8k',
  sceneId: 'scene-8k',
  sceneTitle: 'Rooftop sunrise',
  libraryId: 'library-1',
  fileName: 'rooftop_8k_180_sbs.mp4',
  sourceClass: 'hevc-8bit-beyond_uhd-vr',
  media: { codec: 'hevc', width: 8192, height: 4096, bitDepth: 8, vr: true },
  operation: 'stereo_preview',
  device: '/dev/dri/renderD128',
  trigger: 'stall_timeout',
  source: 'generated_assets',
  firstStalledAt: '2026-11-19T09:30:00Z',
  lastStalledAt: '2026-11-19T10:47:00Z',
  stalls: 2,
  decision: 'pending',
};

const kept: Entry = {
  ...heavy,
  blobId: 'blob-kept',
  sceneId: undefined,
  sceneTitle: undefined,
  fileName: 'orphan.mkv',
  media: undefined,
  sourceClass: 'av1-10bit-uhd',
  operation: 'playback_transcode',
  device: 'cuda:0',
  stalls: 1,
  decision: 'keep_cpu',
  decidedAt: '2026-11-19T11:00:00Z',
};

const failing: Entry = {
  ...heavy,
  blobId: 'blob-failing',
  sceneTitle: 'Harbor at dusk',
  sceneId: 'scene-dusk',
  fileName: 'harbour.mp4',
  decision: 'gpu_failing',
  gpuRecovered: true,
};

const numbered = (count: number): Entry[] =>
  Array.from({ length: count }, (_, index) => ({
    ...heavy,
    blobId: `blob-${String(index).padStart(3, '0')}`,
    sceneId: `scene-${index}`,
    sceneTitle: `Scene ${index}`,
    fileName: `file-${index}.mp4`,
  }));

interface Server {
  decisions: { blobIds: string[]; decision: string }[];
  lists: URLSearchParams[];
}

/**
 * A server holding entries, served 100 a page with a cursor, filtered by decision. failBatch,
 * when set, fails that decision request (0-based).
 */
const serve = (entries: Entry[], failBatch?: number): Server => {
  const server: Server = { decisions: [], lists: [] };
  let current = entries;
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    if (request.method === 'POST') {
      const body = (await request.json()) as { blobIds: string[]; decision: string };
      const index = server.decisions.push(body) - 1;
      if (index === failBatch)
        return Response.json({ error: { code: 'internal_error', message: 'No' } }, { status: 500 });
      if (body.decision === 'allow_gpu')
        current = current.filter((item) => !body.blobIds.includes(item.blobId));
      return Response.json({
        changed: body.blobIds,
        quarantinedFiles: current.length,
        awaitingReview: 0,
      });
    }
    const query = new URL(request.url).searchParams;
    server.lists.push(query);
    const decision = query.get('decision');
    const matching = decision ? current.filter((item) => item.decision === decision) : current;
    const start = Number(query.get('cursor') || 0);
    const limit = Number(query.get('limit') || 100);
    const page = matching.slice(start, start + limit);
    const next = start + limit < matching.length ? String(start + limit) : undefined;
    const count = (value: string) => current.filter((item) => item.decision === value).length;
    return Response.json({
      items: page,
      nextCursor: next,
      quarantinedFiles: current.length,
      awaitingReview: count('pending'),
      gpuFailing: count('gpu_failing'),
      keptOnCpu: count('keep_cpu'),
    });
  });
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <GpuQuarantineAdmin />
    </QueryClientProvider>
  );
  return server;
};

it.each([1024, 1600])(
  'lists each quarantined file with its scene, source, work, device, time, count and status at %ipx',
  async (width) => {
    mockViewportWidth(width);
    serve([heavy, failing, kept]);
    const table = await screen.findByRole('table', { name: 'Files kept off the GPU' });
    const rows = within(table).getAllByRole('row');
    expect(rows).toHaveLength(4);
    const first = rows[1];
    expect(within(first).getByRole('link', { name: 'Rooftop sunrise' })).toHaveAttribute(
      'href',
      '/scene/scene-8k'
    );
    expect(first).toHaveTextContent('rooftop_8k_180_sbs.mp4');
    expect(first).toHaveTextContent('8K HEVC 8-bit VR');
    expect(first).toHaveTextContent('VR preview');
    expect(first).toHaveTextContent('/dev/dri/renderD128');
    expect(first).toHaveTextContent('Awaiting review');
    if (width === 1024) {
      expect(within(first).getByText('2')).not.toBeVisible();
      fireEvent.click(within(first).getByText('Details'));
    }
    expect(within(first).getByText('2')).toBeVisible();
    // A file of a GPU that was failing says so, and when that GPU has recovered since; it waits
    // for a decision like any other, and may still be kept on the CPU.
    expect(rows[2]).toHaveTextContent('GPU was failing');
    expect(rows[2]).toHaveTextContent('The GPU has recovered since');
    expect(first).not.toHaveTextContent('The GPU has recovered since');
    expect(
      within(rows[2]).getByRole('button', { name: 'Keep Harbor at dusk on CPU' })
    ).toBeVisible();
    // A file no scene uses is named by its file; without media its class shows as sent.
    const third = rows[3];
    expect(third).toHaveTextContent('orphan.mkv');
    expect(third).toHaveTextContent('av1-10bit-uhd');
    expect(third).toHaveTextContent('Kept on CPU');
    expect(
      within(third).queryByRole('button', { name: /Keep orphan\.mkv on CPU/ })
    ).not.toBeInTheDocument();
  }
);

it('allows one file on the GPU again and keeps several on the CPU at once', async () => {
  const server = serve([heavy, kept]);
  fireEvent.click(
    await screen.findByRole('button', { name: 'Allow GPU again for Rooftop sunrise' })
  );
  await waitFor(() =>
    expect(server.decisions).toEqual([{ decision: 'allow_gpu', blobIds: ['blob-8k'] }])
  );
  await waitFor(() =>
    expect(screen.queryByRole('link', { name: 'Rooftop sunrise' })).not.toBeInTheDocument()
  );

  fireEvent.click(screen.getByRole('checkbox', { name: 'Select all files' }));
  expect(screen.getByText('1 file selected')).toBeVisible();
  const toolbar = screen.getByRole('toolbar', { name: 'Selected files' });
  fireEvent.click(within(toolbar).getByRole('button', { name: 'Keep on CPU' }));
  await waitFor(() => expect(server.decisions).toHaveLength(2));
  expect(server.decisions[1]).toEqual({ decision: 'keep_cpu', blobIds: ['blob-kept'] });
});

it('pages through every file and narrows the list by status', async () => {
  const server = serve([...numbered(150), failing, kept]);
  const table = await screen.findByRole('table', { name: 'Files kept off the GPU' });
  expect(within(table).getAllByRole('row')).toHaveLength(101);
  expect(screen.getByText('Showing 100 of 152 files.')).toBeVisible();
  fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
  await waitFor(() => expect(within(table).getAllByRole('row')).toHaveLength(153));
  expect(server.lists.at(-1)?.get('cursor')).toBe('100');
  expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();

  fireEvent.change(screen.getByRole('combobox', { name: 'Filter by status' }), {
    target: { value: 'gpu_failing' },
  });
  await waitFor(() => expect(server.lists.at(-1)?.get('decision')).toBe('gpu_failing'));
  await waitFor(() =>
    expect(
      within(screen.getByRole('table', { name: 'Files kept off the GPU' })).getAllByRole('row')
    ).toHaveLength(2)
  );
  expect(screen.getByRole('link', { name: 'Harbor at dusk' })).toBeVisible();

  fireEvent.change(screen.getByRole('combobox', { name: 'Filter by status' }), {
    target: { value: 'keep_cpu' },
  });
  await waitFor(() => expect(screen.getByText('orphan.mkv')).toBeVisible());
});

it('sends a large selection 100 at a time and keeps a failed batch selected', async () => {
  const server = serve(numbered(250), 1);
  await screen.findByRole('table', { name: 'Files kept off the GPU' });
  fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
  await waitFor(() => expect(screen.getByRole('button', { name: 'Load more' })).toBeEnabled());
  fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
  await waitFor(() =>
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument()
  );
  fireEvent.click(screen.getByRole('checkbox', { name: 'Select all files' }));
  expect(screen.getByText('250 files selected')).toBeVisible();
  const toolbar = screen.getByRole('toolbar', { name: 'Selected files' });
  fireEvent.click(within(toolbar).getByRole('button', { name: 'Keep on CPU' }));
  await waitFor(() => expect(server.decisions).toHaveLength(3));
  expect(server.decisions.map((decision) => decision.blobIds.length)).toEqual([100, 100, 50]);
  expect(server.decisions[1].blobIds[0]).toBe('blob-100');
  const alert = await screen.findByRole('alert');
  expect(alert).toHaveTextContent(
    'Files 101 to 200 of the selection could not be saved. They stay selected; try again.'
  );
  await waitFor(() => expect(screen.getByText('100 files selected')).toBeVisible());
  expect(screen.getByRole('checkbox', { name: 'Select Scene 150' })).toBeChecked();
  expect(screen.getByRole('checkbox', { name: 'Select Scene 0' })).not.toBeChecked();
});

it('says so when no file is kept off the GPU', async () => {
  serve([]);
  expect(await screen.findByText('No files are kept off the GPU.')).toBeVisible();
  expect(screen.queryByRole('table')).not.toBeInTheDocument();
});
