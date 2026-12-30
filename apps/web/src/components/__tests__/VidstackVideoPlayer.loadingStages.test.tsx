import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';

const source = vi.hoisted(() => ({
  current: {} as Record<string, unknown>,
  retry: vi.fn(),
}));

const quality = vi.hoisted(() => vi.fn());
vi.mock('../../hooks/useNetworkQuality', () => ({ useNetworkQuality: quality }));

vi.mock('../../hooks/useCanonicalPlaybackSource', () => ({
  useCanonicalPlaybackSource: () => ({
    plan: null,
    source: null,
    failed: false,
    failure: null,
    stage: null,
    retry: source.retry,
    restartAt: vi.fn(),
    handleSourceFailure: vi.fn().mockResolvedValue(false),
    startPosition: undefined,
    streamStart: 0,
    watchDirectPlay: false,
    offerColorFix: false,
    reportDirectPlayFailure: vi.fn(),
    ...source.current,
  }),
}));

vi.mock('@vidstack/react', () => ({
  MediaPlayer: ({ children }: React.PropsWithChildren<Record<string, unknown>>) => (
    <div data-testid="mock-media-player" data-media-player="">
      {children}
    </div>
  ),
  SeekButton: ({ seconds, ...props }: React.PropsWithChildren<{ seconds: number }>) => (
    <button data-seconds={seconds} {...props} />
  ),
  Poster: () => <div data-testid="mock-poster" />,
  MediaProvider: ({ children }: React.PropsWithChildren) => (
    <div>
      {children}
      <video data-testid="mock-media-provider" />
    </div>
  ),
  Track: () => null,
  isHLSProvider: () => false,
}));

vi.mock('@vidstack/react/player/layouts/default', () => ({
  DefaultVideoLayout: () => <div data-testid="mock-default-video-layout" />,
  DefaultMenuItem: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  defaultLayoutIcons: {},
}));

describe('VidstackVideoPlayer resolving its own session (mini player)', () => {
  afterEach(() => {
    source.current = {};
    vi.clearAllMocks();
  });

  it.each([
    ['a converted video', { plan: { intent: 'transcode' } }, true],
    [
      'a copied video with converted sound',
      { plan: { intent: 'transcode' }, watchDirectPlay: true },
      false,
    ],
    ['the file itself', { plan: { intent: 'direct' }, watchDirectPlay: true }, false],
  ])('looks for a standstill of the line only in %s', (_name, session, converted) => {
    source.current = session;
    render(<VidstackVideoPlayer src="" sceneId="scene" autoPlay />);
    expect(quality.mock.lastCall?.[1]).toMatchObject({ converted });
  });

  it('names the session stage in the player chrome', () => {
    source.current = { stage: 'starting_conversion' };
    render(<VidstackVideoPlayer src="" sceneId="scene" autoPlay />);
    expect(screen.getByTestId('video-recovery-announcement')).toHaveTextContent('Preparing…');
    expect(screen.queryByTestId('player-loading-stage')).toBeNull();
  });

  it('says why its session failed and retries it', () => {
    source.current = { stage: 'preparing' };
    const { rerender } = render(<VidstackVideoPlayer src="" sceneId="scene" autoPlay />);
    // The preparation fails after the player mounted.
    source.current = { failed: true, failure: 'no_response' };
    rerender(<VidstackVideoPlayer src="" sceneId="scene" autoPlay />);
    expect(screen.getByRole('alert')).toHaveTextContent("The server didn't respond.");
    expect(screen.queryByText('Playback interrupted')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(source.retry).toHaveBeenCalledTimes(1);
  });
});
