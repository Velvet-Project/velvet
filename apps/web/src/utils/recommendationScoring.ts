import {
  diversifyScenes,
  HOMEPAGE_DISCOVERY_SEED,
  markFeedSections,
  seededOrder,
} from '../modules/recommendations/feed.ts';
// Advanced Recommendation Algorithm with Static Similarity + Dynamic Personalization
//
// Pure scoring over its inputs. Web's server loads it with Node's type stripping, so runtime
// imports name their .ts file and reach no browser module; utils/recommendations.ts adds the
// browser's favorites as the default signals.
import type { ViewingHistory } from '../modules/user-data/viewingHistory';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';

export type { ViewingHistory } from '../modules/user-data/viewingHistory';
export { HOMEPAGE_DISCOVERY_SEED };

export interface UserAffinityScores {
  tags: Map<string, number>;
  performers: Map<string, number>;
  studios: Map<string, number>;
}

export interface RecommendationWeights {
  TAG_WEIGHT: number;
  PERFORMER_WEIGHT: number;
  STUDIO_WEIGHT: number;
}

/** Favorites-based inputs to scoring. Injected so scoring can be tested without storage. */
export interface RecommendationSignals {
  collectionsEnabled: boolean;
  isSceneFavorited: (sceneId: string) => boolean;
  isPerformerFavorited: (performerId: string) => boolean;
  isStudioFavorited: (studioId: string) => boolean;
  isTagFavorited: (tagId: string) => boolean;
}

/** No favorites, collections off: the signals where no browser storage exists. */
export const NO_RECOMMENDATION_SIGNALS: RecommendationSignals = Object.freeze({
  collectionsEnabled: false,
  isSceneFavorited: () => false,
  isPerformerFavorited: () => false,
  isStudioFavorited: () => false,
  isTagFavorited: () => false,
});

/**
 * The browse fields a scene card needs to show one eye of a VR scene's preview, or its stereo
 * preview. Carried unchanged from the scene list.
 */
export type SceneVrPreview = Pick<
  CanonicalSceneListItem,
  'previewSource' | 'scrubberSource' | 'stereoPreviewState' | 'stereoPreviewUrl' | 'stereoPreview'
>;

export interface Scene {
  id: string;
  title: string;
  studio?: { id: string; name: string };
  studios?: Array<{ id: string; name: string }>;
  performers?: Array<{ id: string; name: string }>;
  tags?: Array<{ id: string; name: string }>;
  rating?: number;
  date?: string;
  releaseDate?: string;
  projections?: CanonicalSceneListItem['projections'];
  presentationFormats?: CanonicalSceneListItem['presentationFormats'];
  cardRendition?: CanonicalSceneListItem['cardRendition'];
  width?: number;
  height?: number;
  created_at?: string;
  files?: Array<{ duration: number; width?: number; height?: number }>;
  /** The backup still while the server holds the cover; never a screenshot. */
  artworkWaiting?: { backupUrl: string };
  paths?: {
    screenshot: string;
    preview?: string | null;
    scrubber?: string | null;
    stream?: string | null;
  };
  recommendationSources?: string[];
  libraryId?: string;
  contentType?: CanonicalSceneListItem['contentType'];
  isVr?: boolean;
  vrPreview?: SceneVrPreview;
}

export type FeedReason =
  | { type: 'similar'; performers: string[]; studios: string[]; tags: string[]; context?: 'scene' }
  | { type: 'new_release' }
  | { type: 'recommendation'; because: string } // "Because you watched X"
  | { type: 'followed_studio'; studioName: string } // "Because you follow Studio Y"
  | { type: 'studio_new'; studioName: string } // "New from Studio Y"
  | { type: 'discovery' } // Random unwatched content
  | { type: 'trending' }
  | { type: 'performer_pick'; performerName: string }; // "More with Performer X"

export interface FeedItem extends Scene {
  feedReason: FeedReason;
  feedScore?: number; // Optional numeric score for debugging/sorting
  sectionBreak?: boolean; // true = render a section header before this card
  sectionLabel?: string; // the header text to show
}

// Default weights: Tags 50%, Performers 30%, Studios 20%
const DEFAULT_WEIGHTS: RecommendationWeights = {
  TAG_WEIGHT: 0.5,
  PERFORMER_WEIGHT: 0.3,
  STUDIO_WEIGHT: 0.2,
};

