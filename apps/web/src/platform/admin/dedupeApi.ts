import {
  discoverDedupeCandidates as sdkDiscoverDedupeCandidates,
  listDedupeCandidates as sdkListDedupeCandidates,
  listDedupeDecisionEvents as sdkListDedupeDecisionEvents,
  reviewDedupeCandidate as sdkReviewDedupeCandidate,
  type DedupeCandidateList,
  type DedupeDecisionEvent,
  type DedupeDiscoveryResult,
  type DedupeReviewRequest,
  type DedupeReviewResult,
  type DedupeReviewStatus,
} from '../velvet/generated';
import { callVelvetSdk, compatibleVelvetSignal } from '../velvet/sdkTransport';

export type {
  DedupeCandidate,
  DedupeCandidateList as DedupeCandidatePage,
  DedupeDecision,
  DedupeDecisionEvent,
  DedupeDiscoveryResult,
  DedupeEvidence,
  DedupeRelationship,
  DedupeReviewRequest,
  DedupeReviewStatus,
} from '../velvet/generated';

export const discoverDedupeCandidates = async (
  libraryId: string,
  films = false
): Promise<DedupeDiscoveryResult> =>
  callVelvetSdk(() =>
    sdkDiscoverDedupeCandidates({
      path: { libraryId },
      ...(films ? { query: { contentType: 'film' as const } } : {}),
      throwOnError: true,
    })
  );

export const listDedupeCandidates = async (
  libraryId: string,
  status: DedupeReviewStatus,
  cursor: string | null,
  signal?: AbortSignal
): Promise<DedupeCandidateList> =>
  callVelvetSdk(() =>
    sdkListDedupeCandidates({
      path: { libraryId },
      query: { status, limit: 20, ...(cursor ? { cursor } : {}) },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const reviewDedupeCandidate = async (
  libraryId: string,
  candidateId: string,
  input: DedupeReviewRequest
): Promise<DedupeReviewResult> =>
  callVelvetSdk(() =>
    sdkReviewDedupeCandidate({
      path: { libraryId, candidateId },
      body: input,
      throwOnError: true,
    })
  );

export const listDedupeDecisionEvents = async (
  libraryId: string,
  candidateId: string,
  signal?: AbortSignal
): Promise<DedupeDecisionEvent[]> =>
  (
    await callVelvetSdk(() =>
      sdkListDedupeDecisionEvents({
        path: { libraryId, candidateId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;
