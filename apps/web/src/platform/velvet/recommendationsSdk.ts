import {
  listRecommendationCandidates as sdkCandidates,
  listAccountRecommendationCandidates as sdkAccountCandidates,
  listRelatedScenes as sdkRelated,
  listEntityRecommendations as sdkEntity,
  type ContentCategory,
  type RecommendationPage,
  type RecommendationItem,
} from './generated';
import { callVelvetSdk, callVelvetSdkWithResponse, compatibleVelvetSignal } from './sdkTransport';
import type { FeedReason } from '../../utils/recommendations';

export type { RecommendationPage, RecommendationItem };
export interface RelatedSceneOptions {
  seed?: string;
  cursor?: string | null;
  limit?: number;
  video?: 'vr' | 'flat';
}
/** Candidate options; Core drops what `category` hides (related scenes take no category). */
export interface RecommendationOptions extends RelatedSceneOptions {
  category?: ContentCategory;
}
export const listRecommendationCandidates = (
  libraryId: string,
  options: RecommendationOptions = {},
  signal?: AbortSignal
): Promise<RecommendationPage> =>
  callVelvetSdk(() =>
    sdkCandidates({
      priority: options.cursor ? 'auto' : 'high',
      path: { libraryId },
      query: { ...options, view: 'card', cursor: options.cursor ?? undefined },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );
export const listAccountRecommendationCandidates = (
  libraryId: string,
  options: RecommendationOptions = {},
  signal?: AbortSignal
) =>
  callVelvetSdkWithResponse(() =>
    sdkAccountCandidates({
      priority: options.cursor ? 'auto' : 'high',
      path: { libraryId },
      query: { ...options, view: 'card', cursor: options.cursor ?? undefined },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );
export const listRelatedScenes = (
  libraryId: string,
  sceneId: string,
  options: RelatedSceneOptions = {},
  signal?: AbortSignal
): Promise<RecommendationPage> =>
  callVelvetSdk(() =>
    sdkRelated({
      path: { libraryId, sceneId },
      query: { ...options, cursor: options.cursor ?? undefined },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );
/** Scenes related to a performer, ranked by Core; never the performer's own scenes. */
export const listEntityRecommendations = (
  libraryId: string,
  entityId: string,
  options: RecommendationOptions = {},
  signal?: AbortSignal
): Promise<RecommendationPage> =>
  callVelvetSdk(() =>
    sdkEntity({
      path: { libraryId, entityId },
      query: { ...options, cursor: options.cursor ?? undefined },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );
export const recommendationReason = (
  item: RecommendationItem,
  context: 'scene' | 'performer' = 'scene'
): FeedReason | undefined => {
  if (item.reasons.length === 0) return undefined;
  const names = (code: string) =>
    item.reasons.filter((r) => r.code === code).flatMap((r) => r.entities.map((e) => e.name));
  if (item.reasons.some((r) => r.code.startsWith('shared_')))
    return {
      type: 'similar',
      ...(context === 'scene' ? { context } : {}),
      performers: names('shared_performers'),
      studios: names('shared_studios'),
      tags: names('shared_tags'),
    };
  return item.reasons.some((r) => r.code === 'recently_added')
    ? { type: 'new_release' }
    : { type: 'discovery' };
};
