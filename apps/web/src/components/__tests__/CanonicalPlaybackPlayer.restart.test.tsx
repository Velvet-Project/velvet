import React from 'react';
import { act, render, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import CanonicalPlaybackPlayer from '../CanonicalPlaybackPlayer';
import { clearPlaybackSessions } from '../../platform/velvet/playbackSessions';
import { clearPlaybackRestartBudgets } from '../../platform/velvet/playbackRestart';
import {
  isCanonicalPlaybackReady,
  resolveCanonicalPlayback,
} from '../../platform/velvet/canonicalScenesSdk';

const scene = '00000000-0000-4000-8000-000000000042';
const transcodePlan = (session: string, startPositionMs: number) => ({
  sessionId: session,
  editionId: 'edition',
  intent: 'transcode',
  startPositionMs,
  presentation: { id: 'presentation', viewMode: 'native' },
  rendition: { id: 'rendition', durationMs: 3_600_000 },
  masterManifestUrl: `/api/v1/playback-sessions/${session}/master.m3u8`,
});

vi.mock('../../platform/velvet/canonicalScenesSdk', () => ({
  resolveCanonicalPlayback: vi.fn(),
  resolveCanonicalSceneAlias: vi.fn(),
  isCanonicalPlaybackReady: vi.fn(),
  revokeCanonicalPlayback: vi.fn().mockResolvedValue(undefined),
}));

const prepared = vi.hoisted(() => vi.fn());
vi.mock('../../platform/velvet/browserPlayback', async (load) => {
  const real = await load<typeof import('../../platform/velvet/browserPlayback')>();
  return {
    ...real,
    prepareBrowserPlaybackRequest: (
      ...asked: Parameters<typeof real.prepareBrowserPlaybackRequest>
    ) => {
      prepared(asked[3]);
      return real.prepareBrowserPlaybackRequest(...asked);
    },
  };
});

interface PlayerProps {
  src: string;
  initialPosition?: number;
  streamStart?: number;
  onSourceFailure?: () => Promise<boolean>;
  onRetrySource?: () => void;
  speed?: { current: number };
  onDirectPlayFailure?: (reason: string, decoderFailed?: boolean) => void;
  onCurrentTimeChange?: (position: number) => void;
}
const latest = vi.hoisted(() => ({ props: undefined as PlayerProps | undefined }));
vi.mock('../VidstackVideoPlayer', () => ({
  default: (props: PlayerProps) => {
    latest.props = props;
    return <div data-testid="player" data-src={props.src} data-initial={props.initialPosition} />;
  },
}));

const requestedStart = (call: number) =>
  (vi.mocked(resolveCanonicalPlayback).mock.calls[call]?.[1] as { startPositionMs?: number })
    ?.startPositionMs;

beforeEach(() => {
  latest.props = undefined;
  vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
});

afterEach(() => {
  clearPlaybackSessions();
  clearPlaybackRestartBudgets();
  vi.clearAllMocks();
  vi.unstubAllGlobals();
});

it('asks a transcoded resume to start at the resume position', async () => {
  vi.mocked(resolveCanonicalPlayback).mockResolvedValue(transcodePlan('resume', 120_000) as never);
  render(
    <CanonicalPlaybackPlayer
      sceneId={scene}
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition"
      title="Scene"
      prominent
      initialPosition={121.5}
    />
  );
  await waitFor(() => expect(latest.props?.src).toContain('/resume/'));
  expect(requestedStart(0)).toBe(121_500);
  expect(latest.props?.streamStart).toBe(120);
  expect(latest.props?.initialPosition).toBe(121.5);
});

it('restarts a stalled stream at 30:00, not at 0', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation(() =>
      Promise.resolve(
        new Response(JSON.stringify({ error: { code: 'playback_restart_required' } }), {
          status: 409,
          headers: { 'Content-Type': 'application/json' },
        })
      )
    )
  );
  vi.mocked(resolveCanonicalPlayback)
    .mockResolvedValueOnce(transcodePlan('first', 0) as never)
    .mockResolvedValueOnce(transcodePlan('replacement', 1_800_000) as never);
  render(
    <CanonicalPlaybackPlayer
      sceneId={scene}
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition"
      title="Scene"
      prominent
    />
  );
  await waitFor(() => expect(latest.props?.src).toContain('/first/'));
  act(() => latest.props?.onCurrentTimeChange?.(1800));
  let replacing = false;
  await act(async () => {
    replacing = (await latest.props?.onSourceFailure?.()) ?? false;
  });
  expect(replacing).toBe(true);
  await waitFor(() => expect(latest.props?.src).toContain('/replacement/'));
  expect(requestedStart(1)).toBe(1_800_000);
  expect(latest.props?.initialPosition).toBe(1800);
  expect(latest.props?.streamStart).toBe(1800);
});

it('hands the chosen speed to the player that "Try Again" makes', async () => {
  vi.mocked(resolveCanonicalPlayback)
    .mockResolvedValueOnce(transcodePlan('first', 0) as never)
    .mockResolvedValueOnce(transcodePlan('again', 0) as never);
  render(
    <CanonicalPlaybackPlayer
      sceneId={scene}
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition"
      title="Scene"
      prominent
    />
  );
  await waitFor(() => expect(latest.props?.src).toContain('/first/'));
  expect(latest.props?.speed).toEqual({ current: 1 });
  latest.props!.speed!.current = 1.25;
  act(() => latest.props?.onRetrySource?.());
  await waitFor(() => expect(latest.props?.src).toContain('/again/'));
  expect(latest.props?.speed).toEqual({ current: 1.25 });
});

it('says in the request for a conversion that the decoder failed', async () => {
  vi.mocked(resolveCanonicalPlayback).mockImplementation(
    async (_scene, request) =>
      ({
        ...transcodePlan(request?.directPlayFailed ? 'converted' : 'direct', 0),
        streamPlan: { video: { action: request?.directPlayFailed ? 'transcode' : 'copy' } },
      }) as never
  );
  render(
    <CanonicalPlaybackPlayer
      sceneId={scene}
      editionId="edition"
      presentationId="presentation"
      renditionId="rendition"
      title="Scene"
      prominent
    />
  );
  await waitFor(() => expect(latest.props?.src).toContain('/direct/'));
  act(() => latest.props?.onDirectPlayFailure?.('stalled_unverified', true));
  await waitFor(() => expect(latest.props?.src).toContain('/converted/'));
  expect(prepared.mock.lastCall?.[0]).toMatchObject({
    directPlayFailed: 'stalled_unverified',
    decoderFailed: true,
  });
});