// Homepage weighting favors personalized content more strongly
export const HOMEPAGE_WEIGHTS: RecommendationWeights = {
  TAG_WEIGHT: 0.6,
  PERFORMER_WEIGHT: 0.3,
  STUDIO_WEIGHT: 0.1,
};

/**
 * Calculate a continuous recency weight for a viewed item.
 * Returns a value >= 1.0 that decays from 3.0 (today) toward 1.0 (30+ days ago).
 * The curve is exponential so that the last 7 days are weighted most heavily.
 */
const recencyWeight = (viewedAt: number, now: number): number => {
  const ageMs = Math.max(0, now - viewedAt);
  const ageDays = ageMs / (1000 * 60 * 60 * 24);
  // Exponential decay: 3.0 at day 0, ~1.5 at day 7, ~1.1 at day 21, ~1.0 at day 30+
  return 1.0 + 2.0 * Math.exp(-ageDays / 10);
};

/**
 * Build a map of co-performer occurrence counts from viewing history.
 * For each performer pair seen together in any scene, increment both entries.
 * Returns Map<performerId, Map<coPerformerId, coOccurrenceCount>>.
 */
const buildCoPerformerMap = (history: ViewingHistory[]): Map<string, Map<string, number>> => {
  const coMap = new Map<string, Map<string, number>>();
  for (const item of history) {
    const performers = item.performers || [];
    for (let i = 0; i < performers.length; i++) {
      for (let j = 0; j < performers.length; j++) {
        if (i === j) continue;
        const pid = performers[i].id;
        const cid = performers[j].id;
        if (!coMap.has(pid)) coMap.set(pid, new Map());
        const inner = coMap.get(pid)!;
        inner.set(cid, (inner.get(cid) || 0) + 1);
      }
    }
  }
  return coMap;
};

/**
 * Calculate user affinity scores based on viewing history.
 *
 * Performer scoring improvements over the original:
 *  - Continuous recency decay (exponential, not binary week flag)
 *  - Frequency weight: log-scaled so 5 watches beats 1 but doesn't dominate
 *  - Co-performer boost: performers who frequently appear alongside top-affinity
 *    performers receive a secondary lift (scaled down so direct watches still win)
 */
