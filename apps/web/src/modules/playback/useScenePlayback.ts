import { useMemo } from 'react';
import { useQuery } from '@tanstack/react-query';

import type { Chapter } from '../../utils/chapters';
import { useAccountKey, useAccountQueries } from '../../platform/query/accountQueries';
import { queryKeys } from '../../platform/query/keys';
import { getCanonicalScene, listSceneMarkers } from '../../platform/velvet/canonicalScenesSdk';
import {
  sceneResumeQuery,
  sceneChapters,
  startPositionSeconds,
  xrStereoLayout,
  type ScenePlaybackSurface,
  type XRStereoLayout,
} from './scenePlayback';

export interface ScenePlaybackInput {
  sceneId?: string;
  editionId?: string;
  libraryId?: string;
  durationSeconds?: number;
  /** Position handed over by the mini-player; wins over the saved resume point. */
  handoffSeconds?: number;
  /** The handed-over playback had not read the saved position either. */
  handoffKeepsSavedResume?: boolean;
  handoffAccountEpoch?: number;
  surface: ScenePlaybackSurface;
}

export interface ScenePlayback {
  /**
   * False until the saved position is read, or known to be unreadable; mount the
   * player only after it.
   */
  ready: boolean;
  /** The account epoch that supplied the player's starting position. */
  resumeAccountEpoch: number;
  startSeconds?: number;
  /**
   * True when a saved position may exist in Velvet Core that this page could not
   * read, including when the start position came from this browser instead. The
   * player passes it to Playback Trust to protect that position in Velvet Core
   * until a later Core read or a viewer-chosen position.
   */
  keepSavedResume: boolean;
  chapters: Chapter[];
  /** XR frame layout from Core presentation data; undefined on the flat surface. */
  layout?: XRStereoLayout;
}

const NO_CHAPTERS: Chapter[] = [];

/**
 * Playing a scene whose provider lookup is overdue queues that lookup on the server, and its
 * markers land a little later. While the scene has no markers, the player looks again after each
 * of these growing delays (70 seconds in all), then stops: a bounded backoff, never a loop.
 */
export const EMPTY_MARKERS_REFETCH_DELAYS_MS: readonly number[] = [10_000, 20_000, 40_000];

/** The wait before the next marker refetch, or false once the schedule is spent. */
const emptyMarkersRefetchDelay = (fetches: number): number | false =>
  EMPTY_MARKERS_REFETCH_DELAYS_MS[fetches - 1] ?? false;

export function useScenePlayback(input: ScenePlaybackInput): ScenePlayback {
  const {
    sceneId,
    editionId,
    libraryId,
    durationSeconds,
    handoffSeconds,
    handoffKeepsSavedResume,
    handoffAccountEpoch,
    surface,
  } = input;
  const account = useAccountKey();
  useAccountQueries(queryKeys.sceneResumeRoot());
  // An initial read can run alongside startup. After retirement the old cookie
  // snapshot is still cached, so wait for the new session before reading.
  const verifyingAccount = !account.settled && account.epoch !== 0;
  const handedOff =
    !verifyingAccount &&
    handoffSeconds !== undefined &&
    (handoffAccountEpoch === undefined || handoffAccountEpoch === account.epoch);
  const xr = surface === 'xr';
  const resume = useQuery({
    ...sceneResumeQuery(account, libraryId, sceneId ?? ''),
    enabled: Boolean(sceneId) && !verifyingAccount && !handedOff,
  });
  const scene = useQuery({
    queryKey: queryKeys.canonicalScene(sceneId ?? ''),
    queryFn: ({ signal }) => getCanonicalScene(sceneId!, signal),
    enabled: xr && Boolean(sceneId),
  });
  const markers = useQuery({
    queryKey: queryKeys.sceneMarkers(sceneId ?? ''),
    queryFn: ({ signal }) => listSceneMarkers(sceneId!, signal),
    enabled: Boolean(sceneId),
    retry: false,
    refetchInterval: (query) =>
      query.state.data?.items.length === 0
        ? emptyMarkersRefetchDelay(query.state.dataUpdateCount)
        : false,
  });
  const chapters = useMemo(
    () => (markers.data ? sceneChapters(markers.data.items, editionId) : NO_CHAPTERS),
    [markers.data, editionId]
  );
  const layout = useMemo(() => (scene.data ? xrStereoLayout(scene.data) : undefined), [scene.data]);
  const resumeSettled = handedOff || !resume.isPending;
  // A query that failed anyway is as unknown as a read that said so.
  const position = resume.isError ? undefined : resume.data;
  // A browser read carries the initial resume protection through handoff.
  const readFromCore = position?.kind !== 'unknown' && position?.store === 'core';
  const keepSavedResume = handedOff ? Boolean(handoffKeepsSavedResume) : !readFromCore;

  return {
    resumeAccountEpoch: account.epoch,
    ready: !verifyingAccount && resumeSettled && (!xr || !scene.isPending),
    startSeconds: startPositionSeconds({
      handoffSeconds: handedOff ? handoffSeconds : undefined,
      savedSeconds: position?.kind === 'saved' ? position.seconds : null,
      durationSeconds,
    }),
    keepSavedResume,
    chapters,
    layout,
  };
}
