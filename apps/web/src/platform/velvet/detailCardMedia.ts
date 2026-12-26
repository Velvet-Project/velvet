import type { CanonicalScene } from './canonicalScenesSdk';
import { canonicalPlaybackOptions } from './canonicalPlaybackSelection';
import { libraryAssetUrl } from './generatedAssetUrl';
import { isVRPresentation } from './presentationSpecs';

// Detail responses carry the generated assets per rendition. A timeline need
// not be from the same presentation as the moving preview.
export function detailCardMedia(scene: CanonicalScene, options = canonicalPlaybackOptions(scene)) {
  const ready = (type: 'preview' | 'vtt') => {
    for (const { rendition, presentation } of options) {
      const asset = rendition.seekAssets?.find(
        (item) =>
          item.type === type &&
          item.status === 'ready' &&
          libraryAssetUrl(scene.library.id, item.url)
      );
      if (asset) {
        const { projection, stereoLayout, eyeOrder } = presentation;
        return { url: asset.url, source: { projection, stereoLayout, eyeOrder } };
      }
    }
  };
  const preview = ready('preview');
  const scrubber = ready('vtt');
  return {
    contentType: scene.contentType,
    artworkWaiting: scene.artworkWaiting,
    isVr: options.some(({ presentation }) => isVRPresentation(presentation)),
    projections: [...new Set(options.map(({ presentation }) => presentation.projection))],
    files: options.map(({ rendition }) => ({
      duration: rendition.durationMs / 1000,
      width: rendition.width,
      height: rendition.height,
    })),
    paths: { screenshot: scene.artworkUrl, preview: preview?.url, scrubber: scrubber?.url },
    vrPreview: { previewSource: preview?.source, scrubberSource: scrubber?.source },
  };
}
