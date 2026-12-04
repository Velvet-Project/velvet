import React from 'react';
import { render, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import CanonicalPlaybackPlayer from '../CanonicalPlaybackPlayer';
import { clearPlaybackSessions } from '../../platform/velvet/playbackSessions';
import {
  isCanonicalPlaybackReady,
  resolveCanonicalPlayback,
} from '../../platform/velvet/canonicalScenesSdk';

const scene = '00000000-0000-4000-8000-000000000042';

vi.mock('../../platform/velvet/canonicalScenesSdk', () => ({
  resolveCanonicalPlayback: vi.fn(),
  resolveCanonicalSceneAlias: vi.fn(),
  isCanonicalPlaybackReady: vi.fn(),
  revokeCanonicalPlayback: vi.fn().mockResolvedValue(undefined),
}));
vi.mock('../VidstackVideoPlayer', () => ({ default: () => <div data-testid="player" /> }));

const plan = {
  sessionId: 'auto',
  editionId: 'edition',
  intent: 'direct',
  presentation: { id: 'presentation', viewMode: 'native' },
  rendition: { id: 'rendition-best', durationMs: 60_000 },
  masterManifestUrl: '/api/v1/playback-sessions/auto/master.m3u8',
};

beforeEach(() => {
  vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
  vi.mocked(resolveCanonicalPlayback).mockResolvedValue(plan as never);
});
afterEach(() => {
  clearPlaybackSessions();
  vi.clearAllMocks();
});

const requestOf = (call: number) => vi.mocked(resolveCanonicalPlayback).mock.calls[call]?.[1];

it('asks for Auto, naming the presentation but no version', async () => {
  render(
    <CanonicalPlaybackPlayer
      sceneId={scene}
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition-default"
      title="Scene"
      prominent
    />
  );
  await waitFor(() => expect(resolveCanonicalPlayback).toHaveBeenCalled());
  expect(requestOf(0)?.renditionId).toBeUndefined();
  expect(requestOf(0)?.presentationId).toBe('presentation');
});

it('sends the version the viewer picked by hand', async () => {
  render(
    <CanonicalPlaybackPlayer
      sceneId={scene}
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition-picked"
      versionPinned
      title="Scene"
      prominent
    />
  );
  await waitFor(() => expect(resolveCanonicalPlayback).toHaveBeenCalled());
  expect(requestOf(0)?.renditionId).toBe('rendition-picked');
});
