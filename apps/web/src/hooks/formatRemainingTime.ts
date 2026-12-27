import { t } from '@lingui/core/macro';

// Apart from the hooks: scene cards need only this, not the code that saves progress.
export function formatRemainingTime(seconds: number): string {
  if (seconds <= 0) return '';

  const hours = Math.floor(seconds / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);

  if (hours > 0) {
    return t`${hours}h ${minutes}m left`;
  }

  return t`${minutes}m left`;
}
