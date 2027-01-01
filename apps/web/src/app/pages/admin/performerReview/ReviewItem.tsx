import InternalLink from '../../../../platform/router/InternalLink';
import React, { useEffect, useMemo, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { plural, t } from '@lingui/core/macro';

import {
  decidePerformerProposal,
  markPerformerProposalSeen,
  type PerformerProposal,
  type PerformerProposalDecision,
  type PerformerProposalShown,
  type PerformerProposalStatus,
} from '../../../../platform/admin/performerProposalsApi';
import { useAccountKey } from '../../../../platform/query/accountQueries';
import { titleRoute } from '../../../../platform/router/titleRoute';
import { sceneSummaryOptions } from '../../../../modules/user-data/useHistorySceneSummaries';
import { queryKeys } from '../../../../platform/query/keys';
import { VelvetSdkError } from '../../../../platform/velvet/sdkTransport';
import {
  differingFields,
  isStashDBNamespace,
  providerOf,
  reviewColumns,
  reviewFields,
  sharedFields,
  shortId,
  type ReviewColumn,
  type ReviewField,
  type ReviewProviderId,
} from './reviewColumns';
import {
  blockingField,
  evidenceLabel,
  fieldLabel,
  linkLabel,
  profileEvidenceText,
  providerLabel,
  reviewReason,
  repeatsReason,
} from './reviewLabels';
import { isShortcutSuppressed } from './reviewKeys';
import { copyText } from '../../../../utils/copyText';

const control =
  'min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';
const decisionButton =
  'inline-flex min-h-[52px] items-center gap-3 rounded-md border px-5 text-base font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-300 disabled:cursor-not-allowed disabled:opacity-50 motion-reduce:transition-none';
const kbd =
  'rounded border border-current/40 px-1.5 py-0.5 font-mono text-xs font-normal opacity-80';

interface ReviewAction {
  key: string;
  label: string;
  primary?: boolean;
  /** Quieter than a decision: an outlined button that changes nothing on the server. */
  quiet?: boolean;
  disabled?: boolean;
  run: () => void;
}

function CopyIdButton({ id }: { id: ReviewProviderId }) {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);
  const provider = providerLabel(id.namespace);
  const externalId = id.externalId;
  return (
    <button
      type="button"
      className="inline-flex min-h-[44px] min-w-[44px] items-center justify-center rounded px-2 text-xs text-pearl-400 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      aria-label={t`Copy the ${provider} ID ${externalId}`}
      onClick={() => {
        // When the browser refuses, the ID stays visible in its link.
        void copyText(id.externalId)
          .then(() => setCopied(true))
          .catch(() => undefined);
      }}
    >
      {copied ? t`Copied` : t`Copy`}
    </button>
  );
}

function ProviderIdLine({ id }: { id: ReviewProviderId }) {
  const provider = providerLabel(id.namespace);
  const short = shortId(id.externalId);
  return (
    <li className="flex flex-wrap items-center gap-x-1 font-mono text-xs text-pearl-300">
      <span className="font-sans text-pearl-500">{provider}</span>
      {id.url ? (
        <a
          href={id.url}
          target="_blank"
          rel="noopener noreferrer"
          title={id.externalId}
          aria-label={t`Open ${short} on ${provider}`}
          className="inline-flex min-h-[44px] items-center underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          {short}
        </a>
      ) : (
        <span title={id.externalId}>{short}</span>
      )}
      <CopyIdButton id={id} />
    </li>
  );
}

function ColumnValue({ column, field }: { column: ReviewColumn; field: ReviewField }) {
  const value = column.values[field];
  if (field === 'links') {
    const links = column.values.links;
    return links.length ? (
      <ul className="flex flex-wrap gap-x-3">
        {links.map((link) => (
          <li key={link}>
            <a
              href={link}
              target="_blank"
              rel="noopener noreferrer"
              title={link}
              className="underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >
              {linkLabel(link)}
            </a>
          </li>
        ))}
      </ul>
    ) : (
      <span className="text-pearl-600">—</span>
    );
  }
  if (Array.isArray(value)) {
    return value.length ? <>{value.join(', ')}</> : <span className="text-pearl-600">—</span>;
  }
  return value ? <>{value}</> : <span className="text-pearl-600">—</span>;
}

