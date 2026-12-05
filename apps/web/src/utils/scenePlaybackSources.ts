import { t } from '@lingui/core/macro';
import { isSafariUserAgent } from './safariUserAgent';
export interface ScenePlaybackFile {
  path?: string;
  duration: number;
  video_codec?: string;
  width?: number;
  height?: number;
  frame_rate?: number;
  bit_rate?: number;
}

export interface ScenePlaybackStream {
  url?: string;
  label?: string;
  mime_type?: string;
}

export interface ScenePlaybackOption {
  label: string;
  value: number;
  kind: 'file' | 'hls';
  fileIndex?: number;
  src?: string;
}

export interface BuildScenePlaybackSourcesInput {
  sceneId: string;
  files?: ScenePlaybackFile[];
  sceneStreams?: unknown[];
  sceneStreamFallback: string;
  activeOptionIndex: number;
  activeFileIndex?: number;
  resolveProxyPath: (path: string) => string | null | undefined;
}

export interface ScenePlaybackSources {
  playbackOptions: ScenePlaybackOption[];
  activePlaybackOption: ScenePlaybackOption | undefined;
  activeFile: ScenePlaybackFile | undefined;
  activeFileIndex: number;
  activeStreamSrc: string;
  activeDownloadSrc: string;
  versionOptions: Array<{ label: string; value: number }>;
}

const SCENE_FILE_VERSION_PREFERENCE_KEY = 'scene-file-version-preference';
const SCENE_FILE_STREAM_SRC_CACHE_LIMIT = 100;
const sceneFileStreamSrcCache = new Map<string, string>();

interface StoredSceneFileVersionPreference {
  height: number;
}

export const getSceneFileVersionLabel = (file: ScenePlaybackFile, index: number): string => {
  const heightLabel = typeof file.height === 'number' ? `${file.height}p` : undefined;
  const codecLabel = file.video_codec ? file.video_codec.toUpperCase() : undefined;
  const parts = [heightLabel, codecLabel].filter(Boolean);

  return parts.length > 0 ? parts.join(' ') : `File ${index + 1}`;
};

export const readPreferredSceneFileHeight = (): number | null => {
  try {
    const raw = window.sessionStorage.getItem(SCENE_FILE_VERSION_PREFERENCE_KEY);
    if (!raw) return null;

    const parsed = JSON.parse(raw) as StoredSceneFileVersionPreference;
    return typeof parsed.height === 'number' && parsed.height > 0 ? parsed.height : null;
  } catch {
    return null;
  }
};

export const savePreferredSceneFileHeight = (height: number | undefined): void => {
  if (typeof height !== 'number' || height <= 0) {
    return;
  }

  try {
    window.sessionStorage.setItem(
      SCENE_FILE_VERSION_PREFERENCE_KEY,
      JSON.stringify({ height } satisfies StoredSceneFileVersionPreference)
    );
  } catch {
    // Best-effort session preference; storage failures should not affect playback.
  }
};

export { isSafariUserAgent } from './safariUserAgent';

const getSceneFilePreferenceScore = (file: ScenePlaybackFile): number => {
  if (typeof file.bit_rate === 'number' && file.bit_rate > 0) {
    return file.bit_rate;
  }

  if (typeof file.height === 'number' && file.height > 0) {
    return file.height;
  }

  if (typeof file.width === 'number' && file.width > 0) {
    return file.width;
  }

  return Number.MAX_SAFE_INTEGER;
};

const getPreferredSceneFileIndexByHeight = (
  files: ScenePlaybackFile[],
  preferredHeight: number | null | undefined
): number | null => {
  if (typeof preferredHeight !== 'number' || preferredHeight <= 0) {
    return null;
  }

  const exactIndex = files.findIndex((file) => file.height === preferredHeight);
  if (exactIndex >= 0) {
    return exactIndex;
  }

  if (preferredHeight >= 2160) {
    const first4kIndex = files.findIndex(
      (file) => typeof file.height === 'number' && file.height >= 2160
    );

    return first4kIndex >= 0 ? first4kIndex : null;
  }

  return null;
};

export const getPreferredSceneFileIndex = (
  files: ScenePlaybackFile[] | undefined,
  userAgent: string,
  preferredHeight?: number | null
): number => {
  if (!Array.isArray(files) || files.length === 0) {
    return 0;
  }

  const preferredHeightIndex = getPreferredSceneFileIndexByHeight(files, preferredHeight);
  if (preferredHeightIndex !== null) {
    return preferredHeightIndex;
  }

  if (!isSafariUserAgent(userAgent)) {
    return 0;
  }

  return files.reduce((bestIndex, file, index) => {
    const currentScore = getSceneFilePreferenceScore(file);
    const bestScore = getSceneFilePreferenceScore(files[bestIndex]);

    return currentScore < bestScore ? index : bestIndex;
  }, 0);
};

export const isSupportedSceneFileStreamPath = (filePath?: string): filePath is string =>
  typeof filePath === 'string' && filePath.trim().length > 0;

export const supportsSceneFileVersionSelection = (files?: ScenePlaybackFile[]): boolean =>
  Array.isArray(files) &&
  files.length > 1 &&
  files.every((file) => isSupportedSceneFileStreamPath(file.path));