export const calculateUserAffinityScores = (
  history: ViewingHistory[],
  now: number = Date.now()
): UserAffinityScores => {
  if (history.length === 0) {
    return {
      tags: new Map(),
      performers: new Map(),
      studios: new Map(),
    };
  }

  const tagCounts = new Map<string, { count: number; engagement: number }>();
  const performerCounts = new Map<string, { count: number; engagement: number }>();
  const studioCounts = new Map<string, { count: number; engagement: number }>();

  const totalVideos = history.length;

  history.forEach((item) => {
    // Position is resume state, not evidence of active watching. Older histories
    // have unknown measurement and receive a conservative prior.
    const measured = item.activeWatchSeconds;
    if (measured !== undefined && (!Number.isFinite(measured) || measured <= 0)) return;
    const engagement =
      measured === undefined
        ? 0.15
        : Math.min(
            measured / (item.totalDuration && item.totalDuration > 0 ? item.totalDuration : 120),
            1
          );

    // Continuous recency multiplier (3.0 → 1.0 over ~30 days)
    const recency = recencyWeight(item.viewedAt, now);

    // Rewatch bonus
    const rewatchBonus = item.rewatched ? 1.5 : 1.0;

    const finalEngagement = engagement * recency * rewatchBonus;

    // Track tags
    item.tags?.forEach((tag) => {
      const cur = tagCounts.get(tag.id) || { count: 0, engagement: 0 };
      tagCounts.set(tag.id, {
        count: cur.count + 1,
        engagement: cur.engagement + finalEngagement,
      });
    });

    // Track performers — store raw engagement per performer for co-performer step
    item.performers?.forEach((performer) => {
      const cur = performerCounts.get(performer.id) || { count: 0, engagement: 0 };
      performerCounts.set(performer.id, {
        count: cur.count + 1,
        engagement: cur.engagement + finalEngagement,
      });
    });

    // Track studios
    if (item.studio) {
      const cur = studioCounts.get(item.studio.id) || { count: 0, engagement: 0 };
      studioCounts.set(item.studio.id, {
        count: cur.count + 1,
        engagement: cur.engagement + finalEngagement,
      });
    }
  });

  // ── Performer affinity: raw score before co-performer lift ──────────────────
  // Use log-scaled frequency so watching 5 scenes of a performer scores notably
  // higher than 1, but doesn't completely swamp engagement quality signal.
  const maxPerformerEngagement = Math.max(
    ...Array.from(performerCounts.values()).map((e) => e.engagement),
    1
  );

  const rawPerformerAffinity = new Map<string, number>();
  performerCounts.forEach((data, performerId) => {
    // log1p(count) / log1p(totalVideos) keeps frequency in [0,1] with diminishing returns
    const freqScore = Math.log1p(data.count) / Math.log1p(totalVideos);
    const engScore = data.engagement / maxPerformerEngagement;
    // 50% frequency (log-scaled), 50% weighted engagement
    const raw = freqScore * 0.5 + engScore * 0.5;
    rawPerformerAffinity.set(performerId, Math.min(raw, 1.0));
  });

  // ── Co-performer boost ──────────────────────────────────────────────────────
  // For every performer A with non-trivial affinity, find performers B who
  // frequently co-appear with A and add a fraction of A's score to B.
  const coMap = buildCoPerformerMap(
    history.filter(
      (item) =>
        item.activeWatchSeconds === undefined ||
        (Number.isFinite(item.activeWatchSeconds) && item.activeWatchSeconds > 0)
    )
  );
  const maxCoCount = Math.max(
    ...Array.from(coMap.values()).flatMap((inner) => Array.from(inner.values())),
    1
  );

  const performerAffinity = new Map<string, number>(rawPerformerAffinity);

  rawPerformerAffinity.forEach((affinityA, pidA) => {
    if (affinityA < 0.05) return; // skip negligible performers
    const coPartners = coMap.get(pidA);
    if (!coPartners) return;
    coPartners.forEach((coCount, pidB) => {
      // Co-occurrence weight: how often B appears with A, normalized
      const coWeight = coCount / maxCoCount;
      // Lift = affinityA * coWeight * 0.3 (co-performers get up to 30% of A's score)
      const lift = affinityA * coWeight * 0.3;
      const existing = performerAffinity.get(pidB) || 0;
      performerAffinity.set(pidB, Math.min(existing + lift, 1.0));
    });
  });

  // ── Tag affinity ────────────────────────────────────────────────────────────
  const tagAffinity = new Map<string, number>();
  const maxTagEngagement = Math.max(...Array.from(tagCounts.values()).map((e) => e.engagement), 1);
  tagCounts.forEach((data, tagId) => {
    const frequency = data.count / totalVideos;
    const engagement = data.engagement / maxTagEngagement;
    const affinity = frequency * 0.6 + engagement * 0.4;
    tagAffinity.set(tagId, Math.min(affinity, 1.0));
  });

  // ── Studio affinity ─────────────────────────────────────────────────────────
  const studioAffinity = new Map<string, number>();
  const maxStudioEngagement = Math.max(
    ...Array.from(studioCounts.values()).map((e) => e.engagement),
    1
  );
  studioCounts.forEach((data, studioId) => {
    const frequency = data.count / totalVideos;
    const engagement = data.engagement / maxStudioEngagement;
    const affinity = frequency * 0.6 + engagement * 0.4;
    studioAffinity.set(studioId, Math.min(affinity, 1.0));
  });

  return {
    tags: tagAffinity,
    performers: performerAffinity,
    studios: studioAffinity,
  };
};

/**
 * Calculate Jaccard similarity between two sets
 */
const jaccardSimilarity = (setA: Set<string>, setB: Set<string>): number => {
  const intersection = new Set([...setA].filter((element) => setB.has(element)));
  const union = new Set([...setA, ...setB]);
  return union.size === 0 ? 0 : intersection.size / union.size;
};

/**
 * Calculate similarity against reference scenes, including a user's viewing history.
 */
