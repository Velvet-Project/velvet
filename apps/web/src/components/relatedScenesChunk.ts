// Related scenes sit below the fold, under the player and the scene's details, so their code
// (scene cards, previews, recommendation feedback) is a chunk of its own. The scene page starts
// fetching it as it opens, beside its own reads, rather than waiting for it before rendering.
type RelatedModule = typeof import('./RelatedSceneRecommendations');

let loaded: RelatedModule | undefined;
let loading: Promise<RelatedModule> | undefined;

export const loadRelatedSceneRecommendations = (): Promise<RelatedModule> => {
  loading ??= import('./RelatedSceneRecommendations').then(
    (module) => {
      loaded = module;
      return module;
    },
    (error: unknown) => {
      // A failed chunk fetch must not poison later attempts.
      loading = undefined;
      throw error;
    }
  );
  return loading;
};

/** The related scenes module when it has already loaded, so callers can render it directly. */
export const peekRelatedSceneRecommendations = (): RelatedModule | undefined => loaded;
