import { canonicalPlaybackOptions, isPlayableClip } from '../velvet/canonicalPlaybackSelection';
import { getCanonicalScene } from '../velvet/canonicalScenesSdk';
import { isVRPresentation } from '../velvet/presentationSpecs';
import type { PlaylistScene } from './playlistQueryOptions';

export async function loadPlaylistScene(sceneId: string): Promise<PlaylistScene> {
  const scene = await getCanonicalScene(sceneId);
  const options = canonicalPlaybackOptions(scene);
  const projections = [...new Set(options.map(({ presentation }) => presentation.projection))];
  const isVr = options.some(({ presentation }) => isVRPresentation(presentation));
  return {
    id: scene.id,
    title: scene.title,
    libraryId: scene.library.id,
    date: scene.createdAt.slice(0, 10),
    releaseDate: scene.releaseDate,
    hasVerticalClip: scene.contentType === 'scene' && !isVr && options.some(isPlayableClip),
    isVr,
    projections,
    paths: { ...(scene.artworkUrl ? { screenshot: scene.artworkUrl } : {}) },
    files: options.map(({ rendition }) => ({
      duration: rendition.durationMs / 1000,
      width: rendition.width,
      height: rendition.height,
    })),
  };
}
