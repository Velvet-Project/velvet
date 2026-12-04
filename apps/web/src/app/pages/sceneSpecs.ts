import { t } from '@lingui/core/macro';
import {
  isVRPresentation,
  resolutionClass,
  resolutionRank,
} from '../../platform/velvet/presentationSpecs';

// The scene page's spec grid and feature badge. Every value comes from the scene
// Core already sends; a value that is unknown is left out rather than shown as "unknown".

export interface SpecPresentation {
  kind: string;
  projection: string;
  stereoLayout: string;
  horizontalFov?: number;
}

export interface SpecRendition {
  width: number;
  height: number;
  durationMs: number;
  frameRate: string;
  availability: ReadonlyArray<{ available: boolean }>;
  timedActions?: ReadonlyArray<{ enabled: boolean; status: string }>;
}

export interface SpecVersion {
  presentation: SpecPresentation;
  rendition: SpecRendition;
}

export type SceneSpecKey = 'duration' | 'releaseDate' | 'resolution' | 'fps' | 'degree' | 'format';

export interface SceneSpec {
  key: SceneSpecKey;
  value: string;
}

const isAvailable = (version: SpecVersion) =>
  version.rendition.availability.some((location) => location.available);

/**
 * Every available version's resolution class, highest first and each once. The versions are the
 * ones the version picker offers (available renditions), so the line matches the picker.
 */
export const sceneResolutions = (versions: ReadonlyArray<SpecVersion>): string[] => {
  const labels = new Set<string>();
  for (const version of versions) {
    if (!isAvailable(version)) continue;
    const { width, height } = version.rendition;
    const label = resolutionClass(width, height, isVRPresentation(version.presentation));
    if (label) labels.add(label);
  }
  return [...labels].sort((a, b) => resolutionRank(b) - resolutionRank(a));
};

/** Frames per second with at most two decimals ("60", "59.94"), or '' when unknown. */
export const framesPerSecond = (frameRate: string | undefined): string => {
  const parts = (frameRate ?? '').split('/');
  if (parts.length > 2 || !parts[0]) return '';
  const denominator = parts.length === 2 ? Number(parts[1]) : 1;
  const rate = Number(parts[0]) / denominator;
  return denominator > 0 && Number.isFinite(rate) && rate > 0
    ? String(Number(rate.toFixed(2)))
    : '';
};

/** 180°, 360° or fisheye for a VR presentation; '' when Velvet cannot tell. */
export const vrDegree = (presentation: SpecPresentation): string => {
  const projection = presentation.projection.toLowerCase();
  const kind = presentation.kind.toLowerCase();
  if (projection.startsWith('fisheye')) {
    const fov = presentation.horizontalFov ?? Number(projection.split('_')[1]);
    if (!Number.isFinite(fov) || fov <= 0) return t`Fisheye`;
    const degrees = Math.round(fov);
    return t`${degrees}° fisheye`;
  }
  if (projection === 'equirectangular_180' || kind === 'vr180') return '180°';
  if (
    projection === 'equirectangular_360' ||
    projection === 'equirectangular' ||
    projection === 'cubemap' ||
    projection === 'cubemap_360' ||
    kind === 'vr360'
  )
    return '360°';
  return '';
};

/** 3D with its layout, or 2D, for a VR presentation; '' when the layout is unknown. */
export const vrFormat = (presentation: SpecPresentation): string => {
  switch (presentation.stereoLayout.toLowerCase()) {
    case 'side_by_side':
      return '3D (SBS)';
    case 'top_bottom':
      return '3D (OU)';
    case 'mono':
    case 'none':
    case '2d':
      return '2D';
    default:
      return '';
  }
};

export const formatSpecDuration = (durationMs: number): string => {
  if (!(durationMs > 0)) return '';
  const totalSeconds = Math.round(durationMs / 1000);
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  return hours > 0
    ? `${hours}:${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`
    : `${minutes}:${String(seconds).padStart(2, '0')}`;
};

interface SceneSpecInput {
  /** The version playing (or about to play) on the page. */
  selected?: {
    presentation: SpecPresentation;
    rendition: Pick<SpecRendition, 'durationMs' | 'frameRate'>;
  };
  /** Every version of the scene, in the picker's order. */
  versions: ReadonlyArray<SpecVersion>;
  /** The release date as the page shows it, or '' when the scene has none. */
  releaseDate: string;
}

/**
 * The spec grid's rows in display order. Duration and FPS describe the selected version;
 * Resolution lists every available version. Degree and Format appear only for a VR scene and
 * describe the selected version when it is VR, otherwise the first available VR version.
 */
export const deriveSceneSpecs = ({
  selected,
  versions,
  releaseDate,
}: SceneSpecInput): SceneSpec[] => {
  const vrVersion =
    selected && isVRPresentation(selected.presentation)
      ? selected
      : versions.find((version) => isAvailable(version) && isVRPresentation(version.presentation));
  const rows: SceneSpec[] = [
    { key: 'duration', value: selected ? formatSpecDuration(selected.rendition.durationMs) : '' },
    { key: 'releaseDate', value: releaseDate },
    { key: 'resolution', value: sceneResolutions(versions).join(', ') },
    { key: 'fps', value: framesPerSecond(selected?.rendition.frameRate) },
    { key: 'degree', value: vrVersion ? vrDegree(vrVersion.presentation) : '' },
    { key: 'format', value: vrVersion ? vrFormat(vrVersion.presentation) : '' },
  ];
  return rows.filter((row) => row.value !== '');
};

/**
 * The interactive-script badge rule: some version of the scene has a bound interactive track that
 * is enabled and playable. Binding, unbinding and offsets stay in the admin edit area.
 */
export const hasInteractiveScript = (versions: ReadonlyArray<SpecVersion>): boolean =>
  versions.some((version) =>
    (version.rendition.timedActions ?? []).some(
      (track) => track.enabled && track.status === 'playable'
    )
  );

/** The short label for a presentation: 2D, VR180 or VR360. */
export const presentationLabel = (kind: string, projection: string): string => {
  if (kind === 'vr180' || projection === 'equirectangular_180') return 'VR180';
  if (
    kind === 'vr360' ||
    kind === 'vr' ||
    projection === 'equirectangular_360' ||
    projection === 'cubemap' ||
    projection === 'cubemap_360'
  )
    return 'VR360';
  return '2D';
};
