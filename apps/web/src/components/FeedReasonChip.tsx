import React, { useId, useState } from 'react';
import { HandThumbDownIcon, HandThumbUpIcon, SparklesIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import type { FeedReason } from '../utils/recommendations';
import { useAppLocale } from '../i18n/LinguiAppProvider';

interface FeedReasonChipProps {
  reason?: FeedReason;
  isFilm?: boolean;
  vote?: 'more' | 'dismiss';
  onVote?: (action: 'more' | 'dismiss' | 'remove') => void;
}

const explanationOf = (reason: FeedReason, isFilm?: boolean): string => {
  switch (reason.type) {
    case 'new_release':
      return t`New Release`;
    case 'recommendation':
      return reason.because ? t`Because you watched ${reason.because}` : t`Recommended`;
    case 'followed_studio':
      return t`Because you follow ${reason.studioName}`;
    case 'studio_new':
      return t`New from ${reason.studioName}`;
    case 'discovery':
      return t`Discover`;
    case 'trending':
      return t`Trending`;
    case 'performer_pick':
      return t`More with ${reason.performerName}`;
    case 'similar':
      return reason.context === 'scene'
        ? isFilm
          ? t`Shared with this film`
          : t`Shared with this scene`
        : t`Shared with this performer's scenes`;
  }
};

export default function FeedReasonChip({ reason, vote, onVote, isFilm }: FeedReasonChipProps) {
  useAppLocale();
  const [open, setOpen] = useState(false);
  const id = useId();
  if (!reason) return null;
  const label = isFilm ? t`Why this film?` : t`Why this scene?`;
  return (
    <>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={() => setOpen(!open)}
        className="flex min-h-[44px] w-full items-center gap-3 rounded-lg px-3 py-2 text-start text-sm hover:bg-noir-700 focus-visible:bg-noir-700"
      >
        <SparklesIcon className="h-5 w-5 shrink-0 text-pearl-400" aria-hidden="true" />
        {label}
      </button>
      {open && (
        <div
          id={id}
          role="region"
          aria-label={label}
          className="mx-2 mb-2 break-words rounded-lg bg-noir-900 p-3 text-sm text-pearl-300"
        >
          <p>{explanationOf(reason, isFilm)}</p>
          {reason.type === 'similar' && (
            <dl className="mt-3 space-y-2">
              {reason.performers.length > 0 && (
                <div>
                  <dt className="text-pearl-400">{t`Shared co-stars`}</dt>
                  <dd>{reason.performers.join(', ')}</dd>
                </div>
              )}
              {reason.studios.length > 0 && (
                <div>
                  <dt className="text-pearl-400">{t`Shared studios`}</dt>
                  <dd>{reason.studios.join(', ')}</dd>
                </div>
              )}
              {reason.tags.length > 0 && (
                <div>
                  <dt className="text-pearl-400">{t`Shared tags`}</dt>
                  <dd>{reason.tags.join(', ')}</dd>
                </div>
              )}
            </dl>
          )}
          {onVote && (
            <div className="mt-4 flex gap-2 border-t border-noir-700 pt-3">
              <button
                type="button"
                aria-label={t`Like this recommendation`}
                aria-pressed={vote === 'more'}
                onClick={() => onVote(vote === 'more' ? 'remove' : 'more')}
                className={`flex min-h-11 min-w-11 items-center justify-center rounded-md border focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 ${vote === 'more' ? 'border-crimson-400 text-crimson-300' : 'border-noir-700 text-pearl-300 hover:bg-noir-800'}`}
              >
                <HandThumbUpIcon className="h-5 w-5" aria-hidden="true" />
              </button>
              <button
                type="button"
                aria-label={t`Dislike this recommendation`}
                aria-pressed={vote === 'dismiss'}
                onClick={() => onVote(vote === 'dismiss' ? 'remove' : 'dismiss')}
                className={`flex min-h-11 min-w-11 items-center justify-center rounded-md border focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 ${vote === 'dismiss' ? 'border-crimson-400 text-crimson-300' : 'border-noir-700 text-pearl-300 hover:bg-noir-800'}`}
              >
                <HandThumbDownIcon className="h-5 w-5" aria-hidden="true" />
              </button>
            </div>
          )}
        </div>
      )}
    </>
  );
}
