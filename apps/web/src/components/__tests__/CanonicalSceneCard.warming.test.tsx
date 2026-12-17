import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, cleanup } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import CanonicalSceneCard from '../CanonicalSceneCard';
import { clearPlaybackSessions } from '../../platform/velvet/playbackSessions';
import {
  getCanonicalScene,
  resolveCanonicalPlayback,
  type CanonicalSceneListItem,
} from '../../platform/velvet/canonicalScenesSdk';

vi.mock('@tanstack/react-router', () => ({
  Link: ({
    to,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & {
    to: string;
    params?: unknown;
    search?: unknown;
  }) => {
    delete props.params;
    delete props.search;
    return <a href={to} {...props} />;
  },
}));
vi.mock('../SceneCardPreview', () => ({
  useSceneCardPreview: () => ({ interactions: {}, preview: null }),
}));
vi.mock('../PolicyImage', () => ({ default: () => null }));
vi.mock('../../platform/velvet/canonicalScenesSdk', () => ({
  getCanonicalScene: vi.fn(),
  resolveCanonicalPlayback: vi
    .fn()
    .mockResolvedValue({ sessionId: 'warm', masterManifestUrl: '/master.m3u8' }),
  resolveCanonicalSceneAlias: vi.fn(),
  isCanonicalPlaybackReady: vi.fn().mockResolvedValue(true),
  revokeCanonicalPlayback: vi.fn().mockResolvedValue(undefined),
}));
const progress = vi.hoisted(() => vi.fn());
vi.mock('../../app/context/SceneCardProgressProvider', () => ({ useSceneCardProgress: progress }));
const scene = {
  id: '00000000-0000-4000-8000-000000000001',
  title: 'Scene',
  studios: [],
  performers: [],
  durationMs: 0,
} as CanonicalSceneListItem;
let client: QueryClient;
const renderCard = (item = scene) =>
  render(
    <QueryClientProvider client={client}>
      <CanonicalSceneCard scene={item} imagesAllowed />
    </QueryClientProvider>
  );
beforeEach(() => {
  vi.useFakeTimers();
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  vi.mocked(getCanonicalScene).mockResolvedValue({
    editions: [
      {
        id: 'edition',
        presentations: [
          {
            id: 'presentation',
            renditions: [
              { id: 'offline', availability: [{ available: false }] },
              { id: 'selected', availability: [{ available: true }] },
            ],
          },
        ],
      },
    ],
  } as Awaited<ReturnType<typeof getCanonicalScene>>);
});
afterEach(async () => {
  cleanup();
  client.clear();
  clearPlaybackSessions();
  await vi.advanceTimersByTimeAsync(0);
  vi.useRealTimers();
  vi.clearAllMocks();
});

it.each(['mouse', 'focus', 'touch'])('warms only after a short %s dwell', async (intent) => {
  renderCard();
  const card = screen.getByRole('link', { name: 'Open Scene' });
  if (intent === 'mouse') fireEvent.mouseEnter(card);
  if (intent === 'focus') fireEvent.focus(card);
  if (intent === 'touch') fireEvent.touchStart(card);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(249);
  });
  expect(resolveCanonicalPlayback).not.toHaveBeenCalled();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  // The session code loads on the dwell, alongside the scene.
  await vi.waitFor(() => expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(1));
  expect(resolveCanonicalPlayback).toHaveBeenCalledWith(
    scene.id,
    expect.objectContaining({
      editionId: 'edition',
      presentationId: 'presentation',
    })
  );
  // A warmed card asks for Auto, so the later Auto play can reuse it.
  expect(vi.mocked(resolveCanonicalPlayback).mock.calls[0][1]).not.toHaveProperty('renditionId');
});

it('cancels pending player and detail warming when the document scrolls', async () => {
  renderCard();
  fireEvent.mouseEnter(screen.getByRole('link', { name: 'Open Scene' }));
  fireEvent.scroll(document);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(300);
  });
  expect(getCanonicalScene).not.toHaveBeenCalled();
  expect(resolveCanonicalPlayback).not.toHaveBeenCalled();
});

it('does not warm a passing pointer or scrolling touch', async () => {
  renderCard();
  const card = screen.getByRole('link', { name: 'Open Scene' });
  fireEvent.mouseEnter(card);
  fireEvent.mouseLeave(card);
  fireEvent.touchStart(card);
  fireEvent.touchMove(card);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(500);
  });
  expect(resolveCanonicalPlayback).not.toHaveBeenCalled();
});

it('does not start a session if intent ends while scene details are loading', async () => {
  let finish!: (value: Awaited<ReturnType<typeof getCanonicalScene>>) => void;
  const sceneDetails = await vi.mocked(getCanonicalScene)('scene');
  vi.mocked(getCanonicalScene).mockReturnValueOnce(
    new Promise((resolve) => {
      finish = resolve;
    })
  );
  renderCard();
  const card = screen.getByRole('link', { name: 'Open Scene' });
  fireEvent.mouseEnter(card);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(250);
  });
  fireEvent.mouseLeave(card);
  await act(async () => {
    finish(sceneDetails);
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(resolveCanonicalPlayback).not.toHaveBeenCalled();
});

it('warms a VR conversion at the saved position instead of processing from zero', async () => {
  progress.mockReturnValueOnce({ positionSeconds: 164.5, durationSeconds: 380, completed: false });
  renderCard({ ...scene, isVr: true });
  fireEvent.mouseEnter(screen.getByRole('link', { name: 'Open Scene' }));
  await act(async () => {
    await vi.advanceTimersByTimeAsync(250);
  });
  await vi.waitFor(() =>
    expect(resolveCanonicalPlayback).toHaveBeenCalledWith(
      scene.id,
      expect.objectContaining({ startPositionMs: 164500 })
    )
  );
});
