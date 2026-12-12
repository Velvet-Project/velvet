import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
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

// Load positioning only when the card first shows a reason.
const loadPositioning = () => import('@floating-ui/dom');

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

interface OverlayProps extends FeedReasonChipProps {
  kind: 'hint' | 'panel';
  explanation: string;
  onPointerEnter: () => void;
  onPointerLeave: () => void;
  reason: FeedReason;
  id: string;
  anchor: HTMLButtonElement;
  close: (restoreFocus: boolean) => void;
}

// Use the same placement for the hint and the activated panel so the rails never clip them.
const ReasonOverlay: React.FC<OverlayProps> = ({
  kind,
  reason,
  isFilm,
  explanation,
  vote,
  onVote,
  id,
  anchor,
  close,
  onPointerEnter,
  onPointerLeave,
}) => {
  const panelRef = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (!panel) return;
    if (kind === 'panel') panel.focus({ preventScroll: true });
    const rect = anchor.getBoundingClientRect();
    // Floating UI uses bottom-end below. Match that alignment while its code loads.
    const rtl = getComputedStyle(anchor).direction === 'rtl';
    const end = rtl ? rect.left : rect.right - panel.offsetWidth;
    const viewportEnd = document.documentElement.clientWidth - panel.offsetWidth - 16;
    panel.style.left = `${Math.max(16, Math.min(end, viewportEnd))}px`;
    panel.style.top = `${rect.bottom + 4}px`;
    let stop: (() => void) | undefined;
    let cancelled = false;
    void loadPositioning()
      .then(({ autoUpdate, computePosition, flip, offset, shift }) => {
        if (cancelled) return;
        stop = autoUpdate(anchor, panel, () => {
          void computePosition(anchor, panel, {
            placement: 'bottom-end',
            strategy: 'fixed',
            middleware: [offset(4), flip({ padding: 16 }), shift({ padding: 16 })],
          }).then(({ x, y }) => {
            panel.style.left = `${x}px`;
            panel.style.top = `${y}px`;
          });
        });
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
      stop?.();
    };
  }, [anchor, kind]);

  useEffect(() => {
    const outside = (target: EventTarget | null) =>
      !(target instanceof Node) ||
      (!panelRef.current?.contains(target) && !anchor.contains(target));
    const pointer = (event: PointerEvent) => {
      if (outside(event.target)) close(false);
    };
    const key = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) {
        event.preventDefault();
        close(kind === 'panel');
      }
    };
    document.addEventListener('pointerdown', pointer, true);
    document.addEventListener('keydown', key);
    return () => {
      document.removeEventListener('pointerdown', pointer, true);
      document.removeEventListener('keydown', key);
    };
  }, [anchor, close, kind]);

  if (kind === 'hint') {
    return createPortal(
      <div
        ref={panelRef}
        id={id}
        role="tooltip"
        onPointerEnter={onPointerEnter}
        onPointerLeave={onPointerLeave}
        className="scene-card-reason-hint fixed z-[250] break-words rounded-md border border-noir-700 bg-noir-950 px-2 py-1 text-sm text-pearl-100"
      >
        {explanation}
      </div>,
      document.body
    );
  }

  return createPortal(
    <div
      ref={panelRef}
      id={id}
      role="region"
      aria-label={isFilm ? t`Why this film?` : t`Why this scene?`}
      tabIndex={-1}
      onBlur={(event) => {
        const next = event.relatedTarget;
        if (next instanceof Node && !panelRef.current?.contains(next) && !anchor.contains(next)) {
          close(false);
        }
      }}
      style={{ position: 'fixed', left: 0, top: 0 }}
      className="z-[250] max-h-[min(24rem,70dvh)] w-[min(20rem,calc(100vw-2rem))] overflow-y-auto rounded-lg border border-noir-700 bg-noir-900 p-4 text-sm text-pearl-300 focus:outline-none"
    >
      <h3 className="mb-2 font-medium text-pearl-100">
        {isFilm ? t`Why this film?` : t`Why this scene?`}
      </h3>
      <p>{explanation}</p>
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
    </div>,
    document.body
  );
};

const FeedReasonChip: React.FC<FeedReasonChipProps> = ({ reason, vote, onVote, isFilm }) => {
  useAppLocale();
  const [mode, setMode] = useState<'closed' | 'hint' | 'panel'>('closed');
  const buttonRef = useRef<HTMLButtonElement>(null);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  const hasFocus = useRef(false);
  const hasPointer = useRef(false);
  const hintId = useId();
  const panelId = useId();

  const clearTimer = useCallback(() => clearTimeout(timer.current), []);
  useEffect(() => clearTimer, [clearTimer]);
  const close = useCallback(
    (restoreFocus: boolean) => {
      if (restoreFocus) buttonRef.current?.focus();
      clearTimer();
      setMode('closed');
    },
    [clearTimer]
  );
  const showHint = () => {
    clearTimer();
    setMode((current) => (current === 'panel' ? current : 'hint'));
  };
  const hideHint = () => {
    clearTimer();
    if (!hasFocus.current && !hasPointer.current) {
      // Leave time to cross the gap between the button and its portal.
      timer.current = setTimeout(() => {
        setMode((current) => (current === 'hint' ? 'closed' : current));
      }, 150);
    }
  };

  if (!reason) return null;
  const explanation = explanationOf(reason, isFilm);
  const open = mode === 'panel';
  return (
    <div className="absolute end-0 top-0">
      <button
        ref={buttonRef}
        type="button"
        aria-label={isFilm ? t`Why this film?` : t`Why this scene?`}
        aria-describedby={open ? undefined : hintId}
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        onPointerEnter={(event) => {
          if (event.pointerType === 'touch') return;
          hasPointer.current = true;
          showHint();
        }}
        onPointerLeave={(event) => {
          if (event.pointerType === 'touch') return;
          hasPointer.current = false;
          hideHint();
        }}
        onFocus={(event) => {
          hasFocus.current = event.currentTarget.matches(':focus-visible');
          showHint();
        }}
        onBlur={() => {
          hasFocus.current = false;
          hideHint();
        }}
        onPointerDown={(event) => {
          if (event.pointerType !== 'touch') return;
          clearTimer();
          timer.current = setTimeout(showHint, 500);
        }}
        onPointerUp={clearTimer}
        onPointerCancel={clearTimer}
        onClick={() => {
          clearTimer();
          setMode((current) => (current === 'panel' ? 'closed' : 'panel'));
        }}
        className="flex min-h-11 min-w-11 items-center justify-center rounded-md text-pearl-400 transition-colors hover:text-crimson-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      >
        <SparklesIcon className="h-4 w-4" aria-hidden="true" />
      </button>
      {mode === 'closed' && (
        <span id={hintId} hidden>
          {explanation}
        </span>
      )}
      {mode !== 'closed' && buttonRef.current && (
        <ReasonOverlay
          kind={mode}
          isFilm={isFilm}
          reason={reason}
          explanation={explanation}
          vote={vote}
          onVote={onVote}
          id={open ? panelId : hintId}
          anchor={buttonRef.current}
          close={close}
          onPointerEnter={() => {
            hasPointer.current = true;
            clearTimer();
          }}
          onPointerLeave={() => {
            hasPointer.current = false;
            hideHint();
          }}
        />
      )}
    </div>
  );
};

export default React.memo(FeedReasonChip);