export const calculateSimilarityScores = (
  candidate: Scene,
  history: ReadonlyArray<Pick<Scene, 'performers' | 'tags' | 'studio'>>
): { tagSimilarity: number; performerSimilarity: number; studioSimilarity: number } => {
  if (history.length === 0) {
    return { tagSimilarity: 0, performerSimilarity: 0, studioSimilarity: 0 };
  }

  // Aggregate all tags, performers, studios from history
  const historyTags = new Set<string>();
  const historyPerformers = new Set<string>();
  const historyStudios = new Set<string>();

  history.forEach((item) => {
    item.tags?.forEach((tag) => historyTags.add(tag.id));
    item.performers?.forEach((performer) => historyPerformers.add(performer.id));
    if (item.studio) historyStudios.add(item.studio.id);
  });

  // Candidate's attributes
  const candidateTags = new Set(candidate.tags?.map((tag) => tag.id) || []);
  const candidatePerformers = new Set(candidate.performers?.map((performer) => performer.id) || []);
  const candidateStudios = new Set(candidate.studio ? [candidate.studio.id] : []);

  // Calculate similarities using Jaccard similarity
  const tagSimilarity = jaccardSimilarity(candidateTags, historyTags);
  const performerSimilarity = jaccardSimilarity(candidatePerformers, historyPerformers);
  const studioSimilarity = jaccardSimilarity(candidateStudios, historyStudios);

  return { tagSimilarity, performerSimilarity, studioSimilarity };
};

/**
 * Calculate user affinity for a specific scene
 */
export const calculateUserAffinity = (
  scene: Scene,
  affinityScores: UserAffinityScores
): { tagAffinity: number; performerAffinity: number; studioAffinity: number } => {
  // Calculate average affinity for tags in this scene
  const tagAffinities = scene.tags?.map((tag) => affinityScores.tags.get(tag.id) || 0) || [];
  const tagAffinity =
    tagAffinities.length > 0 ? tagAffinities.reduce((a, b) => a + b, 0) / tagAffinities.length : 0;

  // Calculate average affinity for performers in this scene
  const performerAffinities =
    scene.performers?.map((performer) => affinityScores.performers.get(performer.id) || 0) || [];
  const performerAffinity =
    performerAffinities.length > 0
      ? performerAffinities.reduce((a, b) => a + b, 0) / performerAffinities.length
      : 0;

  // Calculate studio affinity
  const studioAffinity = scene.studio ? affinityScores.studios.get(scene.studio.id) || 0 : 0;

  return { tagAffinity, performerAffinity, studioAffinity };
};

/**
 * Main recommendation algorithm
 */
export const calculateRecommendationScore = (
  candidate: Scene,
  history: ViewingHistory[],
  weights: RecommendationWeights = DEFAULT_WEIGHTS,
  signals: RecommendationSignals = NO_RECOMMENDATION_SIGNALS,
  preparedAffinity?: UserAffinityScores,
  now: number = Date.now()
): number => {
  // Skip if this scene is in viewing history
  if (history.some((item) => item.id === candidate.id)) {
    return 0;
  }

  // Calculate static similarity scores
  const { tagSimilarity, performerSimilarity, studioSimilarity } = calculateSimilarityScores(
    candidate,
    history
  );

  // Calculate user affinity scores
  const affinityScores = preparedAffinity ?? calculateUserAffinityScores(history, now);
  const { tagAffinity, performerAffinity, studioAffinity } = calculateUserAffinity(
    candidate,
    affinityScores
  );

  // Apply the formula: final_score = (similarity * affinity * weight) for each dimension
  const final_score =
    tagSimilarity * tagAffinity * weights.TAG_WEIGHT +
    performerSimilarity * performerAffinity * weights.PERFORMER_WEIGHT +
    studioSimilarity * studioAffinity * weights.STUDIO_WEIGHT;

  // Add bonus factors
  let bonus = 0;

  // Quality bonus (if scene has rating)
  if (candidate.rating && candidate.rating >= 4) {
    bonus += 0.1;
  }

  // Recency bonus for newly added content
  if (candidate.created_at) {
    const daysSinceAdded = (now - new Date(candidate.created_at).getTime()) / (1000 * 60 * 60 * 24);
    if (daysSinceAdded <= 7) {
      bonus += 0.05; // 5% bonus for content added in last week
    }
  }

  // Favorites boost - significantly boost scenes based on user favorites
  // Only apply when collections feature is enabled
  if (signals.collectionsEnabled) {
    // Direct scene favorite: strongest signal
    if (signals.isSceneFavorited(candidate.id)) {
      bonus += 0.3; // 30% bonus for directly favorited scenes
    }

    // Favorited performers: boost scenes featuring performers the user loves
    const favoritedPerformerCount =
      candidate.performers?.filter((performer) => signals.isPerformerFavorited(performer.id))
        .length || 0;
    if (favoritedPerformerCount > 0) {
      bonus += 0.15 + Math.min(favoritedPerformerCount - 1, 2) * 0.05; // 15% base + 5% per additional (max 25%)
    }

    // Favorited studio: boost scenes from studios the user follows
    if (candidate.studio && signals.isStudioFavorited(candidate.studio.id)) {
      bonus += 0.15; // 15% bonus for favorited studio
    }

    // Favorited tags: boost scenes with tags the user has favorited
    const favoritedTagCount =
      candidate.tags?.filter((tag) => signals.isTagFavorited(tag.id)).length || 0;
    if (favoritedTagCount > 0) {
      bonus += 0.08 + Math.min(favoritedTagCount - 1, 3) * 0.02; // 8% base + 2% per additional (max 14%)
    }
  }

  // Multi-criteria bonus (scenes that match multiple dimensions get extra points)
  const matchingDimensions = [
    tagSimilarity > 0 && tagAffinity > 0,
    performerSimilarity > 0 && performerAffinity > 0,
    studioSimilarity > 0 && studioAffinity > 0,
  ].filter(Boolean).length;

  if (matchingDimensions >= 2) {
    bonus += 0.1 * matchingDimensions; // 10% bonus per matching dimension
  }

  return Math.min(final_score + bonus, 1.0); // Cap at 1.0
};