export const getSceneFileStreamSrc = (
  sceneId: string,
  file: ScenePlaybackFile | undefined,
  fallbackSrc: string
): string => {
  const filePath = file?.path;

  if (!isSupportedSceneFileStreamPath(filePath)) {
    return fallbackSrc;
  }

  const cacheKey = `${sceneId}\n${filePath}\n${fallbackSrc}`;
  const cached = sceneFileStreamSrcCache.get(cacheKey);
  if (cached) {
    return cached;
  }

  const src = `/media/scene/${sceneId}/file?path=${encodeURIComponent(filePath)}`;
  sceneFileStreamSrcCache.set(cacheKey, src);
  if (sceneFileStreamSrcCache.size > SCENE_FILE_STREAM_SRC_CACHE_LIMIT) {
    const firstKey = sceneFileStreamSrcCache.keys().next().value;
    if (firstKey) {
      sceneFileStreamSrcCache.delete(firstKey);
    }
  }

  return src;
};

export const resetScenePlaybackSourceCachesForTests = (): void => {
  sceneFileStreamSrcCache.clear();
};

export const isHlsSceneStream = (
  value: unknown
): value is Required<Pick<ScenePlaybackStream, 'url'>> & ScenePlaybackStream => {
  if (!value || typeof value !== 'object') {
    return false;
  }

  const record = value as Record<string, unknown>;
  const url = typeof record.url === 'string' ? record.url : '';
  const mimeType = typeof record.mime_type === 'string' ? record.mime_type.toLowerCase() : '';

  return url.includes('.m3u8') || mimeType.includes('mpegurl');
};

export const withSceneFilePathQuery = (
  src: string,
  file: ScenePlaybackFile | undefined
): string => {
  if (!file?.path) {
    return src;
  }

  const [pathAndQuery, hash = ''] = src.split('#');
  const [pathPart, queryPart = ''] = pathAndQuery.split('?');
  const params = new URLSearchParams(queryPart);
  params.set('path', file.path);
  const nextQuery = params.toString();
  return `${pathPart}${nextQuery ? `?${nextQuery}` : ''}${hash ? `#${hash}` : ''}`;
};

export const toHlsAutoSrc = (src: string): string => {
  const [pathAndQuery, hash = ''] = src.split('#');
  const [pathPart, queryPart = ''] = pathAndQuery.split('?');
  const params = new URLSearchParams(queryPart);
  params.delete('resolution');
  const nextQuery = params.toString();
  return `${pathPart}${nextQuery ? `?${nextQuery}` : ''}${hash ? `#${hash}` : ''}`;
};

export const buildScenePlaybackSources = ({
  sceneId,
  files,
  sceneStreams = [],
  sceneStreamFallback,
  activeOptionIndex,
  activeFileIndex: selectedFileIndex = 0,
  resolveProxyPath,
}: BuildScenePlaybackSourcesInput): ScenePlaybackSources => {
  const canSelectSceneFileVersion = supportsSceneFileVersionSelection(files);
  const fileOptions: ScenePlaybackOption[] =
    files
      ?.map((file, index) => ({
        label: getSceneFileVersionLabel(file, index),
        value: index,
        kind: 'file' as const,
        fileIndex: index,
      }))
      .filter((option) => canSelectSceneFileVersion || option.value === 0) || [];

  const seenStreamUrls = new Set<string>();
  const fixedHlsOptions = sceneStreams.flatMap((stream): ScenePlaybackOption[] => {
    if (!isHlsSceneStream(stream)) {
      return [];
    }

    const src = resolveProxyPath(stream.url) || stream.url;
    if (!src || seenStreamUrls.has(src)) {
      return [];
    }
    seenStreamUrls.add(src);

    return [
      {
        label: stream.label === 'HLS' ? 'HLS Original' : stream.label || 'HLS',
        value: fileOptions.length + seenStreamUrls.size - 1,
        kind: 'hls',
        src,
      },
    ];
  });

  const autoHlsSrc = fixedHlsOptions[0]?.src ? toHlsAutoSrc(fixedHlsOptions[0].src) : '';
  const hlsOptions: ScenePlaybackOption[] = autoHlsSrc
    ? [
        {
          label: t`HLS Auto`,
          value: fileOptions.length,
          kind: 'hls',
          src: autoHlsSrc,
        },
        ...fixedHlsOptions.map((option, index) => ({
          ...option,
          value: fileOptions.length + index + 1,
        })),
      ]
    : fixedHlsOptions;

  const playbackOptions = [...fileOptions, ...hlsOptions];
  const activePlaybackOption =
    playbackOptions.find((option) => option.value === activeOptionIndex) || playbackOptions[0];
  const activeFileIndex =
    activePlaybackOption?.kind === 'file' && typeof activePlaybackOption.fileIndex === 'number'
      ? activePlaybackOption.fileIndex
      : selectedFileIndex;
  const activeFile = files?.[activeFileIndex] || files?.[0];
  const fallbackStreamSrc = resolveProxyPath(sceneStreamFallback) || '';
  const fileStreamSrc = getSceneFileStreamSrc(sceneId, activeFile, fallbackStreamSrc);
  const activeStreamSrc =
    activePlaybackOption?.kind === 'hls' && activePlaybackOption.src
      ? withSceneFilePathQuery(activePlaybackOption.src, activeFile)
      : fileStreamSrc;

  return {
    playbackOptions,
    activePlaybackOption,
    activeFile,
    activeFileIndex,
    activeStreamSrc,
    activeDownloadSrc: fileStreamSrc,
    versionOptions:
      playbackOptions.length > 1
        ? playbackOptions.map((option) => ({ label: option.label, value: option.value }))
        : [],
  };
};
