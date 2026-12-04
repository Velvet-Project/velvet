// Recommendation feedback applied to a list: dismissed scenes leave, "less" sinks, "more" rises.
// Pure, so Web's server loads it with Node's type stripping.
import type { RecommendationFeedback } from '../../platform/velvet/recommendationFeedbackSdk';
import type { Scene } from '../../utils/recommendationScoring';

export function feedbackMatches(scene: Scene, feedback: RecommendationFeedback): boolean {
  if (scene.libraryId !== feedback.libraryId) return false;
  if (feedback.kind === 'scene') return scene.id === feedback.id;
  const entities =
    feedback.kind === 'studio'
      ? (scene.studios ?? (scene.studio ? [scene.studio] : []))
      : feedback.kind === 'performer'
        ? scene.performers
        : scene.tags;
  return entities?.some((entity) => entity.id === feedback.id) ?? false;
}
export function applyRecommendationFeedback<T extends Scene>(
  items: readonly T[],
  feedback: readonly RecommendationFeedback[]
): T[] {
  return items
    .filter(
      (scene) => !feedback.some((row) => row.action === 'dismiss' && feedbackMatches(scene, row))
    )
    .map((scene, index) => ({
      scene,
      index,
      discount:
        feedback.filter((row) => row.action === 'less' && feedbackMatches(scene, row)).length -
        (feedback.some((row) => row.action === 'more' && feedbackMatches(scene, row)) ? 1 : 0),
    }))
    .sort((a, b) => a.discount - b.discount || a.index - b.index)
    .map(({ scene }) => scene);
}