/**
 * Generate recommendations for a list of candidate scenes
 */
export const generateRecommendations = (
  candidates: Scene[],
  history: ViewingHistory[],
  maxResults: number = 12,
  weights: RecommendationWeights = DEFAULT_WEIGHTS,
  signals: RecommendationSignals = NO_RECOMMENDATION_SIGNALS,
  now: number = Date.now()
): Scene[] => {
  if (history.length === 0) {
    // If no history, return recent high-quality content
    return candidates
      .filter((scene) => scene.rating && scene.rating >= 4)
      .sort((a, b) => {
        const aDate = new Date(a.created_at || a.date || 0).getTime();
        const bDate = new Date(b.created_at || b.date || 0).getTime();
        return bDate - aDate;
      })
      .slice(0, maxResults);
  }

  // Prepare the personal profile once for the whole candidate batch.
  const preparedAffinity = calculateUserAffinityScores(history, now);
  // Calculate scores for all candidates
  const scoredCandidates = candidates.map((scene) => ({
    ...scene,
    recommendationScore: calculateRecommendationScore(
      scene,
      history,
      weights,
      signals,
      preparedAffinity,
      now
    ),
  }));

  // Sort by score and return top results
  return scoredCandidates
    .filter((scene) => scene.recommendationScore > 0)
    .sort((a, b) => b.recommendationScore - a.recommendationScore)
    .slice(0, maxResults);
};

// A shared performer or at least two tags covering a quarter of the combined
// tags gives the dashboard a specific watched title to cite.
function individualWatchMatch(scene: Scene, history: ViewingHistory[]) {
  const tags = new Set(scene.tags?.map((t) => t.id));
  const cast = new Set(scene.performers?.map((p) => p.id));
  let bestScore = 0;
  let because = '';
  for (const item of history) {
    if (item.id === scene.id || item.unavailable || !item.title?.trim()) continue;
    const sharedCast = item.performers?.some((p) => cast.has(p.id));
    const other = new Set(item.tags?.map((t) => t.id));
    let overlap = 0;
    for (const id of other) if (tags.has(id)) overlap++;
    const similarity = overlap ? overlap / (tags.size + other.size - overlap) : 0;
    if (!sharedCast && (overlap < 2 || similarity < 0.25)) continue;
    const score = (sharedCast ? 2 : 0) + similarity;
    if (score > bestScore) {
      bestScore = score;
      because = item.title;
    }
  }
  return because;
}

