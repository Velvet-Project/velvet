import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import type { CanonicalSceneListItem } from '../../../platform/velvet/canonicalScenesSdk';
import type { CoreResumeProtection } from '../../../modules/playback/coreResumeProtection';
import ClipViewer from '../ClipViewer';

const { read, clearSession, activateSession, reduce } = vi.hoisted(() => ({
  read: vi.fn(),
  clearSession: vi.fn(),
  activateSession: vi.fn(),
  reduce: vi.fn(),
}));
vi.mock('../../../hooks/useSharedMediaQuery', () => ({ useSharedMediaQuery: reduce }));
vi.mock('../../context/PersistentMiniPlayerProvider', () => ({
  usePersistentMiniPlayer: () => ({ clearSession, activateSession }),
}));
vi.mock('../../../platform/velvet/canonicalSceneQueries', () => ({
  canonicalSceneQueryOptions: (id: string) => ({
    queryKey: ['scene', id],
    queryFn: ({ signal }: { signal: AbortSignal }) => read(id, signal),
  }),
}));
vi.mock('../../../modules/playback/useScenePlayback', () => ({
  useScenePlayback: () => ({ ready: true, startSeconds: 15, keepSavedResume: true }),
}));
vi.mock('../../../components/CanonicalPlaybackPlayer', () => ({
  default: (p: {
    sceneId: string;
    autoPlay: boolean;
    onReady: (video: HTMLVideoElement | null) => void;
    initialPosition: number;
    keepSavedResume: boolean;
    onPlaybackStateChange: (playing: boolean, play?: CoreResumeProtection) => void;
  }) => (
    <video
      onPause={() => p.onPlaybackStateChange(false, { sceneId: p.sceneId, privacyMark: 7 })}
      ref={p.onReady}
      data-testid="active"
      data-id={p.sceneId}
      data-auto={String(p.autoPlay)}
      data-start={p.initialPosition}
      data-protect={String(p.keepSavedResume)}
    />
  ),
}));
const items = (...ids: string[]) =>
  ids.map((id) => ({ id, libraryId: 'lib', title: id }) as CanonicalSceneListItem);
const detail = (id: string) => ({
  id,
  contentType: 'scene',
  library: { id: 'lib' },
  editions: [
    {
      id: 'e',
      presentations: [
        {
          id: 'p',
          kind: 'flat',
          stereoLayout: 'mono',
          renditions: [
            {
              durationMs: 90000,
              width: 720,
              height: 1280,
              id: 'r',
              availability: [{ available: true }],
            },
          ],
        },
      ],
    },
  ],
});
beforeEach(() => {
  reduce.mockReturnValue(false);
  read.mockImplementation(async (id: string) => detail(id));
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.clearAllMocks();
});
function setup() {
  const client = new QueryClient();
  const props = {
    onClose: vi.fn(),
    pending: false,
    hasNext: true,
    hasPrevious: true,
    loadNext: vi.fn(async () => {}),
    loadPrevious: vi.fn(async () => {}),
  };
  const tree = (...ids: string[]) => (
    <QueryClientProvider client={client}>
      <ClipViewer {...props} items={items(...ids)} />
    </QueryClientProvider>
  );
  const { rerender } = render(tree('one', 'two'));
  return { ...props, page: (...ids: string[]) => rerender(tree(...ids)) };
}
it('swipes one player at a time, keeps resume protection and steps across cursor pages', async () => {
  const view = setup();
  const first = await screen.findByTestId('active');
  expect(first.dataset).toMatchObject({ id: 'one', start: '15', protect: 'true', auto: 'true' });
  expect(clearSession).toHaveBeenCalled();
  fireEvent.touchStart(first, { touches: [{ clientX: 10, clientY: 180 }] });
  fireEvent.touchEnd(first, { changedTouches: [{ clientX: 12, clientY: 70 }] });
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('two'));
  fireEvent.click(screen.getByText('Next'));
  expect(view.loadNext).toHaveBeenCalledOnce();
  view.page('two', 'three');
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('three'));
  fireEvent.click(screen.getByText('Previous'));
  fireEvent.click(screen.getByText('Previous'));
  expect(view.loadPrevious).toHaveBeenCalledOnce();
  view.page('one', 'two');
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('one'));
});
it('hands just the current vertical clip to the portrait mini player on explicit minimize', async () => {
  const { onClose } = setup();
  await screen.findByTestId('active');
  fireEvent.click(screen.getByText('Next'));
  await waitFor(() => expect(screen.getByTestId('active')).toHaveAttribute('data-id', 'two'));
  const video = screen.getByTestId('active') as HTMLVideoElement;
  video.currentTime = 27;
  Object.defineProperty(video, 'paused', { value: false });
  fireEvent.pause(video);
  expect(activateSession).not.toHaveBeenCalled();
  const minimize = screen.getByRole('button', { name: 'Go to mini player' });
  expect(minimize.parentElement).toBe(screen.getByRole('heading', { name: 'two' }).parentElement);
  expect(minimize.closest('.clip-stage')).toBeNull();
  fireEvent.click(minimize);
  expect(activateSession).toHaveBeenCalledWith(
    expect.objectContaining({
      sceneId: 'two',
      libraryId: 'lib',
      editionId: 'e',
      presentationId: 'p',
      renditionId: 'r',
      currentTime: 27,
      duration: 90,
      isPlaying: true,
      portraitRatio: 9 / 16,
      keepSavedResume: true,
      // Whether the play was private goes along.
      coreResumeProtection: { sceneId: 'two', privacyMark: 7 },
    })
  );
  expect(onClose).toHaveBeenCalledOnce();
});

