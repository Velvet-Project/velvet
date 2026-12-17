import { getFormattingLocale } from '../i18n/formattingLocale';

// Dates follow the app's chosen language (the active Lingui locale), not the browser's.
export const formatShortDate = (
  value: string | number | Date,
  locale?: string,
  options: Intl.DateTimeFormatOptions = { month: 'short', day: 'numeric', year: 'numeric' }
): string =>
  new Intl.DateTimeFormat(getFormattingLocale(locale), { timeZone: 'UTC', ...options }).format(
    new Date(value)
  );

export const formatDuration = (durationMs: number): string => {
  const totalSeconds = Math.max(0, Math.floor(durationMs / 1000));
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  return hours > 0
    ? `${hours}:${minutes.toString().padStart(2, '0')}:${seconds.toString().padStart(2, '0')}`
    : `${minutes.toString().padStart(2, '0')}:${seconds.toString().padStart(2, '0')}`;
};