export const assignFeedReason = (
  scene: Scene,
  history: ViewingHistory[],
  affinityScores: UserAffinityScores,
  signals: RecommendationSignals = NO_RECOMMENDATION_SIGNALS,
  match: 'aggregate' | 'individual' = 'aggregate'
): FeedReason => {
  if (signals.collectionsEnabled && scene.studio && signals.isStudioFavorited(scene.studio.id)) {
    return { type: 'followed_studio', studioName: scene.studio.name };
  }

  // The finite dashboard reserves a row for individual matches. The shared
  // feed keeps its aggregate similarity and studio-first ranking.
  if (match === 'individual' && scene.contentType !== 'film') {
    const because = individualWatchMatch(scene, history);
    if (because) return { type: 'recommendation', because };
  }

  // Check if scene is from a studio the user has watched before
  if (scene.studio && affinityScores.studios.has(scene.studio.id)) {
    const studioAffinity = affinityScores.studios.get(scene.studio.id) || 0;
    if (studioAffinity > 0.1) {
      return { type: 'studio_new', studioName: scene.studio.name };
    }
  }

  // Check if scene matches user's top tags/performers (recommendation)
  if (match === 'aggregate' && history.length > 0) {
    const { tagSimilarity, performerSimilarity } = calculateSimilarityScores(scene, history);
    if (tagSimilarity > 0.1 || performerSimilarity > 0.1) {
      // Find the most relevant watched scene to explain "Because you watched..."
      let bestMatch: ViewingHistory | null = null;
      let bestScore = 0;

      for (const item of history) {
        const itemTags = new Set(item.tags?.map((t) => t.id) || []);
        const sceneTags = new Set(scene.tags?.map((t) => t.id) || []);
        const overlap = [...itemTags].filter((t) => sceneTags.has(t)).length;
        const performerOverlap = (item.performers || []).filter((p) =>
          scene.performers?.some((sp) => sp.id === p.id)
        ).length;
        const score = overlap + performerOverlap * 2;
        if (score > bestScore) {
          bestScore = score;
          bestMatch = item;
        }
      }

      if (bestMatch) {
        return { type: 'recommendation', because: bestMatch.title };
      }
    }
  }

  return { type: 'new_release' };
};

/**
 * Build a unified homepage feed by interleaving content pools.
 * Pattern: 2 new releases, 1 recommendation, 1 discovery, repeat.
 *
 * @param newContent - Scenes sorted by date/created_at (merged & deduplicated)
 * @param recommendations - Scenes scored by the recommendation engine
 * @param allCandidates - Full pool of available scenes (for discovery picks)
 * @param history - User's viewing history (for personalization)
 * @param maxItems - Maximum feed items to return (default 40 for initial load)
 */