it('closes a vertical clip without sending it to the dock', async () => {
  const { onClose } = setup();
  await screen.findByTestId('active');
  fireEvent.click(screen.getByText('Close'));
  expect(activateSession).not.toHaveBeenCalled();
  expect(onClose).toHaveBeenCalledOnce();
});

it('refuses playback after access to a warmed item is revoked', async () => {
  setup();
  const video = await screen.findByTestId('active');
  expect(read).not.toHaveBeenCalledWith('two', expect.anything());
  fireEvent.playing(video);
  await waitFor(() => expect(read).toHaveBeenCalledWith('two', expect.anything()));
  read.mockRejectedValue(new Error('revoked'));
  fireEvent.click(screen.getByText('Next'));
  await screen.findByRole('alert');
  expect(screen.queryByTestId('active')).toBeNull();
});
it('disables autoplay and speculation for reduced motion', async () => {
  reduce.mockReturnValue(true);
  setup();
  const video = await screen.findByTestId('active');
  expect(video.dataset.auto).toBe('false');
  fireEvent.playing(video);
  expect(read).toHaveBeenCalledTimes(1);
});
it('advances once on natural end, including while the next cursor page loads', async () => {
  const view = setup();
  const finish = (video: HTMLElement) => {
    Object.defineProperty(video, 'ended', { value: true });
    fireEvent.ended(video);
  };
  finish(await screen.findByTestId('active'));
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('two'));
  expect(view.loadNext).toHaveBeenCalledOnce();
  finish(screen.getByTestId('active'));
  expect(view.loadNext).toHaveBeenCalledOnce();
  view.page('two', 'three');
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('three'));
});

it('stays on a vertical whose loop runs to its end, until the loop is cleared', async () => {
  setup();
  const video = await screen.findByTestId('active');
  const player = video.parentElement!;
  player.toggleAttribute('data-ab-loop', true);
  Object.defineProperty(video, 'ended', { value: true });
  fireEvent.ended(video);
  expect(screen.getByTestId('active').dataset.id).toBe('one');
  player.toggleAttribute('data-ab-loop', false);
  fireEvent.ended(video);
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('two'));
});

it('starts on the chosen vertical and lets the viewer retry a failed tail', async () => {
  const client = new QueryClient();
  const loadNext = vi.fn(async () => {});
  const view = (nextFailed: boolean) => (
    <QueryClientProvider client={client}>
      <ClipViewer
        items={items('one', 'two')}
        initialId="two"
        onClose={vi.fn()}
        hasNext
        loadNext={loadNext}
        nextFailed={nextFailed}
      />
    </QueryClientProvider>
  );
  const { rerender } = render(view(false));
  expect((await screen.findByTestId('active')).dataset.id).toBe('two');
  expect(loadNext).toHaveBeenCalledOnce();
  rerender(view(true));
  fireEvent.click(screen.getByText('Retry next'));
  expect(loadNext).toHaveBeenCalledTimes(2);
  expect(screen.getByTestId('active').dataset.id).toBe('two');
});

it('keeps arrow navigation when the player appends its layout to the dialog', async () => {
  setup();
  await screen.findByTestId('active');
  expect(document.activeElement).toBe(screen.getByText('Close'));
  const next = screen.getByText('Next');
  next.closest('dialog')!.append(document.createElement('div'));
  fireEvent.keyDown(next, { key: 'ArrowDown' });
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('two'));
  fireEvent.keyDown(screen.getByText('Previous'), { key: 'ArrowUp' });
  await waitFor(() => expect(screen.getByTestId('active').dataset.id).toBe('one'));
});
