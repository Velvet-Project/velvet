import React, { useEffect, useRef, useState } from 'react';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';

import {
  listPerformerProposals,
  markPerformerProposalSeen,
  type PerformerProposal,
  type PerformerProposalReason,
  type PerformerProposalStatus,
} from '../../../platform/admin/performerProposalsApi';
import { currentAccountKey, useAccountKey } from '../../../platform/query/accountQueries';
import { queryKeys } from '../../../platform/query/keys';
import ReviewItem from './performerReview/ReviewItem';
import {
  reasonLabel,
  reviewReason,
  reviewReasons as reasons,
} from './performerReview/reviewLabels';
import { isShortcutSuppressed, prefersReducedMotion } from './performerReview/reviewKeys';

const control =
  'min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';

// The last reason filter, remembered per browser; every reason when none is stored or storage is
// unavailable.
const legacyReasonFilterKey = 'velvet.possibleSamePerformers.reasons';
const reasonFilterKey = `${legacyReasonFilterKey}.v2`;

const rememberedReasons = (): PerformerProposalReason[] => {
  try {
    const saved = window.localStorage.getItem(reasonFilterKey);
    const stored = JSON.parse(
      saved ?? window.localStorage.getItem(legacyReasonFilterKey) ?? 'null'
    ) as unknown;
    if (Array.isArray(stored)) {
      return reasons.filter(
        (reason) => stored.includes(reason) || (!saved && reason === 'provider_id_rehome')
      );
    }
  } catch {
    // Storage unavailable or unreadable: every reason.
  }
  return [...reasons];
};

const rememberReasons = (included: PerformerProposalReason[]) => {
  try {
    window.localStorage.setItem(reasonFilterKey, JSON.stringify(included));
  } catch {
    // Not remembered; the filter still applies.
  }
};

const itemTitle = (proposal: PerformerProposal): string => {
  const names = proposal.performers
    .filter((performer) => !performer.missing)
    .map((performer) => performer.name);
  return [...new Set(names)].join(' · ') || t`A performer that no longer exists`;
};

// An item's place in the queue, as announced when it is shown.
const placeIn = (where: number, total: number, name: string) => t`${where} of ${total}: ${name}`;

/**
 * The possible-same-performer review queue: one item at a time, full
 * width, with its candidates side by side; a decision moves on to the next item. The remaining
 * items are listed beside it (under it on a narrow screen). Velvet follows StashDB: two StashDB
 * performers are merged only when StashDB merges them.
 */
