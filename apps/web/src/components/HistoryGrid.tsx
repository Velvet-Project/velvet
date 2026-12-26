import { t } from '@lingui/core/macro';

import { useAppLocale } from '../i18n/LinguiAppProvider';
import type { ViewingHistory } from '../modules/user-data/viewingHistory';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import { formatShortDate } from '../utils/formatting';
import SavedSceneCard from './SavedSceneCard';

export interface HistoryGridRow {
  entry: ViewingHistory;
  scene?: ViewingHistory | CanonicalSceneListItem;
}

export default function HistoryGrid({
  rows,
  className,
  vertical,
}: {
  rows: HistoryGridRow[];
  className: string;
  vertical?: boolean;
}) {
  const { locale } = useAppLocale();

  return (
    <div className={className}>
      {rows.map(({ entry, scene }) => {
        if (!scene) {
          const viewedAt = new Date(entry.viewedAt);
          return (
            <article
              key={entry.id}
              className="rounded-lg border border-noir-700/60 bg-noir-850 p-3"
            >
              <p className="text-sm text-pearl-400">{t`Unavailable`}</p>
              {Number.isFinite(viewedAt.getTime()) && (
                <time className="text-xs text-pearl-400" dateTime={viewedAt.toISOString()}>
                  {formatShortDate(viewedAt, locale)}
                </time>
              )}
            </article>
          );
        }

        const totalDuration = entry.totalDuration || entry.files?.[0]?.duration || 0;
        const watchedPercent =
          totalDuration > 0
            ? Math.min(100, Math.round(((entry.watchDuration || 0) / totalDuration) * 100))
            : 0;
        return (
          <div key={entry.id} className="space-y-2">
            <SavedSceneCard scene={scene} verticalPoster={vertical} />
            {watchedPercent > 0 && (
              <p className="text-xs text-pearl-400">
                {watchedPercent}
                {t`% watched`}
              </p>
            )}
          </div>
        );
      })}
    </div>
  );
}
