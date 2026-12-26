import { canonicalPlaybackOptions, isPlayableClip } from '../velvet/canonicalPlaybackSelection';
import { getCanonicalScene } from '../velvet/canonicalScenesSdk';
import { detailCardMedia } from '../velvet/detailCardMedia';
import type { PlaylistScene } from './playlistQueryOptions';

export async function loadPlaylistScene(sceneId: string): Promise<PlaylistScene> {
  const scene = await getCanonicalScene(sceneId);
  const options = canonicalPlaybackOptions(scene);
  const media = detailCardMedia(scene, options);
  return {
    id: scene.id,
    title: scene.title,
    libraryId: scene.library.id,
    date: scene.createdAt.slice(0, 10),
    releaseDate: scene.releaseDate,
    hasVerticalClip: scene.contentType === 'scene' && !media.isVr && options.some(isPlayableClip),
    ...media,
  };
}
