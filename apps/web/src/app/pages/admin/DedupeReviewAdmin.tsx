import React, { useEffect, useMemo, useState } from 'react';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { MagnifyingGlassIcon } from '@heroicons/react/24/outline';

import AdminErrorNotice from './AdminErrorNotice';

import type {
  DedupeCandidate,
  DedupeDecision,
  DedupeRelationship,
  DedupeReviewRequest,
  DedupeReviewStatus,
} from '../../../platform/admin/dedupeApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  dedupeCandidatesQuery,
  dedupeDecisionsQuery,
  discoverDedupeCandidatesMutation,
  reviewDedupeCandidateMutation,
} from '../../../platform/admin/dedupeQueries';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

const LABELS: Record<DedupeRelationship, string> = {
  exact_bytes: 'Exact bytes',
  likely_remux: 'Likely remux',
  alternate_encode: 'Alternate encode',
  logical_scene: 'Same logical scene',
  edition: 'Separate edition',
  partial_overlap: 'Partial overlap',
  unrelated: 'Unrelated',
};

const STATUS_LABELS: Record<DedupeReviewStatus, string> = {
  pending: 'Pending',
  accepted: 'Accepted',
  rejected: 'Rejected',
  keep_separate: 'Keep separate',
  deferred: 'Deferred',
  classified: 'Classified',
};