export const buildHomepageFeed = (
  newContent: Scene[],
  recommendations: Scene[],
  allCandidates: Scene[],
  history: ViewingHistory[] = [],
  maxItems: number = 40,
  sectionSize: number = 12,
  signals: RecommendationSignals = NO_RECOMMENDATION_SIGNALS,
  now: number = Date.now(),
  discoverySeed: string = HOMEPAGE_DISCOVERY_SEED
): FeedItem[] => {
  if (newContent.length === 0 && recommendations.length === 0 && allCandidates.length === 0) {
    return [];
  }

  const affinityScores =
    history.length > 0
      ? calculateUserAffinityScores(history, now)
      : {
          tags: new Map<string, number>(),
          performers: new Map<string, number>(),
          studios: new Map<string, number>(),
        };

  const usedIds = new Set<string>();
  const feed: FeedItem[] = [];

  const isSceneSeen = (scene: Scene): boolean => usedIds.has(scene.id);
  const markSceneSeen = (scene: Scene): void => {
    usedIds.add(scene.id);
  };

  const historyIds = new Set(history.map((h) => h.id));

  // ── Performer picks, reserved first ─────────────────────────────────────────
  // The three performers with the highest affinity (named in the history; ties keep the order
  // they first appear in the history) each reserve up to two unwatched candidates featuring them,
  // in candidate order, before the interleave runs. Reserved scenes are skipped by the new,
  // recommendation and discovery slots, then inserted at regular intervals below.
  const performerPickItems: FeedItem[] = [];
  if (history.length > 0 && affinityScores.performers.size > 0) {
    const performerNameById = new Map<string, string>();
    for (const item of history) {
      for (const p of item.performers || []) {
        if (!performerNameById.has(p.id)) performerNameById.set(p.id, p.name);
      }
    }

    const topPerformers = Array.from(affinityScores.performers.entries())
      .filter(([id]) => performerNameById.has(id))
      .sort((a, b) => b[1] - a[1])
      .slice(0, 3);

    for (const [performerId] of topPerformers) {
      const performerName = performerNameById.get(performerId)!;
      let picksForPerformer = 0;

      for (const scene of allCandidates) {
        if (picksForPerformer >= 2) break;
        if (isSceneSeen(scene) || historyIds.has(scene.id)) continue;
        const hasPerformer = scene.performers?.some((p) => p.id === performerId) ?? false;
        if (!hasPerformer) continue;
        markSceneSeen(scene);
        performerPickItems.push({
          ...scene,
          feedReason: { type: 'performer_pick', performerName },
        });
        picksForPerformer++;
      }
    }
  }

  // Build pools as queues (consume from front)
  const newQueue = [...newContent];
  const recQueue = [...recommendations];

  // Discovery pool: all candidates not in history, shuffled
  const discoveryPool = seededOrder(
    allCandidates.filter((s) => !historyIds.has(s.id)),
    discoverySeed
  ).sort(
    (a, b) =>
      Number(
        Boolean(
          b.recommendationSources?.includes('exploration') &&
          !b.recommendationSources?.includes('recent')
        )
      ) -
      Number(
        Boolean(
          a.recommendationSources?.includes('exploration') &&
          !a.recommendationSources?.includes('recent')
        )
      )
  );
  const discoveryQueue = [...discoveryPool];

  const takeFromQueue = (queue: Scene[], reason: FeedReason): FeedItem | null => {
    while (queue.length > 0) {
      const scene = queue.shift()!;
      if (!isSceneSeen(scene)) {
        markSceneSeen(scene);
        return { ...scene, feedReason: reason };
      }
    }
    return null;
  };

  const takeNew = (): FeedItem | null => {
    while (newQueue.length > 0) {
      const scene = newQueue.shift()!;
      if (!isSceneSeen(scene)) {
        markSceneSeen(scene);
        // Assign a contextual reason (might be studio_new instead of plain new_release)
        const reason = assignFeedReason(scene, history, affinityScores, signals);
        // Override to new_release if the algorithm placed it in the "new" slot
        // but keep studio-related personalization if applicable
        const finalReason: FeedReason =
          reason.type === 'studio_new' || reason.type === 'followed_studio'
            ? reason
            : { type: 'new_release' };
        return { ...scene, feedReason: finalReason };
      }
    }
    return null;
  };

  const takeRec = (): FeedItem | null => {
    while (recQueue.length > 0) {
      const scene = recQueue.shift()!;
      if (!isSceneSeen(scene)) {
        markSceneSeen(scene);
        const reason = assignFeedReason(scene, history, affinityScores, signals);
        const feedReason: FeedReason =
          reason.type === 'new_release' ? { type: 'recommendation', because: '' } : reason;
        return { ...scene, feedReason };
      }
    }
    return null;
  };

  const takeDiscovery = (): FeedItem | null => {
    return takeFromQueue(discoveryQueue, { type: 'discovery' });
  };

  // Interleave: 2 new, 1 rec, 1 discovery, repeat
  while (feed.length < maxItems) {
    const before = feed.length;

    // 2 new releases
    const n1 = takeNew();
    if (n1) feed.push(n1);
    const n2 = takeNew();
    if (n2) feed.push(n2);

    // 1 recommendation (fall back to new if no recommendations)
    const r1 = takeRec() || takeNew();
    if (r1) feed.push(r1);

    // 1 discovery (fall back to new if no discovery candidates)
    const d1 = takeDiscovery() || takeNew();
    if (d1) feed.push(d1);

    // If nothing was added this cycle, all pools are exhausted
    if (feed.length === before) break;
  }

  // Splice performer picks at even intervals throughout the interleaved feed
  if (performerPickItems.length > 0) {
    const baseLength = feed.length;
    const interval = Math.max(
      Math.floor(baseLength / (performerPickItems.length + 1)),
      sectionSize
    );
    let offset = interval;
    for (const pick of performerPickItems) {
      const insertAt = Math.min(offset, feed.length);
      feed.splice(insertAt, 0, pick);
      offset += interval + 1; // +1 to account for the inserted item
    }
  }

  // Section headings for this list; the homepage marks them again on its final order.
  return markFeedSections(diversifyScenes(feed).slice(0, maxItems), sectionSize);
};

/**
 * Return recommended performers ranked by watch frequency and recency.
 *
 * Scoring formula per performer:
 *   score = Σ recencyWeight(viewedAt)   (summed across all scenes featuring them)
 *
 * Performers whose scenes the user has already seen a large proportion of are
 * down-ranked so the list surfaces performers where unseen content still exists.
 *
 * @param history        User's viewing history
 * @param allPerformers  Full performer catalog from the GraphQL API
 * @param limit          Max number of performers to return (default 10)
 */
