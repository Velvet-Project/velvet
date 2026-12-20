import type { CanonicalScene } from './canonicalScenesSdk';
import type { VRProjectionMode } from '../../utils/vrProjection';

// Flat SBS/TB still needs the native player's stereo path; a mono Web viewport
// is not an equivalent fallback for a direct-file handoff.
export function externalPlaybackXRMode(presentation: {
  kind: string;
  stereoLayout: string;
}): 'theater' | 'immersive' {
  return presentation.kind === 'flat' && presentation.stereoLayout === 'mono'
    ? 'theater'
    : 'immersive';
}

export function canonicalPlaybackOptions(scene?: CanonicalScene) {
  return (scene?.editions ?? []).flatMap((edition) =>
    edition.presentations.flatMap((presentation) =>
      presentation.renditions.map((rendition) => ({ edition, presentation, rendition }))
    )
  );
}

export function selectClipPlayback(scene?: CanonicalScene, renditionId?: string) {
  return canonicalPlaybackOptions(scene).find(
    (option) =>
      (renditionId === undefined || renditionId === option.rendition.id) && isPlayableClip(option)
  );
}

export function isPlayableClip({
  presentation,
  rendition,
}: ReturnType<typeof canonicalPlaybackOptions>[number]) {
  return (
    isFlatPlaybackPresentation(presentation) &&
    presentation.stereoLayout === 'mono' &&
    rendition.width > 0 &&
    rendition.height > rendition.width &&
    rendition.availability.some((location) => location.available)
  );
}

export type PresentationPosture = 'flat' | 'vr180' | 'equirectangular' | 'immersive';

// presentationPosture is the web half of the server posture. The scene page,
// the flat-preference selector, and the 360 viewer all read it.
export function presentationPosture(presentation: {
  kind: string;
  projection: string;
  stereoLayout?: string;
}): PresentationPosture {
  if (presentation.kind === 'vr180' || presentation.projection === 'equirectangular_180')
    return 'vr180';
  if (
    presentation.projection === 'equirectangular_360' ||
    presentation.projection === 'equirectangular'
  ) {
    return 'equirectangular';
  }
  if (
    presentation.kind === 'vr360' ||
    presentation.kind === 'vr' ||
    presentation.projection === 'cubemap' ||
    presentation.projection === 'cubemap_360'
  )
    return 'immersive';
  return 'flat';
}

export function isFlatPlaybackPresentation(presentation: { kind: string; projection: string }) {
  return presentationPosture(presentation) === 'flat';
}

export type PlaybackSurfacePreference = 'flat' | 'immersive';

const renditionAvailable = (option: ReturnType<typeof canonicalPlaybackOptions>[number]) =>
  option.rendition.availability.some((location) => location.available);

export function sceneUsesEquirectangularViewer(
  options: ReturnType<typeof canonicalPlaybackOptions>,
  selected?: ReturnType<typeof canonicalPlaybackOptions>[number]
): boolean {
  if (!selected) return false;
  const hasFlatVersion = options.some(
    (option) => renditionAvailable(option) && isFlatPlaybackPresentation(option.presentation)
  );
  if (hasFlatVersion) return false;
  const stereo = selected.presentation.stereoLayout;
  return (
    presentationPosture(selected.presentation) === 'equirectangular' &&
    (stereo === 'mono' || stereo === '')
  );
}

/**
 * The VR view a player outside the scene page, such as the mini player, opens
 * the selected version in. It follows the scene page player: side-by-side VR180
 * starts in the 3D viewer, and mono 360 does when the scene has no flat version.
 */
export function sceneVRView(
  options: ReturnType<typeof canonicalPlaybackOptions>,
  selected?: ReturnType<typeof canonicalPlaybackOptions>[number]
): { vrProjection?: VRProjectionMode; startInVRView: boolean } {
  if (!selected) return { startInVRView: false };
  const { projection, stereoLayout } = selected.presentation;
  if (projection === 'equirectangular_180' && stereoLayout === 'side_by_side') {
    return { vrProjection: 'vr180-sbs-left', startInVRView: true };
  }
  if (sceneUsesEquirectangularViewer(options, selected)) {
    return { vrProjection: 'equirectangular-360', startInVRView: true };
  }
  return { startInVRView: false };
}

export function readySeekThumbnailUrl(
  assets: ReadonlyArray<{ type: string; status: string; url?: string }> | undefined
): string | undefined {
  const thumbnail = assets?.find(
    (asset) => asset.type === 'vtt' && asset.status === 'ready' && asset.url
  );
  return thumbnail?.url || undefined;
}

// Sprite cues are stored relative to the VTT content URL. The player resolves a
// thumbnail file against the page, so each cue has to become a root path first.
export function rewriteSeekThumbnailVtt(vtt: string, vttUrl: string): string {
  let base: URL;
  try {
    base = new URL(vttUrl, 'https://velvet.local');
  } catch {
    return vtt;
  }
  return vtt
    .split('\n')
    .map((line) => rewriteSeekThumbnailCue(line, base))
    .join('\n');
}

function rewriteSeekThumbnailCue(line: string, base: URL): string {
  const trimmed = line.trim();
  if (!trimmed || trimmed === 'WEBVTT' || trimmed.startsWith('NOTE') || trimmed.includes('-->')) {
    return line;
  }
  const hash = trimmed.indexOf('#');
  const target = hash >= 0 ? trimmed.slice(0, hash) : trimmed;
  if (!target.includes('/')) return line;
  try {
    const resolved = new URL(target, base);
    const fragment = hash >= 0 ? trimmed.slice(hash) : '';
    return `${resolved.pathname}${resolved.search}${fragment}`;
  } catch {
    return line;
  }
}

export function selectCanonicalPlayback(
  options: ReturnType<typeof canonicalPlaybackOptions>,
  renditionId?: string,
  preference?: PlaybackSurfacePreference
) {
  const requested = renditionId
    ? options.find((option) => option.rendition.id === renditionId)
    : undefined;
  if (requested) return requested;
  if (preference === 'flat') {
    const flat = options.find(
      (option) => renditionAvailable(option) && isFlatPlaybackPresentation(option.presentation)
    );
    if (flat) return flat;
  }
  if (preference === 'immersive') {
    const immersive = options.find(
      (option) => renditionAvailable(option) && !isFlatPlaybackPresentation(option.presentation)
    );
    if (immersive) return immersive;
  }
  return options.find(renditionAvailable) ?? options[0];
}
