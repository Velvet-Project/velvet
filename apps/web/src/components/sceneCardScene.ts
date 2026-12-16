import { GENERATED_CONTENT_URL } from '../platform/velvet/generatedAssetContent';
import { resolutionClass, resolutionRank } from '../platform/velvet/presentationSpecs';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import type { SceneVrPreview } from '../utils/recommendations';

interface SceneCardFile {
  rendition_id?: string;
  id?: string;
  projection?: string;
  duration?: number;
  width?: number;
  height?: number;
}

/** A scene as the legacy scene card receives it (Home, browse and the recommendation rows). */
export interface SceneCardScene {
  id: string;
  /** The backup still while the server holds the cover. */
  artworkWaiting?: { backupUrl: string };
  title?: string;
  libraryId?: string;
  contentType?: CanonicalSceneListItem['contentType'];
  isVr?: boolean;
  releaseDate?: string;
  projections?: CanonicalSceneListItem['projections'];
  presentationFormats?: CanonicalSceneListItem['presentationFormats'];
  cardRendition?: CanonicalSceneListItem['cardRendition'];
  width?: number;
  height?: number;
  paths?: {
    screenshot?: string;
    preview?: string | null;
    scrubber?: string | null;
    stream?: string | null;
  };
  tags?: Array<{ id: string; name: string }>;
  files?: SceneCardFile[];
  studio?: { id: string; name: string };
  studios?: Array<{ id: string; name: string }>;
  performers?: Array<{ id: string; name: string }>;
  vrPreview?: SceneVrPreview;
}

function bestCardFile(files: SceneCardFile[] | undefined, isVr: boolean) {
  let best: SceneCardFile | undefined;
  let bestRank = 0;
  let bestPixels = 0;
  for (const file of files ?? []) {
    const width = file.width ?? 0;
    const height = file.height ?? 0;
    if (!(width > 0 && height > 0)) continue;
    const rank = resolutionRank(resolutionClass(width, height, isVr));
    const pixels = width * height;
    // Core compares rendition IDs bytewise. Legacy entries without an ID keep their file order.
    const id = file.rendition_id ?? file.id;
    const bestId = best?.rendition_id ?? best?.id;
    if (
      rank > bestRank ||
      (rank === bestRank &&
        (pixels > bestPixels || (pixels === bestPixels && id && (!bestId || id < bestId))))
    ) {
      best = file;
      bestRank = rank;
      bestPixels = pixels;
    }
  }
  return best;
}

/** The scene card's scene as the canonical card reads it. */
export const toCanonicalScene = (scene: SceneCardScene): CanonicalSceneListItem => {
  const screenshot = scene.paths?.screenshot ?? '';
  const preview = scene.paths?.preview ?? '';
  const scrubber = scene.paths?.scrubber ?? '';
  const artworkReady = GENERATED_CONTENT_URL.test(screenshot);
  const previewReady = GENERATED_CONTENT_URL.test(preview);
  const durationSeconds = scene.files?.find((file) => (file.duration ?? 0) > 0)?.duration ?? 0;
  const taggedVr = scene.tags?.some((tag) => tag.name.toLowerCase() === 'virtual reality') ?? false;

  // Old snapshots may lack isVr and carry only the original VR tag.
  const isVr = scene.isVr ?? taggedVr;
  const file =
    scene.cardRendition || scene.width !== undefined ? undefined : bestCardFile(scene.files, isVr);

  return {
    id: scene.id,
    libraryId: scene.libraryId ?? '',
    contentType: scene.contentType,
    title: scene.title || 'Untitled Scene',
    description: '',
    releaseDate: scene.releaseDate,
    presentationFormats: scene.presentationFormats,
    projections: file?.projection ? [file.projection] : scene.projections,
    cardRendition: scene.cardRendition,
    performers: scene.performers ?? [],
    studios: scene.studios ?? (scene.studio ? [scene.studio] : []),
    tags: scene.tags ?? [],
    durationMs: durationSeconds > 0 ? Math.round(durationSeconds * 1000) : 0,
    width: scene.width ?? file?.width ?? 0,
    height: scene.height ?? file?.height ?? 0,
    isVr,
    interactive: false,
    organized: true,
    createdAt: '',
    updatedAt: '',
    artworkState: artworkReady ? 'ready' : 'missing',
    artworkUrl: artworkReady ? screenshot : '',
    artworkWaiting: scene.artworkWaiting,
    previewState: previewReady ? 'ready' : 'missing',
    previewUrl: previewReady ? preview : '',
    scrubberState: GENERATED_CONTENT_URL.test(scrubber) ? 'ready' : 'missing',
    scrubberUrl: GENERATED_CONTENT_URL.test(scrubber) ? scrubber : '',
    ...scene.vrPreview,
  };
};
