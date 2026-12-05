import { t } from '@lingui/core/macro';

import type { PlaybackPlan } from '../platform/velvet/canonicalScenesSdk';

export type PlaybackAudioStream = NonNullable<PlaybackPlan['audioStreams']>[number];

// Tags that name no language (Intl.DisplayNames calls und "root").
const NO_LANGUAGE = new Set(['', 'und', 'mis', 'mul', 'zxx', 'qaa']);

const CODEC_NAMES: Record<string, string> = {
  aac: 'AAC',
  ac3: 'AC-3',
  eac3: 'E-AC-3',
  opus: 'Opus',
  dts: 'DTS',
  truehd: 'TrueHD',
  flac: 'FLAC',
  mp3: 'MP3',
  vorbis: 'Vorbis',
  alac: 'ALAC',
};

/** The stream's language in the viewer's locale; empty when it names none. */
export function audioLanguageName(language: string | undefined, locale: string): string {
  const tag = (language ?? '').trim();
  if (NO_LANGUAGE.has(tag.toLowerCase())) return '';
  try {
    const locales = locale ? [locale, 'en'] : ['en'];
    const name = new Intl.DisplayNames(locales, { type: 'language', fallback: 'none' }).of(tag);
    if (name) return name;
  } catch {
    // Not a language tag: shown as written.
  }
  return tag.toUpperCase();
}

const channelName = (stream: PlaybackAudioStream): string => {
  const layout = (stream.channelLayout ?? '').replace(/\(.*\)$/, '').trim().toLowerCase();
  if (layout === 'mono') return t`Mono`;
  if (layout === 'stereo') return t`Stereo`;
  if (/^\d+\.\d+(\.\d+)?$/.test(layout)) return layout;
  switch (stream.channels) {
    case 0:
      return '';
    case 1:
      return t`Mono`;
    case 2:
      return t`Stereo`;
    case 6:
      return '5.1';
    case 8:
      return '7.1';
    default:
      return t`${stream.channels} channels`;
  }
};

/**
 * A menu label for each stream: its language (or "Track n"), then what tells same-language streams
 * apart: title, codec and channels (from the layout when known); alike labels add "Track n".
 */
export function audioStreamLabels(streams: PlaybackAudioStream[], locale: string): string[] {
  const labels = streams.map((stream, position) => {
    const number = position + 1;
    const language = audioLanguageName(stream.language, locale) || t`Track ${number}`;
    const codec = CODEC_NAMES[stream.codec.toLowerCase()] ?? stream.codec.toUpperCase();
    const details = [stream.title?.trim(), [codec, channelName(stream)].filter(Boolean).join(' ')]
      .filter(Boolean)
      .join(' · ');
    return details ? `${language} · ${details}` : language;
  });
  // Streams that read alike are told apart by their number.
  return labels.map((label, position) => {
    const number = position + 1;
    return labels.indexOf(label) !== labels.lastIndexOf(label) ? `${label} · ${t`Track ${number}`}` : label;
  });
}
