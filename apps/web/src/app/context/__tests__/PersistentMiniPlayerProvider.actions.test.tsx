import React from 'react';
import { act, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { createPlaybackTrustRuntime } from '../../../utils/playbackTrust';
import {
  PersistentMiniPlayerProvider,
  usePersistentMiniPlayer,
  usePersistentMiniPlayerActions,
  type PersistentMiniPlayerSession,
} from '../PersistentMiniPlayerProvider';

const session: PersistentMiniPlayerSession = {
  sceneId: 'scene-1',
  src: '/media/scene-1.m3u8',
  textTracks: [],
  currentTime: 0,
  isPlaying: true,
  dockCorner: 'bottom-right',
};

describe('PersistentMiniPlayerProvider actions context', () => {
  it('keeps action-only consumers out of player state updates', () => {
    let actionRenders = 0;
    let actions: ReturnType<typeof usePersistentMiniPlayerActions> | null = null;

    const ActionsConsumer = React.memo(function ActionsConsumer() {
      actionRenders += 1;
      actions = usePersistentMiniPlayerActions();
      return null;
    });

    function StateConsumer() {
      const { session: current } = usePersistentMiniPlayer();
      return <span data-testid="time">{current ? String(current.currentTime) : 'none'}</span>;
    }

    render(
      <PersistentMiniPlayerProvider>
        <ActionsConsumer />
        <StateConsumer />
      </PersistentMiniPlayerProvider>
    );

    const initialActions = actions!;
    const rendersAfterMount = actionRenders;

    act(() => initialActions.activateSession(session));
    act(() => initialActions.updateSessionPlayback('scene-1', 12));
    act(() => initialActions.handleRouteChange('/scenes'));

    expect(screen.getByTestId('time')).toHaveTextContent('12');
    expect(actionRenders).toBe(rendersAfterMount);
    expect(actions).toBe(initialActions);
  });

  it('exposes the same current actions through the combined hook', () => {
    let combined: ReturnType<typeof usePersistentMiniPlayer> | null = null;
    let actions: ReturnType<typeof usePersistentMiniPlayerActions> | null = null;

    function Consumer() {
      combined = usePersistentMiniPlayer();
      actions = usePersistentMiniPlayerActions();
      return null;
    }

    render(
      <PersistentMiniPlayerProvider>
        <Consumer />
      </PersistentMiniPlayerProvider>
    );

    act(() => actions!.activateSession(session));
    expect(combined!.session?.sceneId).toBe('scene-1');
    expect(combined!.activateSession).toBe(actions!.activateSession);
    act(() => actions!.clearSession());
    expect(combined!.session).toBeNull();
  });
});

it('hands back the resume target when the mini player has not reached metadata', () => {
  let continuity!: ReturnType<typeof usePersistentMiniPlayer>;
  function Consumer() {
    continuity = usePersistentMiniPlayer();
    return null;
  }
  render(
    <PersistentMiniPlayerProvider>
      <Consumer />
    </PersistentMiniPlayerProvider>
  );
  const media = document.createElement('video');
  Object.defineProperty(media, 'paused', { value: false });
  const detach = createPlaybackTrustRuntime({}).attachMedia(media, {
    source: '/video.mp4',
    initialPosition: 1800,
    duration: 3600,
    autoPlay: false,
    requestPlay: vi.fn(),
    reload: vi.fn(),
    onRecoveryChange: vi.fn(),
  });

  try {
    act(() => continuity.activateSession({ ...session, currentTime: 1800 }));
    act(() => continuity.prepareRestoreFromVideoElement('scene-1', media));
    expect(continuity.restoreState?.currentTime).toBe(1800);
  } finally {
    detach();
  }
});