export function getRecommendedPerformers(
  history: ViewingHistory[],
  allPerformers: Array<{ id: string; name: string; sceneCount: number; image_path?: string }>,
  limit: number = 10,
  now: number = Date.now()
): Array<{ id: string; name: string; score: number; reason: string; image_path?: string }> {
  if (history.length === 0 || allPerformers.length === 0) return [];

  // Accumulate recency-weighted scores and raw watch counts per performer id
  const performerScores = new Map<string, { weightedScore: number; watchCount: number }>();

  for (const item of history) {
    const rw = recencyWeight(item.viewedAt, now);
    for (const p of item.performers || []) {
      const cur = performerScores.get(p.id) || { weightedScore: 0, watchCount: 0 };
      performerScores.set(p.id, {
        weightedScore: cur.weightedScore + rw,
        watchCount: cur.watchCount + 1,
      });
    }
  }

  if (performerScores.size === 0) return [];

  // Build performer lookup for quick access
  const performerById = new Map(allPerformers.map((p) => [p.id, p]));

  // Co-performer lift: performers who appear alongside the user's top performers
  // receive a secondary score boost (mirrors the affinity calculation logic).
  const coMap = buildCoPerformerMap(
    history.filter(
      (item) =>
        item.activeWatchSeconds === undefined ||
        (Number.isFinite(item.activeWatchSeconds) && item.activeWatchSeconds > 0)
    )
  );
  const maxCoCount = Math.max(
    ...Array.from(coMap.values()).flatMap((inner) => Array.from(inner.values())),
    1
  );

  const maxWeightedScore = Math.max(
    ...Array.from(performerScores.values()).map((v) => v.weightedScore),
    1
  );

  // Finalize scores, applying saturation penalty for already-explored performers
  const results: Array<{
    id: string;
    name: string;
    score: number;
    reason: string;
    image_path?: string;
  }> = [];

  // We'll consider every performer the user has directly watched plus
  // co-performers who received a lift.
  const candidateIds = new Set<string>(performerScores.keys());
  coMap.forEach((partners, pid) => {
    const pidData = performerScores.get(pid);
    if (!pidData || pidData.weightedScore / maxWeightedScore < 0.05) return;
    partners.forEach((_count, cid) => candidateIds.add(cid));
  });

  for (const pid of candidateIds) {
    const performer = performerById.get(pid);
    if (!performer) continue; // not in allPerformers catalog, skip

    const direct = performerScores.get(pid);
    let score = direct ? direct.weightedScore / maxWeightedScore : 0;

    // Co-performer lift
    coMap.forEach((partners, sourcePid) => {
      const sourceData = performerScores.get(sourcePid);
      if (!sourceData) return;
      const sourceScore = sourceData.weightedScore / maxWeightedScore;
      if (sourceScore < 0.05) return;
      const coCount = partners.get(pid) || 0;
      if (coCount === 0) return;
      score += sourceScore * (coCount / maxCoCount) * 0.3;
    });

    // Saturation penalty: if the user has watched most of a performer's scenes,
    // demote them so fresher recommendations surface.
    const watchCount = direct?.watchCount ?? 0;
    const sceneCount = performer.sceneCount || 1;
    const saturation = Math.min(watchCount / sceneCount, 1.0);
    // Penalty ramps from 0% at saturation=0 to 40% at saturation=1
    score *= 1.0 - saturation * 0.4;

    score = Math.min(score, 1.0);

    if (score <= 0) continue;

    // Human-readable reason string
    let reason: string;
    if (watchCount >= 5) {
      reason = `You've watched ${watchCount} of their scenes`;
    } else if (watchCount >= 2) {
      reason = `You've watched ${watchCount} of their scenes`;
    } else if (watchCount === 1) {
      reason = `You recently watched one of their scenes`;
    } else {
      // Co-performer only — find the source performer name
      let sourceName = '';
      coMap.forEach((partners, sourcePid) => {
        if (sourceName) return;
        if (!partners.has(pid)) return;
        const sourceData = performerScores.get(sourcePid);
        if (!sourceData) return;
        // Find the name from history
        for (const item of history) {
          const found = item.performers?.find((p) => p.id === sourcePid);
          if (found) {
            sourceName = found.name;
            break;
          }
        }
      });
      reason = sourceName ? `Often appears with ${sourceName}` : 'Recommended for you';
    }

    results.push({
      id: pid,
      name: performer.name,
      score,
      reason,
      image_path: performer.image_path,
    });
  }

  return results.sort((a, b) => b.score - a.score).slice(0, limit);
}