type EvidenceTitle = NonNullable<PerformerProposal['scenes']>[number] & {
  href: string;
  film: boolean;
};

// Only enrich the bounded set of titles already returned as evidence. A profile's
// total scene count is not evidence that its ID was credited on any particular title.
function useEvidenceTitles(proposal: PerformerProposal, libraryId: string): EvidenceTitle[] {
  const account = useAccountKey();
  const scenes = proposal.scenes ?? [];
  const ids = scenes.map((scene) => scene.id).sort();
  const summaries = useQuery({
    ...sceneSummaryOptions(account, ids),
    gcTime: 0,
  });
  return scenes.map((scene) => {
    const current = summaries.data?.find(
      (item) => item.requestedId === scene.id && item.scene.libraryId === libraryId
    )?.scene;
    // The detail route also canonicalizes legacy links if a summary is unavailable.
    const path = titleRoute(current?.contentType).replace(
      '$id',
      encodeURIComponent(current?.id ?? scene.id)
    );
    return {
      ...scene,
      title: current?.title || scene.title || t`Untitled`,
      film: current?.contentType === 'film',
      href: `${path}?library=${encodeURIComponent(libraryId)}`,
    };
  });
}

function ColumnCard({
  column,
  titles,
  libraryId,
  differing,
  others,
}: {
  column: ReviewColumn;
  titles: EvidenceTitle[];
  libraryId: string;
  differing: Set<ReviewField>;
  others: ReviewColumn[];
}) {
  const person = column.providerId;
  const credited = person
    ? titles.filter((title) =>
        title.credits.some(
          (credit) =>
            providerOf(credit.namespace) === providerOf(person.namespace) &&
            credit.externalId === person.externalId
        )
      )
    : [];
  const recordName = column.performer.name;
  const performerHref = `/performer/${encodeURIComponent(column.performer.id)}?library=${encodeURIComponent(libraryId)}`;
  const provider = providerLabel(column.providerId?.namespace ?? '');
  const heading =
    column.kind === 'record'
      ? t`Velvet record`
      : column.kind === 'person'
        ? t`${provider} person`
        : t`${provider} ID proposed to move`;
  return (
    <section
      aria-label={`${heading}: ${column.name}`}
      className={`min-w-0 rounded-lg border bg-noir-900 p-3 ${
        column.kind === 'moving' ? 'border-amber-700/60' : 'border-noir-700'
      }`}
    >
      <p className="text-xs font-medium uppercase tracking-wide text-pearl-500">{heading}</p>
      <div className="mt-2 flex gap-3">
        {column.artworkUrl ? (
          <img
            src={column.artworkUrl}
            alt=""
            loading="lazy"
            className="h-28 w-20 shrink-0 rounded bg-noir-800 object-cover"
          />
        ) : (
          <span
            aria-hidden="true"
            className="flex h-28 w-20 shrink-0 items-center justify-center rounded bg-noir-800 text-xl text-pearl-500"
          >
            {column.name.slice(0, 1).toUpperCase()}
          </span>
        )}
        <div className="min-w-0">
          <InternalLink
            href={performerHref}
            className="break-words text-base font-semibold text-pearl-50 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            {column.name}
          </InternalLink>
          {column.values.disambiguation ? (
            <p className="break-words text-sm text-pearl-400">({column.values.disambiguation})</p>
          ) : null}
          {column.kind !== 'record' ? (
            <p className="mt-1 text-xs text-pearl-500">{t`On record ${recordName}`}</p>
          ) : null}
          <ul className="mt-1">
            {column.providerIds.map((id) => (
              <ProviderIdLine key={`${id.namespace}:${id.externalId}`} id={id} />
            ))}
          </ul>
          {column.retiredIds > 0 ? (
            <p className="text-xs text-pearl-500">
              {plural(column.retiredIds, {
                one: 'Also: # retired ID, merged upstream',
                other: 'Also: # retired IDs, merged upstream',
              })}
            </p>
          ) : null}
        </div>
      </div>
      {credited.length > 0 && (
        <ul className="mt-2 max-h-32 overflow-y-auto rounded-md bg-noir-850 px-2">
          {credited.map((title) => (
            <li key={title.id}>
              <InternalLink
                href={title.href}
                className="flex min-h-11 items-center break-words text-sm font-medium text-crimson-300 underline underline-offset-4 focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400"
              >
                {title.title}
              </InternalLink>
            </li>
          ))}
        </ul>
      )}
      <dl className="mt-3 divide-y divide-noir-800 text-sm">
        {reviewFields
          .filter((field) => field !== 'disambiguation')
          .map((field) => {
            const differs = differing.has(field) && column.values[field].length > 0;
            return (
              <div
                key={field}
                className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2 py-1.5"
                data-field={field}
              >
                <dt className="text-pearl-500">
                  {fieldLabel(field)}
                  {differs ? (
                    <span className="ms-1 text-xs font-medium text-amber-300">{t`differs`}</span>
                  ) : null}
                </dt>
                <dd className="min-w-0 break-words text-pearl-200">
                  {differs ? (
                    <mark className="rounded bg-amber-950/50 px-1 text-amber-100">
                      <ColumnValue column={column} field={field} />
                    </mark>
                  ) : (
                    <ColumnValue column={column} field={field} />
                  )}
                </dd>
              </div>
            );
          })}
      </dl>
      {column.kind === 'moving' ? (
        <ul className="mt-3 space-y-1 border-t border-noir-800 pt-2 text-xs text-pearl-300">
          {others
            .filter((other) => other.kind === 'record')
            .map((other) => {
              const shared = sharedFields(column, other).map(fieldLabel);
              const name = other.name;
              const fields = shared.join(', ');
              return (
                <li key={other.key}>
                  {shared.length
                    ? t`Same as ${name}: ${fields}`
                    : t`Nothing in common with ${name}`}
                </li>
              );
            })}
        </ul>
      ) : null}
    </section>
  );
}