const PerformerReviewQueue: React.FC<{ libraryId: string }> = ({ libraryId }) => {
  const [status, setStatus] = useState<PerformerProposalStatus>('pending');
  // Every reason by default, name-only pairs included; an administrator includes or excludes each,
  // and this browser remembers the last choice.
  const [included, setIncluded] = useState<PerformerProposalReason[]>(rememberedReasons);
  const [later, setLater] = useState<string[]>([]);
  // Stays cards hidden with "Hide for now": only in this queue, recorded nowhere, so
  // they come back the next time it loads.
  const [hidden, setHidden] = useState<string[]>([]);
  const [currentId, setCurrentId] = useState<string | null>(null);
  const [announcement, setAnnouncement] = useState('');
  // The item whose decision is being saved: until it settles the queue holds still, so the item
  // decided is the one on screen when the queue moves on.
  const [deciding, setDeciding] = useState<string | null>(null);
  const lastIndex = useRef(0);
  const moved = useRef(false);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const listRef = useRef<HTMLOListElement>(null);
  const everyReason = included.length === reasons.length;
  const includedCount = included.length;
  const reasonCount = reasons.length;
  const toggle = (value: PerformerProposalReason) => {
    const next = included.includes(value)
      ? included.filter((reason) => reason !== value)
      : reasons.filter((reason) => reason === value || included.includes(reason));
    setIncluded(next);
    rememberReasons(next);
    setCurrentId(null);
  };
  const proposals = useInfiniteQuery({
    queryKey: queryKeys.performerProposals(libraryId, status, included.join(',')),
    queryFn: ({ pageParam, signal }) =>
      listPerformerProposals(
        libraryId,
        { status, reasons: everyReason ? undefined : included, cursor: pageParam || undefined },
        signal
      ),
    initialPageParam: '',
    networkMode: 'always',
    retry: false,
    getNextPageParam: (page) => page.nextCursor ?? undefined,
    enabled: included.length > 0,
  });
  const loaded = (proposals.data?.pages ?? []).flatMap((page) => page.items);
  const hiddenIds = new Set(hidden);
  const laterIds = new Set(later);
  const ordered: PerformerProposal[] = [];
  const deferred: PerformerProposal[] = [];
  for (const item of loaded) {
    if (hiddenIds.has(item.id)) continue;
    if (laterIds.has(item.id)) deferred.push(item);
    else ordered.push(item);
  }

  for (const item of deferred) ordered.push(item);
  // The server's total counts a hidden card; what is shown does not.
  const total = Math.max(
    (proposals.data?.pages[0]?.total ?? 0) - (loaded.length - ordered.length),
    ordered.length
  );
  // The item shown: the one chosen, else the one now at the place of the item that left.
  const found = ordered.findIndex((item) => item.id === currentId);
  const index = found >= 0 ? found : Math.min(lastIndex.current, Math.max(ordered.length - 1, 0));
  const current = ordered[index];
  const position = index + 1;
  useEffect(() => {
    lastIndex.current = index;
  }, [index]);
  // What is on screen now, for a decision that was saved after the click that made it.
  const onScreen = useRef<{
    id?: string;
    ordered: PerformerProposal[];
    index: number;
    total: number;
  }>({ ordered: [], index: 0, total: 0 });
  useEffect(() => {
    onScreen.current = { id: current?.id, ordered, index, total };
  });

  // where is the target's place once shown, when the move reorders the queue (Later).
  const show = (
    target: PerformerProposal | undefined,
    lead?: string,
    at?: number,
    count: number = total
  ) => {
    if (!target) return;
    moved.current = true;
    setCurrentId(target.id);
    const where = at ?? ordered.findIndex((item) => item.id === target.id) + 1;
    const place = placeIn(where, count, itemTitle(target));
    setAnnouncement(lead ? `${lead} ${place}` : place);
  };
  const busy = deciding !== null;
  const account = useAccountKey();
  const client = useQueryClient();
  const [selected, select] = useState(new Map<string, string>());
  const [batchError, setBatchError] = useState(false);
  useEffect(() => {
    select(new Map());
    setBatchError(false);
  }, [account, libraryId, status, included]);
  const eligible = (item: PerformerProposal) =>
    status === 'pending' &&
    item.status === 'pending' &&
    item.reason === 'provider_id_rehome' &&
    item.staysFingerprint;
  const batch = ordered.filter(
    (item) => eligible(item) && selected.get(item.id) === item.staysFingerprint
  );
  const count = batch.length;
  const markSelected = async () => {
    if (
      busy ||
      !count ||
      !window.confirm(
        t`Mark ${count} selected reviews as seen until their evidence changes? No records will move or merge.`
      )
    )
      return;
    setDeciding('batch');
    setBatchError(false);
    try {
      for (const item of batch) {
        if (!listRef.current || currentAccountKey() !== account) break;
        await markPerformerProposalSeen(libraryId, item.id, item.staysFingerprint!);
        select((previous) => {
          const next = new Map(previous);
          next.delete(item.id);
          return next;
        });
      }
    } catch {
      setBatchError(true);
    } finally {
      await client.invalidateQueries({ queryKey: queryKeys.performerProposalsRoot(libraryId) });
      setDeciding(null);
    }
  };
  const showPrevious = () => {
    if (!busy) show(ordered[index - 1]);
  };
  const showNext = () => {
    if (!busy) show(ordered[index + 1]);
  };
  // A saved decision moves on from the decided item only while it is still the one on screen;
  // the decided item leaves the list on the refetch, so the one after it is shown now.
  const decided = (id: string) => {
    const shown = onScreen.current;
    const next = shown.ordered[shown.index + 1] ?? shown.ordered[shown.index - 1];
    if (shown.id !== id || !next) {
      setAnnouncement(t`Decision saved.`);
      return;
    }
    const at = shown.ordered.findIndex((item) => item.id === next.id) + 1;
    show(next, t`Decision saved.`, at, shown.total);
  };

  // Load the next page before the queue reaches its end.
  const { hasNextPage, isFetchingNextPage, fetchNextPage } = proposals;
  useEffect(() => {
    if (hasNextPage && !isFetchingNextPage && ordered.length > 0 && index >= ordered.length - 3) {
      void fetchNextPage();
    }
  }, [hasNextPage, isFetchingNextPage, fetchNextPage, index, ordered.length]);

  // After a move, the new item's heading takes focus (a decision's button has gone) and the list
  // keeps the item in view, without animation when the viewer asked for reduced motion.
  useEffect(() => {
    if (!moved.current) return;
    moved.current = false;
    headingRef.current?.focus({ preventScroll: true });
    const entry = listRef.current?.querySelector<HTMLElement>('[aria-current="true"]');
    if (typeof entry?.scrollIntoView === 'function') {
      entry.scrollIntoView({
        block: 'nearest',
        behavior: prefersReducedMotion() ? 'auto' : 'smooth',
      });
    }
  }, [current?.id]);

  // Previous and next; the item handles its own decisions.
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (isShortcutSuppressed(event)) return;
      if (event.key === 'ArrowLeft') {
        event.preventDefault();
        showPrevious();
      } else if (event.key === 'ArrowRight') {
        event.preventDefault();
        showNext();
      }
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  });

  return (
    <div>
      {/* The reason menu is placed against this full-width row on a narrow screen, so it stays
          inside the screen wherever its button wraps to. */}
      <div className="relative flex flex-wrap items-center gap-3">
        <label className="flex items-center gap-2 text-sm text-pearl-300">
          {t`Show`}
          <select
            disabled={busy}
            className={control}
            value={status}
            onChange={(event) => {
              setStatus(event.target.value as PerformerProposalStatus);
              setCurrentId(null);
            }}
          >
            <option value="pending">{t`Waiting for a decision`}</option>
            <option value="keep_separate">{t`Decided not the same person`}</option>
            <option value="matched">{t`Resolved by the scene rule`}</option>
          </select>
        </label>
        <details className="sm:relative">
          <summary
            className={`${control} flex cursor-pointer list-none items-center gap-2 [&::-webkit-details-marker]:hidden`}
          >
            {everyReason ? t`Reasons: all` : t`Reasons: ${includedCount} of ${reasonCount}`}
            <span aria-hidden="true" className="text-pearl-500">
              ▾
            </span>
          </summary>
          <fieldset
            disabled={busy}
            className="absolute end-0 start-0 z-20 mt-1 rounded-md border border-noir-600 bg-noir-900 p-2 shadow-lg sm:end-auto sm:w-80 sm:max-w-[calc(100vw-2rem)]"
          >
            <legend className="sr-only">{t`Reasons to show`}</legend>
            {reasons.map((value) => (
              <label
                key={value}
                className="flex min-h-[44px] items-center gap-2 rounded px-2 text-sm text-pearl-200 hover:bg-noir-800"
              >
                <input
                  type="checkbox"
                  checked={included.includes(value)}
                  onChange={() => toggle(value)}
                  className="h-4 w-4 accent-crimson-500 focus-visible:ring-2 focus-visible:ring-crimson-400"
                />
                {reasonLabel(value)}
              </label>
            ))}
          </fieldset>
        </details>
        <p className="text-xs text-pearl-500">
          {t`Keys: ← previous, → next; each decision shows its key.`}
        </p>
      </div>
      <p aria-live="polite" className="sr-only">
        {announcement}
      </p>
      {included.length === 0 ? (
        <p role="status" className="mt-6 text-sm text-pearl-400">
          {t`Choose at least one reason to show.`}
        </p>
      ) : (
        proposals.isPending && (
          <p role="status" className="mt-6 text-sm text-pearl-400">
            {t`Loading possible same performers…`}
          </p>
        )
      )}
      {proposals.isError ? (
        <div className="mt-6 flex flex-wrap items-center gap-3">
          <p role="alert" className="text-sm text-crimson-300">
            {t`The list could not be loaded.`}
          </p>
          <button
            type="button"
            className={control}
            disabled={proposals.isFetching}
            onClick={() =>
              void (proposals.isFetchNextPageError
                ? proposals.fetchNextPage()
                : proposals.refetch())
            }
          >
            {t`Retry`}
          </button>
        </div>
      ) : null}
      {proposals.isSuccess && ordered.length === 0 ? (
        <p className="mt-6 text-sm text-pearl-400">{t`Nothing to review.`}</p>
      ) : null}
      {current ? (
        <div className="mt-5 grid gap-6 lg:grid-cols-[minmax(0,1fr)_18rem]">
          <article aria-labelledby="performer-review-heading" className="min-w-0">
            <div className="flex flex-wrap items-center justify-between gap-3 border-b border-noir-700 pb-3">
              <h2
                id="performer-review-heading"
                ref={headingRef}
                tabIndex={-1}
                className="min-w-0 break-words text-xl font-semibold text-pearl-50 focus:outline-none"
              >
                <span className="me-3 text-base font-normal text-pearl-400">
                  {t`${position} of ${total}`}
                </span>
                {itemTitle(current)}
              </h2>
              <div className="flex gap-2">
                <button
                  type="button"
                  className={control}
                  aria-keyshortcuts="ArrowLeft"
                  disabled={busy || index === 0}
                  onClick={showPrevious}
                >
                  <span aria-hidden="true">← </span>
                  {t`Previous`}
                </button>
                <button
                  type="button"
                  className={control}
                  aria-keyshortcuts="ArrowRight"
                  disabled={busy || index >= ordered.length - 1}
                  onClick={showNext}
                >
                  {t`Next`}
                  <span aria-hidden="true"> →</span>
                </button>
              </div>
            </div>
            <div className="mt-4">
              <ReviewItem
                key={current.id}
                libraryId={libraryId}
                proposal={current}
                status={status}
                busy={busy}
                onLater={() => {
                  const next = ordered[index + 1];
                  setLater((ids) => [...ids.filter((id) => id !== current.id), current.id]);
                  // The item goes to the end, so the next one takes its place.
                  if (next) show(next, t`Left for later.`, position);
                }}
                onHide={() => {
                  // The item leaves the queue: the one after it (or before, at the end) is shown in
                  // its place, counted without it.
                  const next = ordered[index + 1] ?? ordered[index - 1];
                  setHidden((ids) => [...ids, current.id]);
                  if (next) {
                    show(
                      next,
                      t`Hidden for now.`,
                      next === ordered[index + 1] ? position : index,
                      total - 1
                    );
                  } else {
                    setAnnouncement(t`Hidden for now.`);
                  }
                }}
                onDeciding={(id, pending) =>
                  setDeciding((saving) => (pending ? id : saving === id ? null : saving))
                }
                onDecided={decided}
              />
            </div>
          </article>
          <nav aria-label={t`Review queue`} className="min-w-0 lg:sticky lg:top-4 lg:self-start">
            <h3 className="text-sm font-semibold text-pearl-200">{t`In the queue`}</h3>
            {count > 0 && (
              <button
                className={`${control} mt-2 w-full`}
                type="button"
                disabled={busy}
                onClick={() => void markSelected()}
              >{t`Mark selected as seen (${count})`}</button>
            )}
            {batchError && (
              <p
                role="alert"
                className="text-sm text-crimson-300"
              >{t`Stopped before all reviews were saved. Check the remaining selections.`}</p>
            )}
            <ol
              ref={listRef}
              className="mt-2 max-h-[60vh] space-y-1 overflow-y-auto pe-1 lg:max-h-[calc(100vh-8rem)]"
            >
              {ordered.map((item, itemIndex) => (
                <li key={item.id} className="flex items-center">
                  {eligible(item) && (
                    <label className="flex min-h-11 min-w-11 items-center justify-center">
                      <input
                        type="checkbox"
                        aria-label={t`Select ${itemTitle(item)} to mark as seen`}
                        disabled={busy}
                        checked={selected.get(item.id) === item.staysFingerprint}
                        onChange={(event) => {
                          const next = new Map(selected);
                          if (event.target.checked) next.set(item.id, item.staysFingerprint!);
                          else next.delete(item.id);
                          select(next);
                        }}
                      />
                    </label>
                  )}
                  <button
                    type="button"
                    aria-current={item.id === current.id ? 'true' : undefined}
                    disabled={busy}
                    onClick={() => show(item)}
                    className={`flex min-h-[44px] w-full min-w-0 flex-col justify-center rounded-md px-3 py-1 text-start text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 ${
                      item.id === current.id
                        ? 'bg-noir-800 text-pearl-50'
                        : 'text-pearl-300 hover:bg-noir-800'
                    }`}
                  >
                    <span className="w-full truncate">
                      <span className="me-2 text-xs text-pearl-500">{itemIndex + 1}</span>
                      {itemTitle(item)}
                    </span>
                    <span className="w-full truncate text-xs text-pearl-500">
                      {later.includes(item.id) ? t`Later` : reviewReason(item)}
                    </span>
                  </button>
                </li>
              ))}
            </ol>
            {proposals.hasNextPage ? (
              <button
                type="button"
                className={`${control} mt-2 w-full`}
                disabled={proposals.isFetchingNextPage}
                onClick={() => void proposals.fetchNextPage()}
              >
                {proposals.isFetchingNextPage ? t`Loading…` : t`Show more`}
              </button>
            ) : null}
          </nav>
        </div>
      ) : null}
    </div>
  );
};

export default PerformerReviewQueue;