const DedupeReviewAdmin: React.FC = () => {
  const [libraryId, setLibraryId] = useState('');
  const [status, setStatus] = useState<DedupeReviewStatus>('pending');
  const [selectedId, setSelectedId] = useState('');
  const [classification, setClassification] = useState<DedupeRelationship>('alternate_encode');
  const [reason, setReason] = useState('');

  const libraries = useQuery(librariesQueryOptions());
  useEffect(() => {
    if (!libraryId && libraries.data?.[0]) setLibraryId(libraries.data[0].id);
  }, [libraries.data, libraryId]);

  const candidates = useInfiniteQuery(dedupeCandidatesQuery(libraryId, status));
  const allCandidates = useMemo(
    () => candidates.data?.pages.flatMap((page) => page.items) ?? [],
    [candidates.data?.pages]
  );
  const selected = allCandidates.find((candidate) => candidate.id === selectedId) ?? null;
  useEffect(() => {
    if (!selectedId && allCandidates[0]) setSelectedId(allCandidates[0].id);
  }, [allCandidates, selectedId]);
  useEffect(() => {
    if (selected) setClassification(selected.suggestedRelationship);
  }, [selected]);

  const decisions = useQuery(dedupeDecisionsQuery(libraryId, selectedId));
  const discover = useAdminMutation(discoverDedupeCandidatesMutation);
  const review = useAdminMutation(reviewDedupeCandidateMutation, {
    onSuccess: () => {
      setReason('');
      setSelectedId('');
    },
  });
  const reviewInput = (
    decision: DedupeDecision,
    candidate: DedupeCandidate
  ): DedupeReviewRequest => ({
    decision,
    ...(decision === 'accept' || decision === 'classify' || decision === 'keep_separate'
      ? { classification }
      : {}),
    evidenceRevision: candidate.evidenceRevision,
    expectedReviewedRevision: candidate.reviewedRevision,
    reason: reason.trim(),
  });

  const error =
    libraries.error || candidates.error || decisions.error || discover.error || review.error;

  return (
    <section id="dedupe-review" className="mt-10 border-t border-noir-700 pt-8">
      <div className="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
        <div>
          <h2 className="text-lg font-semibold text-pearl-50">Duplicate review</h2>
          <p className="mt-1 max-w-3xl text-sm text-pearl-500">
            Compare retained evidence and classify relationships. Reviews change catalog metadata
            only; no file is moved or deleted here.
          </p>
        </div>
        <button
          type="button"
          onClick={() => discover.mutate({ libraryId, films: true })}
          disabled={!libraryId || discover.isPending}
          className="min-h-11 shrink-0 rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
        >
          Compare films
        </button>
        <button
          type="button"
          onClick={() => discover.mutate(libraryId)}
          disabled={!libraryId || discover.isPending}
          className="inline-flex min-h-[44px] items-center justify-center gap-2 rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
        >
          <MagnifyingGlassIcon className="h-4 w-4" />
          {discover.isPending ? 'Comparing…' : 'Find candidates'}
        </button>
      </div>

      <div className="mt-5 grid gap-3 sm:grid-cols-2">
        <label className="text-xs font-medium text-pearl-400">
          Library
          <select
            value={libraryId}
            onChange={(event) => {
              setLibraryId(event.target.value);
              setSelectedId('');
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          >
            {(libraries.data ?? []).map((library) => (
              <option key={library.id} value={library.id}>
                {library.name}
              </option>
            ))}
          </select>
        </label>
        <label className="text-xs font-medium text-pearl-400">
          Review state
          <select
            value={status}
            onChange={(event) => {
              setStatus(event.target.value as DedupeReviewStatus);
              setSelectedId('');
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          >
            {(Object.keys(STATUS_LABELS) as DedupeReviewStatus[]).map((value) => (
              <option key={value} value={value}>
                {STATUS_LABELS[value]}
              </option>
            ))}
          </select>
        </label>
      </div>

      {discover.data && (
        <p role="status" className="mt-4 text-sm text-pearl-400">
          Compared {discover.data.sceneCount}{' '}
          {typeof discover.variables === 'object' ? 'films' : 'scenes'} · retained{' '}
          {discover.data.candidateCount} candidates and {discover.data.evidenceCount} evidence
          observations.
          {discover.data.truncated ? ' The bounded comparison limit was reached.' : ''}
        </p>
      )}
      {error && (
        <div className="mt-4">
          <AdminErrorNotice
            summary="Duplicate candidates could not be loaded. Try again."
            detail={error.message}
          />
        </div>
      )}

      <div className="mt-6 grid gap-6 xl:grid-cols-[minmax(280px,0.8fr)_minmax(360px,1.2fr)]">
        <div className="rounded-lg border border-noir-700 bg-noir-900">
          {candidates.isPending ? (
            <p role="status" className="p-4 text-sm text-pearl-500">
              Loading candidates…
            </p>
          ) : allCandidates.length ? (
            <>
              <ul className="divide-y divide-noir-700">
                {allCandidates.map((candidate) => (
                  <li key={candidate.id}>
                    <button
                      type="button"
                      onClick={() => setSelectedId(candidate.id)}
                      className={`min-h-[64px] w-full px-4 py-3 text-start ${selectedId === candidate.id ? 'bg-noir-800' : 'hover:bg-noir-850'}`}
                    >
                      <span className="block text-sm font-medium text-pearl-100">
                        {LABELS[candidate.suggestedRelationship]} ·{' '}
                        {Math.round(candidate.score * 100)}%
                      </span>
                      <span className="mt-1 block truncate text-xs text-pearl-500">
                        {candidate.leftSceneId} ↔ {candidate.rightSceneId}
                      </span>
                    </button>
                  </li>
                ))}
              </ul>
              {candidates.hasNextPage && (
                <button
                  type="button"
                  onClick={() => void candidates.fetchNextPage()}
                  disabled={candidates.isFetchingNextPage}
                  className="min-h-[44px] w-full border-t border-noir-700 px-4 text-sm text-pearl-300 hover:bg-noir-850 disabled:opacity-50"
                >
                  {candidates.isFetchingNextPage ? 'Loading…' : 'Load more'}
                </button>
              )}
            </>
          ) : (
            <p className="p-4 text-sm text-pearl-500">No candidates in this review state.</p>
          )}
        </div>

        {selected ? (
          <div className="rounded-lg border border-noir-700 bg-noir-900 p-4">
            <h3 className="text-sm font-medium text-pearl-100">
              {LABELS[selected.suggestedRelationship]} candidate
            </h3>
            <p className="mt-1 text-xs text-pearl-500">
              Evidence revision {selected.evidenceRevision} · {STATUS_LABELS[selected.reviewStatus]}
            </p>
            <div className="mt-4 space-y-3">
              {selected.evidence.map((item) => (
                <div key={item.id} className="rounded-md border border-noir-700 bg-noir-850 p-3">
                  <div className="flex items-start justify-between gap-3">
                    <span className="text-sm text-pearl-200">{item.kind.replaceAll('_', ' ')}</span>
                    <span className="text-xs tabular-nums text-pearl-400">
                      {Math.round(item.score * 100)}%
                    </span>
                  </div>
                  <p className="mt-1 text-xs text-pearl-500">
                    {item.algorithm} · version {item.algorithmVersion}
                  </p>
                  {item.algorithm === 'velvet-film-cut' && (
                    <p className="mt-2 text-sm text-amber-200">
                      Possible different cuts. Runtime differs by more than 30 seconds. Check both
                      editions before combining.
                    </p>
                  )}
                  <pre className="mt-2 overflow-x-auto whitespace-pre-wrap text-xs text-pearl-400">
                    {JSON.stringify(item.observations, null, 2)}
                  </pre>
                </div>
              ))}
            </div>
            <div className="mt-5 border-t border-noir-700 pt-4">
              <label className="text-xs font-medium text-pearl-400">
                Classification
                <select
                  value={classification}
                  onChange={(event) => setClassification(event.target.value as DedupeRelationship)}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                >
                  {(Object.keys(LABELS) as DedupeRelationship[]).map((value) => (
                    <option key={value} value={value}>
                      {LABELS[value]}
                    </option>
                  ))}
                </select>
              </label>
              <label className="mt-3 block text-xs font-medium text-pearl-400">
                Review note
                <textarea
                  value={reason}
                  onChange={(event) => setReason(event.target.value)}
                  maxLength={500}
                  rows={2}
                  className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 px-3 py-2 text-sm text-pearl-100"
                />
              </label>
              <div className="mt-3 flex flex-wrap gap-2">
                {(
                  [
                    ['accept', 'Accept relationship'],
                    ['classify', 'Save classification'],
                    ['keep_separate', 'Keep separate'],
                    ['reject', 'Reject match'],
                    ['defer', 'Defer'],
                  ] as const
                ).map(([decision, label]) => (
                  <button
                    key={decision}
                    type="button"
                    onClick={() =>
                      review.mutate({
                        libraryId,
                        candidateId: selected.id,
                        input: reviewInput(decision, selected),
                      })
                    }
                    disabled={review.isPending}
                    className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>
            {decisions.data?.length ? (
              <div className="mt-5 border-t border-noir-700 pt-4">
                <h4 className="text-xs font-medium text-pearl-400">Decision history</h4>
                <ul className="mt-2 space-y-2 text-xs text-pearl-500">
                  {decisions.data.map((decision) => (
                    <li key={decision.id}>
                      {decision.decision.replaceAll('_', ' ')} at revision{' '}
                      {decision.evidenceRevision}
                      {decision.reason ? ` · ${decision.reason}` : ''}
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}
          </div>
        ) : (
          <div className="rounded-lg border border-noir-700 bg-noir-900 p-4 text-sm text-pearl-500">
            Select a candidate to inspect its evidence and decision history.
          </div>
        )}
      </div>
    </section>
  );
};

export default DedupeReviewAdmin;
