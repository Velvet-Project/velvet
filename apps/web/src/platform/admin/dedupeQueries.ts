import { infiniteQueryOptions, queryOptions, type QueryClient } from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import { defineAdminMutation } from './adminMutation';
import {
  discoverDedupeCandidates,
  listDedupeCandidates,
  listDedupeDecisionEvents,
  reviewDedupeCandidate,
  type DedupeReviewRequest,
  type DedupeReviewStatus,
} from './dedupeApi';

export const dedupeCandidatesQuery = (libraryId: string, status: DedupeReviewStatus) =>
  infiniteQueryOptions({
    queryKey: queryKeys.dedupeCandidates(libraryId, status),
    queryFn: ({ signal, pageParam }) => listDedupeCandidates(libraryId, status, pageParam, signal),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.nextCursor,
    enabled: Boolean(libraryId),
  });

export const dedupeDecisionsQuery = (libraryId: string, candidateId: string) =>
  queryOptions({
    queryKey: queryKeys.dedupeDecisions(libraryId, candidateId),
    queryFn: ({ signal }) => listDedupeDecisionEvents(libraryId, candidateId, signal),
    enabled: Boolean(libraryId && candidateId),
  });

const refreshDedupeReview = (client: QueryClient): Promise<unknown> =>
  Promise.all([
    client.invalidateQueries({ queryKey: queryKeys.dedupeCandidatesRoot() }),
    client.invalidateQueries({ queryKey: queryKeys.dedupeDecisionsRoot() }),
  ]);

export const discoverDedupeCandidatesMutation = defineAdminMutation({
  mutationFn: (scope: string | { libraryId: string; films: true }) =>
    typeof scope === 'string'
      ? discoverDedupeCandidates(scope)
      : discoverDedupeCandidates(scope.libraryId, true),
  onSuccess: (client) => {
    void client.invalidateQueries({ queryKey: queryKeys.dedupeCandidatesRoot() });
  },
});

export const reviewDedupeCandidateMutation = defineAdminMutation({
  mutationFn: ({
    libraryId,
    candidateId,
    input,
  }: {
    libraryId: string;
    candidateId: string;
    input: DedupeReviewRequest;
  }) => reviewDedupeCandidate(libraryId, candidateId, input),
  // The review queue moves on only after the refreshed candidates arrive.
  onSuccess: (client) => refreshDedupeReview(client),
  // A conflict means someone else reviewed it; show the current state.
  onError: (client) => {
    void refreshDedupeReview(client);
  },
});