function EvidenceScenes({
  proposal,
  scenes,
}: {
  proposal: PerformerProposal;
  scenes: EvidenceTitle[];
}) {
  if (scenes.length === 0) return null;
  const nameOf = (performerId?: string) =>
    proposal.performers.find((performer) => performer.id === performerId)?.name;
  return (
    <section aria-labelledby={`evidence-${proposal.id}`} className="mt-5">
      <h3 id={`evidence-${proposal.id}`} className="text-sm font-semibold text-pearl-100">
        {t`Title credits`}
      </h3>
      <ul className="mt-2 max-h-64 overflow-y-auto divide-y divide-noir-800 rounded-lg border border-noir-700">
        {scenes.map((scene) => {
          const stashPeople = new Set(
            scene.credits
              .filter(
                (credit) =>
                  isStashDBNamespace(credit.provider) || isStashDBNamespace(credit.namespace)
              )
              .map((credit) => credit.externalId)
          );
          const contested = stashPeople.size > 1;
          return (
            <li key={scene.id} className="px-3 py-2 text-sm">
              <div className="flex flex-wrap items-baseline gap-x-2">
                <InternalLink
                  href={scene.href}
                  className="font-medium text-crimson-300 underline underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                >
                  {scene.title}
                </InternalLink>
                {scene.film && <span className="text-xs text-pearl-400">{t`Film`}</span>}
                {scene.studio ? <span className="text-pearl-500">{scene.studio}</span> : null}
                {contested ? (
                  <span className="text-xs font-medium text-amber-300">
                    {t`Credits two StashDB people`}
                  </span>
                ) : null}
              </div>
              {scene.credits.length ? (
                <ul className="mt-1 space-y-0.5 text-xs text-pearl-400">
                  {scene.credits.map((credit) => {
                    const provider = providerLabel(credit.provider);
                    const person = `${credit.name || providerLabel(credit.namespace)} (${shortId(credit.externalId)})`;
                    const record = nameOf(credit.performerId);
                    return (
                      <li key={`${credit.provider}:${credit.namespace}:${credit.externalId}`}>
                        {record
                          ? t`${provider} credits ${person}, held by ${record}`
                          : t`${provider} credits ${person}`}
                      </li>
                    );
                  })}
                </ul>
              ) : (
                <p className="mt-1 text-xs text-pearl-500">{t`No provider credits a compared ID here.`}</p>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/**
 * One review item, full width: its candidates side by side as columns, what differs
 * marked in text and color, the scenes it is about, and the decisions the server takes for its
 * kind, each with a shortcut. A decision being saved calls onDeciding, and a saved one onDecided
 * with the item's ID, so the queue moves on from that item only; while busy (any decision of the
 * queue is being saved) no decision can be made.
 *
 * A stays card (a provider ID move card whose every ID stays, so nothing is decided on it) offers
 * Seen and Hide for now instead: Seen records it on the server, which keeps it out of
 * the queue until its evidence changes; Hide for now (onHide) records nothing and hides it from
 * this queue until it loads again.
 */
const ReviewItem: React.FC<{
  libraryId: string;
  proposal: PerformerProposal;
  status: PerformerProposalStatus;
  busy?: boolean;
  onLater: () => void;
  onHide?: () => void;
  onDeciding: (id: string, pending: boolean) => void;
  onDecided: (id: string) => void;
}> = ({ libraryId, proposal, status, busy = false, onLater, onHide, onDeciding, onDecided }) => {
  const titles = useEvidenceTitles(proposal, libraryId);
  const columns = useMemo(() => reviewColumns(proposal), [proposal]);
  const differing = useMemo(() => differingFields(columns), [columns]);
  const rehome = proposal.reason === 'provider_id_rehome';
  const moves = (proposal.providerIdMoves ?? []).map((move) => {
    const source = proposal.performers.find((performer) => performer.id === move.sourceId)?.name;
    const destination = proposal.performers.find(
      (performer) => performer.id === move.destinationId
    )?.name;
    return { ...move, direction: source && destination ? t`${source} → ${destination}` : '' };
  });
  // Each provider ID is decided on its own: one whose own profile keeps it where it
  // is is never moved, so Move ID moves only the others and is offered only while there are
  // others; not-same would hold the two records apart after the provider merges its duplicate,
  // so it is not offered while any ID stays. The server refuses both the same way.
  const staying = moves.filter((move) => move.profileVerdict === 'stays');
  const movable = moves.filter((move) => move.profileVerdict !== 'stays');
  const holdsStashDB = (id: string) =>
    proposal.performers
      .find((performer) => performer.id === id)
      ?.providerIds.some((providerId) => isStashDBNamespace(providerId.namespace)) ?? false;
  const ambiguous = proposal.contradictions.includes('ambiguous_stashdb_performer');
  const reviewSceneCredits = t`Review the credits on each scene and re-home or split them.`;
  const queryClient = useQueryClient();
  const decide = useMutation({
    mutationFn: (
      choice:
        | PerformerProposalDecision
        | { decision: PerformerProposalDecision; shown: PerformerProposalShown }
    ) =>
      typeof choice === 'string'
        ? decidePerformerProposal(libraryId, proposal.id, choice)
        : decidePerformerProposal(libraryId, proposal.id, choice.decision, choice.shown),
    onMutate: () => onDeciding(proposal.id, true),
    onSuccess: () => onDecided(proposal.id),
    // A refused or out-of-date decision changed or closed the item on the server too: refetch the
    // list either way, so a closed item leaves and an updated one shows.
    onSettled: () => {
      onDeciding(proposal.id, false);
      return queryClient.invalidateQueries({
        queryKey: queryKeys.performerProposalsRoot(libraryId),
      });
    },
  });
  // The server sends a fingerprint only on a pending card whose every ID stays.
  const staysFingerprint = status === 'pending' && rehome ? proposal.staysFingerprint : undefined;
  const seen = useMutation({
    mutationFn: (fingerprint: string) =>
      markPerformerProposalSeen(libraryId, proposal.id, fingerprint),
    onMutate: () => onDeciding(proposal.id, true),
    onSuccess: () => onDecided(proposal.id),
    onSettled: () => {
      onDeciding(proposal.id, false);
      return queryClient.invalidateQueries({
        queryKey: queryKeys.performerProposalsRoot(libraryId),
      });
    },
  });
  const saving = busy || decide.isPending || seen.isPending;
  let conflictMessage = decide.isError ? t`The decision could not be saved.` : '';
  if (seen.isError) {
    conflictMessage =
      seen.error instanceof VelvetSdkError && seen.error.code === 'metadata_match_stale'
        ? t`This card changed since it was shown. Review it again.`
        : t`It could not be marked seen.`;
  }
  if (decide.error instanceof VelvetSdkError) {
    if (decide.error.code === 'performer_stashdb_identity_conflict') {
      conflictMessage = t`StashDB lists these as different performers. Merge them on StashDB first; Velvet follows StashDB.`;
    }
    if (decide.error.code === 'metadata_match_stale') {
      conflictMessage = t`The provider ID or its evidence changed. A new check was queued; review the updated proposal when it appears.`;
    }
    if (decide.error.code === 'ambiguous_stashdb_performer') {
      conflictMessage = reviewSceneCredits;
    }
    if (decide.error.code === 'performer_provider_id_stays') {
      const moved = decide.error.details?.movedProviderIds;
      conflictMessage =
        Array.isArray(moved) && moved.length > 0
          ? t`The other provider IDs were moved. An ID whose own profile matches its current record stays where it is.`
          : t`Nothing was changed: a provider ID whose own profile matches its current record stays where it is.`;
    }
  }

  const moveId = () => {
    const question =
      staying.length > 0
        ? t`Move the listed provider IDs that do not stay with their current record, and update their scene credits?`
        : t`Move the listed provider IDs and update their scene credits?`;
    if (!window.confirm(question)) return;
    // Name the destination and IDs this item shows: the server refuses the move as out of date
    // when a re-check has changed the item since this page was fetched.
    const providerIds: PerformerProposalShown['providerIds'] = [];
    for (const { namespace, externalId } of moves) {
      if (!providerIds.some((id) => id.namespace === namespace && id.externalId === externalId)) {
        providerIds.push({ namespace, externalId });
      }
    }
    decide.mutate({
      decision: 'move_id',
      shown: { destinationId: moves[0].destinationId, providerIds },
    });
  };

  const actions: ReviewAction[] = [];
  if (status === 'keep_separate') {
    // A split is undone with "Join again" on the performer's page, not reopened here.
    if (proposal.kind !== 'split') {
      actions.push({ key: 'o', label: t`Reopen`, run: () => decide.mutate('reopen') });
    }
  } else if (status === 'pending' && proposal.kind !== 'tie') {
    if (rehome && movable.length > 0) {
      actions.push({
        key: 'm',
        label: t`Move ID`,
        primary: true,
        disabled: movable.some((move) => !move.direction),
        run: moveId,
      });
    }
    if (proposal.kind === 'pair' && !rehome) {
      actions.push({
        key: 'j',
        label: t`Merge`,
        primary: true,
        disabled: !proposal.mergeable,
        run: () => decide.mutate('merge'),
      });
    }
    // "Keep provider ID in place" records the two as not the same person, which would hold them
    // apart after the provider joins its duplicate; a card with an ID that stays waits for that.
    if (!(rehome && staying.length > 0)) {
      actions.push({
        key: proposal.kind === 'split' ? 's' : 'r',
        label: rehome
          ? t`Keep provider ID in place`
          : proposal.kind === 'split'
            ? t`Not the same person: split`
            : t`Not the same person`,
        primary: proposal.kind === 'split',
        run: () => decide.mutate('not_same'),
      });
    }
  }
  if (staysFingerprint) {
    actions.push({
      key: 'e',
      label: t`Seen`,
      primary: true,
      run: () => seen.mutate(staysFingerprint),
    });
    if (onHide) actions.push({ key: 'h', label: t`Hide for now`, quiet: true, run: onHide });
  } else if (status === 'pending') {
    actions.push({ key: 'l', label: t`Later`, run: onLater });
  }

  // The item's own shortcuts; the queue handles previous and next.
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (isShortcutSuppressed(event) || event.repeat) return;
      const action = actions.find((candidate) => candidate.key === event.key.toLowerCase());
      if (!action || action.disabled || saving) return;
      event.preventDefault();
      action.run();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  });

  const chips = [
    ...proposal.corroborations.map((code) => ({ code, tone: 'agree' as const })),
    ...proposal.contradictions
      .filter((code) => !repeatsReason(proposal.reason, code))
      .map((code) => ({ code, tone: 'disagree' as const })),
  ];
  const others =
    proposal.kind === 'split'
      ? (proposal.performers[0]?.providerIds ?? []).filter(
          (id) => !id.retiredInto && !isStashDBNamespace(id.namespace)
        )
      : [];

  return (
    <div>
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <span className="font-medium text-pearl-100">{reviewReason(proposal)}</span>
        {chips.map(({ code, tone }) => (
          <span
            key={`${tone}:${code}`}
            className={`rounded px-2 py-0.5 text-xs ${
              tone === 'agree'
                ? 'bg-emerald-950/60 text-emerald-300'
                : 'bg-crimson-950/60 text-crimson-300'
            }`}
          >
            {tone === 'agree' ? '+ ' : '− '}
            {evidenceLabel(code)}
          </span>
        ))}
      </div>
      {proposal.corroborations.includes('stashdb_links_tmdb_person') && (
        <p className="mt-2 text-sm leading-5 text-pearl-300">
          {proposal.contradictions.length > 0 ||
          proposal.reason === 'stashdb_people_differ' ||
          proposal.reason === 'contradicted'
            ? t`StashDB links to the TMDB person, but other evidence conflicts. Check the linked profiles and move only the incorrect ID, or keep the records separate.`
            : t`StashDB links directly to the TMDB person. Compare the credits and birth dates before accepting the match.`}
        </p>
      )}
      {proposal.kind === 'split' ? (
        <p className="mt-2 text-sm text-pearl-400">
          {t`This record holds several StashDB performers the duplicate check could not tell apart. Each is shown by StashDB's own profile.`}
        </p>
      ) : null}
      <EvidenceScenes proposal={proposal} scenes={titles} />
      {columns.length === 0 ? (
        <p className="mt-4 text-sm text-pearl-500">{t`This performer no longer exists.`}</p>
      ) : (
        <div
          className={`mt-4 grid gap-3 sm:grid-cols-2 ${columns.length > 2 ? 'xl:grid-cols-3' : ''}`}
        >
          {columns.map((column) => (
            <ColumnCard
              key={column.key}
              column={column}
              titles={proposal.kind === 'split' ? titles : []}
              libraryId={libraryId}
              differing={differing}
              others={columns.filter((other) => other.key !== column.key)}
            />
          ))}
        </div>
      )}
      {others.length > 0 ? (
        <p className="mt-2 text-sm text-pearl-400">
          {t`Also on this record:`}{' '}
          {others
            .map((id) => `${providerLabel(id.namespace)} ${shortId(id.externalId)}`)
            .join(', ')}
        </p>
      ) : null}
      {moves.length > 0 ? (
        <ul className="mt-3 space-y-1 break-words text-sm text-pearl-300">
          {moves.map(
            ({
              namespace,
              externalId,
              sourceId,
              destinationId,
              direction,
              agreeingScenes,
              contradictingScenes,
              unconfirmedScenes,
              previouslyUndone,
              profileVerdict,
              profileEvidence,
            }) => (
              <li key={`${namespace}:${externalId}:${sourceId}:${destinationId}`}>
                <span className="font-mono">
                  {namespace}: {externalId}
                </span>
                {direction ? <span className="ms-2">{direction}</span> : null}
                <span className="block text-xs">
                  {t`${agreeingScenes} agreeing · ${contradictingScenes} contradicting · ${unconfirmedScenes} unconfirmed`}
                </span>
                {previouslyUndone ? (
                  <span className="block text-xs text-amber-300">
                    {t`This move was undone before. It is only moved again with Move ID.`}
                  </span>
                ) : null}
                {profileVerdict === 'stays' ? (
                  <span className="block text-xs text-amber-300">
                    {t`Its own profile agrees strongly with its current record, and the proposed record shows no strong agreement and no conflict, so it stays where it is.`}
                    {holdsStashDB(sourceId) && holdsStashDB(destinationId)
                      ? ` ${t`StashDB likely lists this person twice. The fix is a merge edit on StashDB.`}`
                      : null}
                  </span>
                ) : null}
                {profileVerdict === 'blocked' ? (
                  <span className="block text-xs text-crimson-300">
                    {profileEvidence?.some(
                      (line) =>
                        line.record === 'destination' && !line.agrees && blockingField(line.field)
                    )
                      ? t`Its own profile conflicts with the proposed record, so it is never moved automatically.`
                      : t`Its own profile conflicts with its current record, so it is never moved automatically.`}
                  </span>
                ) : null}
                {profileEvidence && profileEvidence.length > 0 ? (
                  <ul className="mt-1 space-y-0.5 text-xs">
                    {profileEvidence.map((line) => (
                      <li
                        key={`${line.record}:${line.field}:${line.agrees}:${line.value}:${line.other}`}
                        className={line.agrees ? 'text-emerald-300' : 'text-crimson-300'}
                      >
                        <span aria-hidden="true">{line.agrees ? '+ ' : '− '}</span>
                        {profileEvidenceText(line)}
                      </li>
                    ))}
                  </ul>
                ) : null}
              </li>
            )
          )}
        </ul>
      ) : null}
      {ambiguous ? <p className="mt-3 text-sm text-pearl-400">{reviewSceneCredits}</p> : null}
      {staysFingerprint ? (
        <p className="mt-3 text-sm text-pearl-400">
          {t`Every provider ID here stays where it is, so there is nothing to decide. Seen keeps this card out of the queue until its evidence changes; it moves and merges nothing. Hide for now hides it until the queue loads again.`}
        </p>
      ) : null}
      {/* A split's columns already open each StashDB person. */}
      {proposal.stashdbPeople.length > 0 && proposal.kind !== 'split' ? (
        <p className="mt-4 flex flex-wrap items-center gap-x-3 text-sm text-pearl-400">
          {proposal.stashdbPeople.some((person) => person.url) &&
            (proposal.stashdbPeople.length === 2 &&
            proposal.stashdbPeople.every((person) => person.url)
              ? t`Open both on StashDB:`
              : t`Open on StashDB:`)}
          {proposal.stashdbPeople.map(({ externalId, url }) => {
            if (!url) {
              return (
                <span key={externalId} className="font-mono text-xs">
                  {externalId}
                </span>
              );
            }
            const performer =
              proposal.kind === 'pair'
                ? proposal.performers.find((side) =>
                    side.providerIds.some((id) => id.externalId === externalId && id.url === url)
                  )
                : undefined;
            const name = performer ? `${performer.name} (${externalId})` : externalId;
            return (
              <a
                key={externalId}
                href={url}
                target="_blank"
                rel="noopener noreferrer"
                aria-label={t`Open ${name} on StashDB`}
                className="inline-flex min-h-[44px] items-center font-mono text-xs underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {shortId(externalId)}
              </a>
            );
          })}
        </p>
      ) : null}
      {proposal.kind === 'pair' &&
      !rehome &&
      !ambiguous &&
      !proposal.mergeable &&
      status === 'pending' ? (
        <p className="mt-2 text-sm text-pearl-500">
          {proposal.contradictions.includes('tmdb_people_differ')
            ? t`These records link to different people on TMDB. Remove the incorrect link before merging.`
            : t`StashDB lists these as different performers, so they are not merged here. If they are one person, merge them on StashDB; Velvet follows StashDB.`}
        </p>
      ) : null}
      <div className="mt-5 flex flex-wrap items-center gap-3">
        {actions.map((action) => (
          <button
            key={action.key}
            type="button"
            aria-keyshortcuts={action.key.toUpperCase()}
            disabled={saving || action.disabled}
            onClick={action.run}
            className={`${decisionButton} ${
              action.primary
                ? 'border-crimson-600 bg-crimson-600 text-pearl-50 hover:bg-crimson-500'
                : action.quiet
                  ? 'border-noir-700 bg-transparent text-pearl-300 hover:bg-noir-900'
                  : 'border-noir-600 bg-noir-900 text-pearl-100 hover:bg-noir-800'
            }`}
          >
            {action.label}
            <kbd aria-hidden="true" className={kbd}>
              {action.key.toUpperCase()}
            </kbd>
          </button>
        ))}
        {status === 'pending' && proposal.kind === 'tie' && proposal.sceneId ? (
          <InternalLink
            href={
              titles.find((title) => title.id === proposal.sceneId)?.href ??
              `/scene/${encodeURIComponent(proposal.sceneId)}?library=${encodeURIComponent(libraryId)}`
            }
            className={`${control} inline-flex items-center`}
          >
            {t`Decide on the scene`}
          </InternalLink>
        ) : null}
      </div>
      {conflictMessage ? (
        <p role="alert" className="mt-2 text-sm text-crimson-300">
          {conflictMessage}
        </p>
      ) : null}
    </div>
  );
};

export default ReviewItem;
