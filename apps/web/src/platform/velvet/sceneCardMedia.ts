import type { CanonicalSceneListItem } from './canonicalScenesSdk';

// Keep each preview and timeline paired with its own presentation. The two
// generated assets can come from different versions of a scene.
export function summaryCardMedia(scene: CanonicalSceneListItem) {
  return {
    contentType: scene.contentType,
    artworkWaiting: scene.artworkWaiting,
    paths: {
      screenshot: scene.artworkState === 'ready' ? scene.artworkUrl : '',
      preview: scene.previewState === 'ready' ? scene.previewUrl : undefined,
      scrubber: scene.scrubberState === 'ready' ? scene.scrubberUrl : undefined,
    },
    vrPreview: {
      previewSource: scene.previewSource,
      scrubberSource: scene.scrubberSource,
      stereoPreviewState: scene.stereoPreviewState,
      stereoPreviewUrl: scene.stereoPreviewUrl,
      stereoPreview: scene.stereoPreview,
    },
  };
}
