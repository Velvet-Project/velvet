import React, { useEffect, useId, useMemo, useRef, useState } from 'react';
import { plural, t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowPathIcon,
  CheckCircleIcon,
  ClipboardDocumentIcon,
  MagnifyingGlassIcon,
  PhotoIcon,
} from '@heroicons/react/24/outline';

import {
  forceSceneFingerprint,
  listMetadataProviderEvents,
  type MetadataMatchCandidate,
  type MetadataProvider,
  type MetadataProviderEvent,
  type SceneMetadataMatchEvidence,
} from '../platform/admin/metadataApi';
import type { ProviderAliasDetail } from '../platform/velvet/generated';
import { wait, waitForMetadataJob } from '../platform/admin/waitForMetadataJob';
import { mergeCatalogEntities } from '../platform/admin/catalogEntitiesApi';
import {
  listPerformerPortraitCandidates,
  type ProviderPortraitCandidate,
} from '../platform/admin/peopleIdentificationApi';
import { getCatalogImage } from '../platform/velvet/imageGallerySdk';
import { VelvetSdkError } from '../platform/velvet/sdkTransport';
import {
  getGeneratedAsset,
  regenerateGeneratedAsset,
  selectCatalogArtwork,
  startThumbnailGeneration,
} from '../platform/velvet/generatedAssetsSdk';
import SmartImage from './SmartImage';
import SceneLinkReviews from './SceneLinkReviews';
import EntityMergeReviews from './EntityMergeReviews';
import ProviderIdDetails from './ProviderIdDetails';
import {
  hasProviderIdDetails,
  isRetiredProviderAlias,
  uniqueProviderAliases,
  withRetiredMarks,
  type SavedProviderAlias,
} from '../utils/providerAliases';
import { getGenderLabel } from '../utils/performerFilterData';
import { queryKeys } from '../platform/query/keys';
import { refreshCatalogEntity } from '../platform/admin/catalogEntitiesQueries';
import {
  metadataProvidersQuery,
  sceneMatchEvidenceQuery,
  metadataMatchCandidatesQuery,
  metadataProvidersForEntity,
  useMetadataWorkflow,
} from '../platform/admin/metadataQueries';
import type { MetadataRefreshProblem } from '../platform/admin/metadataQueries';
import { activityLink, metadataRefreshReason } from '../platform/admin/metadataRefreshReasons';
import { MetadataImportError } from '../platform/admin/metadataJobOutcome';

interface EntityMetadataRefreshProps {
  libraryId: string;
  entityId: string;
  entityName: string;
  entityKind: 'scene' | 'performer' | 'studio';
  isFilm?: boolean;
  studioNames?: string[];
  externalAliases?: SavedProviderAlias[];
  /**
   * What each saved provider ID is, from the entity graph Core answers to an
   * administrator. Scenes read theirs from the match evidence.
   */
  externalAliasDetails?: ProviderAliasDetail[];
  externalAliasDetailsIncomplete?: boolean;
  showPortraitPicker?: boolean;
  compactProviders?: boolean;
  /**
   * The editor library's client policy for images, for provider record thumbnails;
   * the app's policy when absent.
   */
  imagesAllowed?: boolean;
}

interface ProviderMatchRowProps {
  libraryId: string;
  entityId: string;
  entityName: string;
  searchSuggestion?: string;
  pathStashDbIds?: string[];
  provider: MetadataProvider;
  savedAliases: SavedProviderAlias[];
  aliasDetailsIncomplete?: boolean;
  compact?: boolean;
  imagesAllowed?: boolean;
  refreshing?: boolean;
  /** This refresh's problem for the provider, when it had one. */
  refreshProblem?: MetadataRefreshProblem;
  /** What this refresh's finished run found for the provider, when it finished. */
  refreshOutcome?: string;
  workflow: ReturnType<typeof useMetadataWorkflow>;
}

interface PerformerPhotoPickerProps {
  libraryId: string;
  performerId: string;
}

// Stash exports preserve provider identities under endpoint-based namespaces.
const providerAliasNamespaces = (provider: MetadataProvider, entityKind: string): Set<string> => {
  const namespaces = new Set([provider.key]);
  const legacyHosts: Record<string, string[]> = {
    stashdb: ['stashdb.org'],
    theporndb: ['theporndb.net', 'theporndb.com'],
    tmdb: ['themoviedb.org'],
  };
  for (const host of legacyHosts[provider.key] ?? [])
    namespaces.add(`stash-box:${host}:${entityKind}`);
  try {
    namespaces.add(`stash-box:${new URL(provider.endpoint).hostname.toLowerCase()}:${entityKind}`);
  } catch {
    // Invalid provider URLs cannot establish additional identity namespaces.
  }
  return namespaces;
};

const waitForGeneratedAsset = async (libraryId: string, assetId: string): Promise<void> => {
  for (let attempt = 0; attempt < 60; attempt += 1) {
    const asset = await getGeneratedAsset(libraryId, assetId);
    if (asset.status === 'ready') return;
    if (asset.status === 'failed') {
      throw new Error(asset.error?.message || t`Try again`);
    }
    await wait(500);
  }
  throw new Error(t`Photo processing is still running. Check Activity for progress.`);
};

const newArtworkRetryKey = (performerId: string, imageId: string): string => {
  const nonce = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random()}`;
  return `performer-primary-retry-${performerId}-${imageId}-${nonce}`;
};

export const PerformerPhotoPicker: React.FC<PerformerPhotoPickerProps> = ({
  libraryId,
  performerId,
}) => {
  const queryClient = useQueryClient();
  const portraitsQuery = useQuery({
    queryKey: queryKeys.providerPortraits(libraryId, performerId),
    queryFn: ({ signal }) => listPerformerPortraitCandidates(libraryId, performerId, signal),
    staleTime: 15_000,
  });
  const [selectedImageId, setSelectedImageId] = useState('');
  const selectionMutation = useMutation({
    mutationFn: async (portrait: ProviderPortraitCandidate) => {
      const image = await getCatalogImage(libraryId, portrait.imageId);
      let assetId = image.assets.thumbnail.id;
      if (image.assets.thumbnail.status !== 'ready' || !assetId) {
        let generated = await startThumbnailGeneration(libraryId, {
          blobId: image.blobId,
          idempotencyKey: `performer-primary-${performerId}-${portrait.imageId}`,
          width: 640,
          height: 640,
          timestampMs: 0,
        });
        assetId = generated.asset.id;
        if (generated.asset.status === 'failed') {
          generated = await regenerateGeneratedAsset(
            libraryId,
            assetId,
            newArtworkRetryKey(performerId, portrait.imageId)
          );
          assetId = generated.asset.id;
        }
        if (generated.asset.status !== 'ready') {
          await waitForGeneratedAsset(libraryId, assetId);
        }
      }
      await selectCatalogArtwork(
        { libraryId, targetKind: 'performer', targetId: performerId, role: 'portrait' },
        assetId
      );
      return portrait;
    },
    onSuccess: (portrait) => {
      setSelectedImageId(portrait.imageId);
      refreshCatalogEntity(queryClient, libraryId, 'performer', performerId);
      // Choosing a photo can generate a thumbnail for that image, which the image views show.
      void queryClient.invalidateQueries({ queryKey: queryKeys.catalogImages(libraryId) });
      void queryClient.invalidateQueries({ queryKey: queryKeys.catalogImageForLibrary(libraryId) });
    },
  });
  const portraits = portraitsQuery.data ?? [];

  if (portraitsQuery.isLoading) {
    return <p role="status" className="text-sm text-pearl-500">{t`Loading photos`}</p>;
  }
  if (portraitsQuery.isError) {
    return (
      <button
        type="button"
        onClick={() => portraitsQuery.refetch()}
        className="text-sm text-pearl-300 underline"
      >
        {t`Try again`}
      </button>
    );
  }
  if (portraits.length === 0) {
    return <p className="text-sm text-pearl-500">{t`No provider photos available yet.`}</p>;
  }

  return (
    <section aria-labelledby="performer-primary-photo" className="mb-5">
      <h3 id="performer-primary-photo" className="text-sm font-medium text-pearl-200">
        {t`Primary photo`}
      </h3>
      <div className="mt-3 grid grid-cols-3 gap-2 sm:grid-cols-4">
        {portraits.map((portrait) => {
          const isSelected = portrait.imageId === selectedImageId;
          const label = `${t`Use photo from`} ${portrait.providerName}`;
          return (
            <button
              key={`${portrait.providerId}-${portrait.imageId}`}
              type="button"
              aria-label={label}
              aria-pressed={isSelected}
              disabled={selectionMutation.isPending}
              onClick={() => selectionMutation.mutate(portrait)}
              className={`group relative aspect-[3/4] overflow-hidden rounded-md border bg-noir-850 text-start focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-wait disabled:opacity-60 ${
                isSelected
                  ? 'border-crimson-400 ring-1 ring-crimson-400'
                  : 'border-noir-600 hover:border-noir-500'
              }`}
            >
              <SmartImage
                src={portrait.imageUrl}
                alt=""
                loading="lazy"
                className="h-full w-full object-cover"
              />
              <span className="absolute inset-x-0 bottom-0 bg-noir-950/85 px-2 py-1 text-xs text-pearl-200">
                {portrait.providerName}
              </span>
            </button>
          );
        })}
      </div>
      {selectionMutation.isSuccess && (
        <p role="status" className="mt-2 text-sm text-emerald-300">{t`Primary photo updated.`}</p>
      )}
      {selectionMutation.isError && (
        <p role="alert" className="mt-2 text-sm text-crimson-300">{t`Try again`}</p>
      )}
    </section>
  );
};

type CandidateEvidence = Record<string, unknown>;

const candidateEvidence = (candidate: MetadataMatchCandidate): CandidateEvidence => {
  const evidence = candidate.evidence;
  if (!evidence || typeof evidence !== 'object' || Array.isArray(evidence)) return {};
  const source = evidence.sourceEvidence;
  // Core wraps plugin-authored evidence; older adapters and Core's own
  // candidates carry the same fields directly. Core's top-level fields win.
  return source && typeof source === 'object' && !Array.isArray(source)
    ? { ...source, ...evidence }
    : evidence;
};

const evidenceText = (evidence: CandidateEvidence, ...keys: string[]): string => {
  for (const key of keys) {
    const value = evidence[key];
    if (typeof value === 'string' && value.trim()) return value.trim();
  }
  return '';
};

const performerAge = (birthDate: string): number | null => {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(birthDate);
  if (!match) return null;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const now = new Date();
  let age = now.getUTCFullYear() - year;
  if (
    now.getUTCMonth() + 1 < month ||
    (now.getUTCMonth() + 1 === month && now.getUTCDate() < day)
  ) {
    age -= 1;
  }
  return age >= 0 && age <= 120 ? age : null;
};

const candidateHasImage = (candidate: MetadataMatchCandidate): boolean => {
  const evidence = candidateEvidence(candidate);
  if (evidence.candidateImageLookup === true) return true;
  const images = evidence.images;
  if (Array.isArray(images) && images.length > 0) return true;
  const imageCount = evidence.imageCount;
  return typeof imageCount === 'number' && imageCount > 0;
};

const candidateImagePath = (libraryId: string, providerId: string, candidateId: string): string =>
  `/api/v1/libraries/${encodeURIComponent(libraryId)}/metadata/providers/${encodeURIComponent(providerId)}/matches/${encodeURIComponent(candidateId)}/image`;

const fingerprintAlgorithmLabel = (algorithm: string): string => {
  switch (algorithm.toLowerCase()) {
    case 'oshash':
      return 'OSHASH';
    case 'md5':
      return 'MD5';
    case 'phash':
    case 'stash-video-phash':
      return 'Stash pHash';
    default:
      return algorithm;
  }
};

const processingStateLabel = (state: string): string =>
  (
    ({
      ready: t`Ready`,
      partial: t`Partial`,
      outdated: t`Outdated`,
      missing: t`Missing`,
      unavailable: t`Unavailable`,
      pending: t`Queued`,
      running: t`Running`,
      failed: t`Failed`,
      stale: t`Outdated`,
    }) as Record<string, string>
  )[state] ?? t`Unknown`;

const evidenceNumber = (evidence: CandidateEvidence, key: string): number | null => {
  const value = evidence[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
};

const hashMatchLabel = (
  count: number,
  kind: 'OSHASH' | 'pHash',
  distance: number | null
): string => {
  if (kind === 'OSHASH') {
    return plural(count, { one: '# OSHASH match', other: '# OSHASH matches' });
  }
  if (distance === 0) {
    return plural(count, { one: '# pHash match, exact', other: '# pHash matches, closest exact' });
  }
  if (distance !== null && distance >= 0) {
    return plural(count, {
      one: `# pHash match, distance ${distance}`,
      other: `# pHash matches, closest distance ${distance}`,
    });
  }
  return plural(count, { one: '# pHash match', other: '# pHash matches' });
};

const sceneMatchSignals = (
  evidence: CandidateEvidence
): { hash: string; length: string; lengthOff: boolean } => {
  const oshash =
    evidenceNumber(evidence, 'oshashMatches') ??
    (evidenceText(evidence, 'matchBasis') === 'oshash' ? 1 : 0);
  const phash =
    evidenceNumber(evidence, 'phashMatches') ??
    (evidenceText(evidence, 'matchBasis') === 'phash' ? 1 : 0);
  const distance = evidenceNumber(evidence, 'bestPhashDistance');
  const hash = [
    oshash > 0 ? hashMatchLabel(oshash, 'OSHASH', null) : '',
    phash > 0 ? hashMatchLabel(phash, 'pHash', distance) : '',
  ]
    .filter(Boolean)
    .join(' · ');
  const durationMatches = evidenceNumber(evidence, 'durationMatches');
  const fingerprintCount = evidenceNumber(evidence, 'fingerprintCount');
  const minDiff = evidenceNumber(evidence, 'minDurationDiffSeconds');
  const localMs = evidenceNumber(evidence, 'localDurationMs');
  const deltaMs = evidenceNumber(evidence, 'durationDeltaMs');
  const providerMs = evidenceNumber(evidence, 'providerDurationMs');
  if (
    durationMatches !== null &&
    durationMatches > 0 &&
    fingerprintCount !== null &&
    fingerprintCount > 0
  ) {
    const percent = Math.round((durationMatches / fingerprintCount) * 100);
    return {
      hash,
      length: t`Duration matches ${durationMatches}/${fingerprintCount} fingerprints (${percent}%)`,
      lengthOff: percent <= 35,
    };
  }
  if (
    localMs !== null &&
    localMs > 0 &&
    providerMs !== null &&
    providerMs > 0 &&
    deltaMs !== null &&
    deltaMs < 5_000
  ) {
    return { hash, length: t`Duration is a match`, lengthOff: false };
  }
  const offBy =
    minDiff !== null && minDiff >= 0
      ? minDiff
      : localMs !== null && localMs > 0 && deltaMs !== null
        ? Math.round(deltaMs / 1000)
        : null;
  if (offBy !== null && offBy >= 5) {
    return { hash, length: t`Duration off by at least ${offBy}s`, lengthOff: true };
  }
  return { hash, length: '', lengthOff: false };
};

const evidenceDuration = (evidence: CandidateEvidence): string => {
  const value = evidence.providerDurationMs;
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) return '';
  const totalSeconds = Math.round(value / 1000);
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  const paddedSeconds = String(seconds).padStart(2, '0');
  if (hours > 0) return `${hours}:${String(minutes).padStart(2, '0')}:${paddedSeconds}`;
  return `${minutes}:${paddedSeconds}`;
};

const candidateDetails = (candidate: MetadataMatchCandidate): string[] => {
  const evidence = candidateEvidence(candidate);
  if (candidate.entityKind === 'performer') {
    const details = [
      evidenceText(evidence, 'disambiguation'),
      getGenderLabel(evidenceText(evidence, 'gender')),
    ];
    const age = performerAge(evidenceText(evidence, 'birthDate', 'birth_date'));
    if (age !== null) details.push(`${age} years old`);
    details.push(evidenceText(evidence, 'country'));
    return details.filter(Boolean);
  }
  if (candidate.entityKind === 'studio') {
    const aliases = evidence.aliases;
    const names = Array.isArray(aliases)
      ? aliases
          .filter((value): value is string => typeof value === 'string' && Boolean(value.trim()))
          .slice(0, 3)
      : [];
    const websites = Array.isArray(evidence.urls)
      ? evidence.urls
          .map((value) => {
            if (!value || typeof value !== 'object' || Array.isArray(value)) return '';
            const address = (value as CandidateEvidence).url;
            if (typeof address !== 'string') return '';
            try {
              const parsed = new URL(address);
              return parsed.protocol === 'https:' || parsed.protocol === 'http:'
                ? parsed.hostname.replace(/^www\./, '')
                : '';
            } catch {
              return '';
            }
          })
          .filter(Boolean)
          .slice(0, 2)
      : [];
    return [...names, ...websites];
  }
  const studio = evidence.studio;
  const studioName =
    studio && typeof studio === 'object' && !Array.isArray(studio)
      ? evidenceText(studio as CandidateEvidence, 'name')
      : typeof studio === 'string'
        ? studio
        : '';
  const performers = Array.isArray(evidence.performers)
    ? evidence.performers
        .filter((value): value is string => typeof value === 'string')
        .slice(0, 3)
        .join(', ')
    : '';
  return [
    evidenceText(evidence, 'releaseDate', 'release_date'),
    studioName,
    performers,
    evidenceDuration(evidence),
  ].filter(Boolean);
};

const sceneProviderSearchSuggestion = (
  evidence: SceneMetadataMatchEvidence | undefined,
  entityName: string
): string => {
  const stashFolder = evidence?.studioHints.find((hint) => /\{stashdb[-_:]/i.test(hint));
  if (stashFolder) {
    const cleaned = stashFolder
      .replace(/\s*\{stashdb[-_:][^}]+\}\s*$/i, '')
      .replace(/\s*[-–—]\s*\d{4}[-_.]\d{2}[-_.]\d{2}\s*$/, '')
      .trim();
    if (cleaned) return cleaned;
  }
  return evidence?.titleHints[0]?.trim() || entityName;
};

const providerRefreshStatus = (
  event: MetadataProviderEvent | undefined,
  timestamps: boolean,
  providerName: string,
  holdUntil: string | null | undefined
) => {
  const detail = event?.detail;
  const code = detail && typeof detail === 'object' && 'code' in detail ? detail.code : '';
  if (event?.action === 'run_completed') {
    return {
      label: timestamps ? t`Timestamps refreshed` : t`Refreshed`,
      message: '',
      failed: false,
    };
  }
  if (event?.action === 'run_requested') {
    return { label: t`Refresh started`, message: t`Check Activity for progress.`, failed: false };
  }
  if (code === 'no_match') {
    return {
      label: timestamps ? t`No timestamps found` : t`No match`,
      message: '',
      failed: false,
    };
  }
  if (code === 'match_review_required') {
    return { label: t`Review required`, message: '', failed: false };
  }
  if (event?.action === 'run_failed' || event?.action === 'run_denied') {
    // The real reason, by the code Core recorded.
    return { ...metadataRefreshReason(String(code), providerName, holdUntil), failed: true };
  }
  return null;
};

const ProviderMatchRow: React.FC<ProviderMatchRowProps> = ({
  libraryId,
  entityId,
  entityName,
  searchSuggestion,
  pathStashDbIds,
  provider,
  savedAliases,
  aliasDetailsIncomplete = false,
  compact = false,
  imagesAllowed,
  refreshing = false,
  refreshProblem,
  refreshOutcome,
  workflow,
}) => {
  const queryClient = useQueryClient();
  const searchPanelId = useId();
  const [searchOpen, setSearchOpen] = useState(false);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const candidatesQuery = useQuery(metadataMatchCandidatesQuery(libraryId, provider.id, entityId));
  const candidates = candidatesQuery.data?.candidates ?? [];
  const availableCandidates = candidatesQuery.data?.choices ?? [];
  const eventsKey = queryKeys.metadataEntityEvents(libraryId, provider.id, entityId);
  const eventsQuery = useQuery({
    queryKey: eventsKey,
    queryFn: ({ signal }) => listMetadataProviderEvents(libraryId, provider.id, signal, entityId),
    enabled: compact,
    staleTime: 15_000,
    refetchInterval: (query) =>
      query.state.data?.find((event) =>
        ['run_requested', 'run_completed', 'run_failed', 'run_denied'].includes(event.action)
      )?.action === 'run_requested'
        ? 5_000
        : false,
  });
  const refreshEvent = eventsQuery.data?.find((event) =>
    ['run_requested', 'run_completed', 'run_failed', 'run_denied'].includes(event.action)
  );
  const timestamps =
    provider.key === 'timestamp_trade' ||
    provider.pluginId === 'app.velvetproject.metadata.timestamp-trade';
  const refreshStatus = providerRefreshStatus(
    refreshEvent,
    timestamps,
    provider.name,
    provider.holdUntil
  );
  // This refresh's own problem is the newest word on the provider; a succeeded refresh has none,
  // so its row shows its normal state, never an error.
  const problem = refreshProblem ?? (refreshStatus?.failed ? refreshStatus : undefined);
  const problemMessage = problem?.message || refreshStatus?.message || '';
  const matchedCandidate = candidates.find((candidate) => candidate.status === 'matched');
  const [selectedId, setSelectedId] = useState('');
  const [searchQuery, setSearchQuery] = useState(entityName);
  const [externalId, setExternalId] = useState('');
  const hasEditedSearchQuery = useRef(false);

  useEffect(() => {
    const suggestion = searchSuggestion?.trim();
    if (hasEditedSearchQuery.current) return;
    setSearchQuery(suggestion || entityName);
  }, [entityName, searchSuggestion]);

  useEffect(() => {
    if (!selectedId && matchedCandidate) setSelectedId(matchedCandidate.id);
  }, [matchedCandidate, selectedId]);

  const searchMutation = useMutation({
    mutationFn: (options: { searchQuery?: string; externalId?: string }) =>
      workflow.search(provider.id, options),
  });
  const matchMutation = useMutation({
    mutationFn: (candidateId: string) => workflow.approve(provider.id, candidateId),
  });

  useEffect(() => {
    // Close once the identity is saved, while its durable import may still be running, and
    // once a search the provider answered with an exact match applied it.
    if (
      compact &&
      ((matchedCandidate?.id === matchMutation.variables &&
        (matchMutation.isPending ||
          matchMutation.isSuccess ||
          matchMutation.error instanceof MetadataImportError)) ||
        (searchMutation.isSuccess && searchMutation.data.applied))
    )
      setSearchOpen(false);
  }, [
    compact,
    matchMutation.isPending,
    matchMutation.isSuccess,
    matchMutation.error,
    matchMutation.variables,
    matchedCandidate?.id,
    searchMutation.isSuccess,
    searchMutation.data,
  ]);

  // A retired ID (merged on the provider) is not another identity: it is left out of the IDs and
  // counted on a quiet line.
  const savedExternalIds = savedAliases
    .filter((alias) => !isRetiredProviderAlias(alias))
    .map((alias) => alias.externalId);
  const retiredCount = savedAliases.filter(isRetiredProviderAlias).length;
  const linkedIds = matchedCandidate ? [matchedCandidate.externalId] : savedExternalIds;
  const showIdDetails = hasProviderIdDetails(savedAliases);
  const selectedCandidate = availableCandidates.find((candidate) => candidate.id === selectedId);
  const selectedOwnerId = selectedCandidate?.matchedEntityId;
  const matchedElsewhere = Boolean(selectedOwnerId && selectedOwnerId !== entityId);
  const identityMerge = useMutation({
    mutationFn: (keep: 'this' | 'other') => {
      if (!selectedOwnerId) return Promise.reject(new Error('missing linked record'));
      return keep === 'this'
        ? mergeCatalogEntities(libraryId, entityId, selectedOwnerId)
        : mergeCatalogEntities(libraryId, selectedOwnerId, entityId);
    },
    onSuccess: async (_result, keep) => {
      void queryClient.invalidateQueries({ queryKey: queryKeys.historySceneSummariesRoot() });
      if (keep === 'other' && selectedOwnerId && selectedCandidate) {
        window.location.assign(
          `/${selectedCandidate.entityKind}/${encodeURIComponent(selectedOwnerId)}/edit?library=${encodeURIComponent(libraryId)}`
        );
        return;
      }
      window.location.assign(
        `/${selectedCandidate?.entityKind ?? 'performer'}/${encodeURIComponent(entityId)}/edit?library=${encodeURIComponent(libraryId)}`
      );
    },
  });
  const combinesSceneFiles =
    matchedElsewhere &&
    selectedCandidate?.entityKind === 'scene' &&
    (provider.key === 'stashdb' || provider.key === 'theporndb');
  const searchLabel = `${t`Search`} ${provider.name}`;
  const searchInputLabel = `${t`Search text`} — ${provider.name}`;
  const externalIdLabel = `${t`Provider ID`} — ${provider.name}`;
  const directIdButtonLabel = `${t`Find by ID`} ${provider.name}`;
  const selectedLabel = t`Selected`;
  const matchLabel = selectedCandidate
    ? `${t`Match`} ${selectedCandidate.displayName} — ${provider.name}`
    : t`Match`;

  // What the provider's link is; on a compact row it sits on the provider's line.
  const linkedDetails =
    linkedIds.length > 0 ? (
      <div className={`${compact ? 'min-w-0' : 'mt-3'} text-sm text-pearl-200`}>
        {!compact && (
          <p className="flex items-center gap-2">
            <CheckCircleIcon className="h-4 w-4 text-emerald-300" aria-hidden="true" />
            {t`Linked to ${provider.name}`}
          </p>
        )}
        {showIdDetails ? (
          <ProviderIdDetails
            providerName={provider.name}
            aliases={savedAliases}
            compact={compact}
            imagesAllowed={imagesAllowed}
            incomplete={aliasDetailsIncomplete}
            onReviewMatch={() => {
              // The existing Change match flow: open the search panel and start there.
              setSearchOpen(true);
              requestAnimationFrame(() => searchInputRef.current?.focus());
            }}
          />
        ) : (
          <>
            {linkedIds.map((id) => (
              <p key={id} className="mt-1 break-all text-xs text-pearl-400">
                {t`Provider ID`}: <bdi dir="ltr">{id}</bdi>
              </p>
            ))}
            {!matchedCandidate && retiredCount > 0 && (
              <p className="mt-1 text-xs text-pearl-500">
                <RetiredProviderIDs count={retiredCount} providerName={provider.name} />
              </p>
            )}
          </>
        )}
      </div>
    ) : null;

  return (
    <fieldset
      aria-label={provider.name}
      className={
        compact ? 'min-w-0 py-3' : 'min-w-0 rounded-md border border-noir-700 bg-noir-900 px-3 py-3'
      }
    >
      <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1">
        <div className="min-w-0 flex-1 basis-48">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span className="text-sm font-medium text-pearl-100">{provider.name}</span>
            {compact && (
              <span
                className={`rounded border px-2 py-0.5 text-xs font-medium ${
                  linkedIds.length > 0
                    ? 'border-emerald-700/60 text-emerald-300'
                    : problem
                      ? 'border-amber-700/60 text-amber-300'
                      : 'border-noir-600 text-pearl-400'
                }`}
              >
                {linkedIds.length > 0
                  ? t`Matched`
                  : refreshing || searchMutation.isPending
                    ? t`Refreshing…`
                    : candidatesQuery.isLoading || eventsQuery.isLoading
                      ? t`Checking…`
                      : candidatesQuery.isError || eventsQuery.isError
                        ? t`Status unavailable`
                        : (problem?.label ??
                          (refreshOutcome === 'no_match'
                            ? timestamps
                              ? t`No timestamps found`
                              : t`No match`
                            : refreshOutcome === 'review_required'
                              ? t`Review required`
                              : undefined) ??
                          refreshStatus?.label ??
                          (availableCandidates.length > 0 ? t`Review required` : t`Not searched`))}
              </span>
            )}
            {compact && linkedDetails}
          </div>
          {!compact && <p className="mt-0.5 truncate text-xs text-pearl-500">{entityName}</p>}
          {compact && matchedCandidate && !showIdDetails && (
            <p className="mt-1 break-words text-sm text-pearl-300">
              {matchedCandidate.displayName}
            </p>
          )}
          {!refreshing && problemMessage && (
            <p className={`mt-1 text-sm ${problem ? 'text-amber-300' : 'text-pearl-400'}`}>
              {problemMessage}
              {problem && (
                <>
                  {' '}
                  <a
                    href={activityLink(libraryId, refreshProblem?.jobId)}
                    className="whitespace-nowrap text-xs text-pearl-300 underline underline-offset-2 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                  >
                    {t`View in Activity`}
                    <span className="sr-only">, {provider.name}</span>
                  </a>
                </>
              )}
            </p>
          )}
        </div>
        {compact && (
          <button
            type="button"
            aria-expanded={searchOpen}
            aria-controls={searchPanelId}
            aria-label={
              linkedIds.length > 0
                ? t`Change match — ${provider.name}`
                : t`Find match — ${provider.name}`
            }
            onClick={() => {
              const opening = !searchOpen;
              setSearchOpen(opening);
              const query = searchQuery.trim();
              if (opening && linkedIds.length === 0 && query && !searchMutation.isPending) {
                searchMutation.mutate({ searchQuery: query });
              }
            }}
            className="min-h-[44px] shrink-0 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            {linkedIds.length > 0 ? t`Change match` : t`Find match`}
          </button>
        )}
      </div>

      {!compact && linkedDetails}

      {compact && candidatesQuery.isError && (
        <p role="alert" className="mt-2 text-sm text-pearl-300">
          {t`Matches could not be loaded.`}{' '}
          <button
            type="button"
            onClick={() => candidatesQuery.refetch()}
            className="min-h-[44px] underline focus-visible:ring-2 focus-visible:ring-crimson-400"
          >{t`Try again`}</button>
        </p>
      )}
      <div id={searchPanelId} hidden={compact && !searchOpen} className="min-w-0">
        <div className="mt-3 flex flex-col gap-2 sm:flex-row">
          <label className="min-w-0 flex-1 text-xs text-pearl-400">
            {t`Search text`}
            <input
              ref={searchInputRef}
              type="search"
              aria-label={searchInputLabel}
              value={searchQuery}
              onChange={(event) => {
                hasEditedSearchQuery.current = true;
                setSearchQuery(event.target.value);
              }}
              className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            />
          </label>
          <button
            type="button"
            aria-label={searchLabel}
            disabled={searchMutation.isPending || !searchQuery.trim()}
            onClick={() => searchMutation.mutate({ searchQuery: searchQuery.trim() })}
            className="inline-flex min-h-[44px] items-center justify-center gap-2 self-end rounded-md border border-noir-600 px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-700 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {searchMutation.isPending ? (
              <ArrowPathIcon className="h-4 w-4 motion-allowed:animate-spin" aria-hidden="true" />
            ) : (
              <MagnifyingGlassIcon className="h-4 w-4" aria-hidden="true" />
            )}
            {t`Search`}
          </button>
        </div>

        {provider.key === 'stashdb' && pathStashDbIds && pathStashDbIds.length > 0 && (
          <div className="mt-3 rounded-md border border-noir-700 bg-noir-850 px-3 py-2 text-xs text-pearl-400">
            <p className="font-medium text-pearl-300">{t`StashDB ID found in path`}</p>
            <ul className="mt-1 space-y-2">
              {pathStashDbIds.map((id) => (
                <li key={id} className="flex flex-wrap items-center gap-2">
                  <code className="break-all text-pearl-200">{id}</code>
                  <button
                    type="button"
                    aria-label={`${t`Find by ID`} ${provider.name}: ${id}`}
                    disabled={searchMutation.isPending}
                    onClick={() => searchMutation.mutate({ externalId: id })}
                    className="min-h-[40px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
                  >
                    {t`Find by ID`}
                  </button>
                </li>
              ))}
            </ul>
          </div>
        )}

        <details className="mt-3 text-sm text-pearl-400">
          <summary className="min-h-[40px] cursor-pointer py-2 text-pearl-300 hover:text-pearl-100">
            {t`Use provider ID`}
          </summary>
          <div className="flex flex-col gap-2 pt-1 sm:flex-row">
            <label className="min-w-0 flex-1 text-xs text-pearl-400">
              {t`Provider ID`}
              <input
                type="text"
                aria-label={externalIdLabel}
                value={externalId}
                onChange={(event) => setExternalId(event.target.value)}
                placeholder={t`Paste the ID from this provider`}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              />
            </label>
            <button
              type="button"
              aria-label={directIdButtonLabel}
              disabled={searchMutation.isPending || !externalId.trim()}
              onClick={() => searchMutation.mutate({ externalId: externalId.trim() })}
              className="min-h-[44px] self-end rounded-md border border-noir-600 px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-700 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {t`Find by ID`}
            </button>
          </div>
        </details>

        <div className="mt-3">
          {searchMutation.isPending ? (
            <p role="status" className="text-sm text-pearl-500">{t`Searching…`}</p>
          ) : candidatesQuery.isLoading ? (
            <p role="status" className="text-sm text-pearl-500">{t`Loading`}</p>
          ) : candidatesQuery.isError ? (
            compact ? null : (
              <button
                type="button"
                onClick={() => candidatesQuery.refetch()}
                className="min-h-[40px] text-sm text-pearl-300 underline"
              >
                {t`Try again`}
              </button>
            )
          ) : availableCandidates.length === 0 ? (
            searchMutation.data?.applied ? null : (
              <p className="text-sm text-pearl-500">
                {searchMutation.isSuccess
                  ? linkedIds.length > 0
                    ? t`No additional matches found. Your saved link is unchanged.`
                    : t`No matches found.`
                  : linkedIds.length > 0
                    ? t`Search for another match.`
                    : t`Search this provider to find a match.`}
              </p>
            )
          ) : (
            <div className="space-y-3">
              <div
                role="listbox"
                aria-label={t`Search results`}
                className={`min-w-0 space-y-2 overflow-x-hidden overflow-y-auto overscroll-contain pe-1 ${compact ? 'max-h-72' : 'max-h-96'}`}
              >
                {availableCandidates.map((candidate) => {
                  const isSelected = candidate.id === selectedId;
                  const details = candidateDetails(candidate);
                  const imageCount = evidenceNumber(candidateEvidence(candidate), 'imageCount');
                  const signals =
                    candidate.entityKind === 'scene'
                      ? sceneMatchSignals(candidateEvidence(candidate))
                      : { hash: '', length: '', lengthOff: false };
                  return (
                    <button
                      key={candidate.id}
                      type="button"
                      role="option"
                      aria-selected={isSelected}
                      aria-label={[candidate.displayName, ...details].join(', ')}
                      onClick={() => setSelectedId(candidate.id)}
                      className={`flex min-w-0 w-full items-stretch gap-3 overflow-hidden rounded-md border text-start transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400 ${compact ? 'min-h-[88px]' : 'min-h-[112px]'} ${
                        isSelected
                          ? 'border-crimson-500 bg-crimson-900/30'
                          : 'border-noir-600 bg-noir-850 hover:border-noir-500 hover:bg-noir-800'
                      }`}
                    >
                      <span
                        className={`flex shrink-0 items-center justify-center overflow-hidden bg-noir-900 ${
                          candidate.entityKind === 'scene'
                            ? compact
                              ? 'aspect-video w-24 self-center'
                              : 'aspect-video w-40 self-center sm:w-48'
                            : candidate.entityKind === 'performer'
                              ? 'h-28 w-20 self-center'
                              : 'h-20 w-28 self-center'
                        }`}
                      >
                        {candidateHasImage(candidate) ? (
                          <SmartImage
                            src={candidateImagePath(libraryId, provider.id, candidate.id)}
                            alt=""
                            loading="lazy"
                            className={`h-full w-full ${
                              candidate.entityKind === 'performer'
                                ? 'object-cover object-top'
                                : 'object-contain'
                            }`}
                          />
                        ) : (
                          <PhotoIcon className="h-7 w-7 text-pearl-600" aria-hidden="true" />
                        )}
                      </span>
                      <span className={`min-w-0 flex-1 pe-3 ${compact ? 'py-2' : 'py-3'}`}>
                        <span className="flex min-w-0 items-start justify-between gap-2">
                          <span
                            className={`min-w-0 flex-1 break-words font-medium text-pearl-50 ${compact ? 'line-clamp-2 text-sm' : 'truncate text-base'}`}
                          >
                            {candidate.displayName}
                          </span>
                          {(candidate.status === 'matched' || isSelected) && (
                            <span className="shrink-0 text-xs font-medium text-crimson-200">
                              {candidate.status === 'matched' ? t`Matched` : selectedLabel}
                            </span>
                          )}
                        </span>
                        {candidate.matchedEntityId && candidate.matchedEntityId !== entityId && (
                          <span className="mt-1 block text-xs text-amber-300">
                            {candidate.entityKind === 'scene' &&
                            (provider.key === 'stashdb' || provider.key === 'theporndb')
                              ? t`Matching will combine these scene files`
                              : t`Already matched to another item`}
                          </span>
                        )}
                        {signals.hash && (
                          <span className="mt-1 block text-xs text-emerald-300">
                            {signals.hash}
                          </span>
                        )}
                        {signals.length && (
                          <span
                            className={`block text-xs ${signals.lengthOff ? 'text-amber-300' : 'text-emerald-300'}`}
                          >
                            {signals.length}
                          </span>
                        )}
                        {details.length > 0 && (
                          <span className="mt-2 flex flex-wrap gap-x-3 gap-y-1 text-sm text-pearl-400">
                            {details.map((detail) => (
                              <span key={detail} className="min-w-0 max-w-full break-words">
                                {detail}
                              </span>
                            ))}
                          </span>
                        )}
                        {imageCount !== null && imageCount > 0 && (
                          <span className="mt-1 block text-xs text-pearl-400">
                            {plural(imageCount, { one: '# photo', other: '# photos' })}
                          </span>
                        )}
                      </span>
                    </button>
                  );
                })}
              </div>
              <p className="text-xs text-pearl-400">
                {t`Search results`}: {availableCandidates.length}
              </p>
              {matchedElsewhere && selectedOwnerId && selectedCandidate && (
                <div className="space-y-2">
                  <p className="text-sm text-amber-300">
                    {combinesSceneFiles
                      ? t`This provider ID belongs to an existing scene. Matching will add this scene's files to it.`
                      : t`This provider result is already linked to another item.`}{' '}
                    <a
                      href={`/${selectedCandidate.entityKind}/${encodeURIComponent(selectedOwnerId)}`}
                      className="underline"
                    >
                      {t`View linked item`}
                    </a>
                  </p>
                  {!combinesSceneFiles &&
                    (selectedCandidate.entityKind === 'performer' ||
                      selectedCandidate.entityKind === 'studio') && (
                      <div className="flex flex-wrap gap-2">
                        <button
                          type="button"
                          disabled={identityMerge.isPending}
                          onClick={() => identityMerge.mutate('this')}
                          className="min-h-[40px] rounded-md bg-crimson-600 px-3 text-sm text-pearl-50 hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-300 disabled:opacity-50"
                        >
                          {t`Keep ${entityName}`}
                        </button>
                        <button
                          type="button"
                          disabled={identityMerge.isPending}
                          onClick={() => identityMerge.mutate('other')}
                          className="min-h-[40px] rounded-md border border-noir-600 px-3 text-sm text-pearl-100 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
                        >
                          {t`Keep ${selectedCandidate.displayName}`}
                        </button>
                      </div>
                    )}
                </div>
              )}
              <button
                type="button"
                aria-label={matchLabel}
                disabled={
                  !selectedCandidate ||
                  (matchedElsewhere && !combinesSceneFiles) ||
                  matchMutation.isPending
                }
                onClick={() => selectedCandidate && matchMutation.mutate(selectedCandidate.id)}
                className="min-h-[44px] w-full rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 transition-colors hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
              >
                {t`Match`}
              </button>
            </div>
          )}
        </div>
      </div>

      {searchMutation.isSuccess && searchMutation.data.applied && (
        <div
          role="status"
          className={compact ? 'sr-only' : 'mt-3 flex items-start gap-2 text-sm text-emerald-300'}
        >
          <CheckCircleIcon className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
          <span>{t`Matched`}</span>
        </div>
      )}
      {matchMutation.isSuccess && (
        <div
          role="status"
          className={compact ? 'sr-only' : 'mt-3 flex items-start gap-2 text-sm text-emerald-300'}
        >
          <CheckCircleIcon className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
          <span className="min-w-0">
            <span className="block">
              {selectedLabel}: {matchMutation.data.displayName}
            </span>
            <span className="mt-0.5 block break-all font-mono text-xs text-pearl-500">
              {t`Provider ID`}: <bdi dir="ltr">{matchMutation.data.externalId}</bdi>
            </span>
          </span>
        </div>
      )}
      {matchMutation.error instanceof MetadataImportError ? (
        <div
          role="alert"
          className="mt-3 rounded-md border border-amber-700/50 bg-amber-950/20 p-3 text-sm text-amber-200"
        >
          <p className="font-medium">{t`Match saved; import needs attention`}</p>
          <p className="mt-1 text-pearl-300">{matchMutation.error.message}</p>
          <a
            href="/admin#operational-jobs"
            className="mt-2 inline-block underline underline-offset-2 hover:text-amber-100"
          >
            {t`View Activity`}
          </a>
        </div>
      ) : (
        ((searchMutation.isError && searchMutation.error.name !== 'AbortError') ||
          (matchMutation.isError && matchMutation.error.name !== 'AbortError')) && (
          <p role="alert" className="mt-3 text-sm text-crimson-300">
            {matchMutation.error instanceof MetadataImportError
              ? matchMutation.error.message
              : matchMutation.error instanceof VelvetSdkError &&
                  matchMutation.error.code === 'metadata_match_owned'
                ? t`This provider result is already linked to another item. Refresh the search results to see it.`
                : t`Try again`}
          </p>
        )
      )}
    </fieldset>
  );
};

// The end of a path stays whole (the file name and extension tell files apart); the start
// gives way first.
const pathTailLength = 28;

const FolderPathLine: React.FC<{ path: string }> = ({ path }) => {
  const [copy, setCopy] = useState<'copied' | 'failed' | null>(null);
  const cut = Math.max(0, path.length - pathTailLength);
  return (
    <li className="flex min-w-0 max-w-full items-center gap-1">
      <span title={path} className="flex min-w-0 text-xs text-pearl-500">
        <span className="min-w-0 truncate">{path.slice(0, cut)}</span>
        <span className="shrink-0 whitespace-pre">{path.slice(cut)}</span>
      </span>
      <button
        type="button"
        title={t`Copy file path`}
        onClick={() => {
          void navigator.clipboard
            .writeText(path)
            .then(() => setCopy('copied'))
            .catch(() => setCopy('failed'));
        }}
        className="inline-flex min-h-[44px] min-w-[44px] shrink-0 items-center justify-center rounded-md text-pearl-400 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      >
        <ClipboardDocumentIcon className="h-4 w-4" aria-hidden="true" />
        <span className="sr-only">{t`Copy file path`}</span>
      </button>
      <span role="status" className="shrink-0 text-xs text-emerald-300 empty:hidden">
        {copy === 'copied' ? t`Copied` : ''}
      </span>
      {copy === 'failed' && (
        <span role="alert" className="sr-only">{t`Could not copy the file path.`}</span>
      )}
    </li>
  );
};

const EntityMetadataRefresh: React.FC<EntityMetadataRefreshProps> = ({
  libraryId,
  entityId,
  entityName,
  entityKind,
  isFilm,
  studioNames = [],
  externalAliases = [],
  externalAliasDetails,
  externalAliasDetailsIncomplete = false,
  showPortraitPicker = true,
  compactProviders = entityKind === 'scene',
  imagesAllowed,
}) => {
  const workflow = useMetadataWorkflow({ libraryId, entityId, entityKind, isFilm });
  const providersQuery = useQuery({ ...metadataProvidersQuery(libraryId), staleTime: 30_000 });
  const sceneEvidenceQuery = useQuery({
    ...sceneMatchEvidenceQuery(libraryId, entityId),
    enabled: entityKind === 'scene' && Boolean(libraryId && entityId),
    refetchInterval: (query) =>
      Object.values(query.state.data?.processing ?? {}).some(
        (stage) => stage.state === 'pending' || stage.state === 'running'
      )
        ? 5_000
        : false,
  });
  const artworkRetryMutation = useMutation({
    mutationFn: async () => {
      const assetId = sceneEvidenceQuery.data?.processing?.artwork.assetId;
      if (!assetId) throw new Error(t`No selected artwork to retry.`);
      const result = await regenerateGeneratedAsset(
        libraryId,
        assetId,
        newArtworkRetryKey(entityId, assetId)
      );
      await waitForGeneratedAsset(libraryId, result.asset.id);
    },
    onSettled: () => sceneEvidenceQuery.refetch(),
  });
  const fingerprintMutation = useMutation({
    mutationFn: async () => {
      const job = await forceSceneFingerprint(libraryId, entityId);
      await waitForMetadataJob(libraryId, job.id);
    },
    onSettled: async () => {
      await sceneEvidenceQuery.refetch();
    },
  });
  const fingerprintLabels = useMemo(
    () =>
      Array.from(
        new Set(
          (sceneEvidenceQuery.data?.fingerprints ?? []).map((fingerprint) =>
            fingerprintAlgorithmLabel(fingerprint.algorithm)
          )
        )
      ),
    [sceneEvidenceQuery.data?.fingerprints]
  );
  const fingerprintState = sceneEvidenceQuery.data?.processing?.fingerprint.state ?? 'unknown';
  const fingerprintFailureReason =
    (fingerprintMutation.isError
      ? fingerprintMutation.error.message
      : sceneEvidenceQuery.data?.processing?.fingerprint.message) ||
    t`No detailed failure reason was recorded. Check Activity for more information.`;
  const providers = useMemo(
    () => metadataProvidersForEntity(providersQuery.data ?? [], entityKind, isFilm),
    [providersQuery.data, entityKind, isFilm]
  );
  const refreshMutation = useMutation({ mutationFn: workflow.refresh });
  // The details come beside the plain aliases: on the entity graph for
  // performers and studios, on the match evidence for a scene.
  const aliasDetails =
    entityKind === 'scene' ? sceneEvidenceQuery.data?.externalAliasDetails : externalAliasDetails;
  const aliasDetailsIncomplete =
    entityKind === 'scene'
      ? Boolean(sceneEvidenceQuery.data?.externalAliasDetailsIncomplete)
      : externalAliasDetailsIncomplete;

  const sceneFolderPaths =
    entityKind === 'scene' ? (sceneEvidenceQuery.data?.folderPaths ?? []) : [];
  // One heading over every provider's pending decisions: each provider's
  // reviews report how many they show.
  const [decisionCounts, setDecisionCounts] = useState<Record<string, number>>({});
  const pendingDecisions = providers.some((provider) => (decisionCounts[provider.id] ?? 0) > 0);
  const decisionsHeadingId = useId();
  const compactList = entityKind === 'studio' || compactProviders;
  const studioHint =
    entityKind === 'scene' && !isFilm && studioNames.length === 0
      ? sceneEvidenceQuery.data?.studioHints[0]
      : undefined;

  return (
    <section aria-labelledby={`metadata-refresh-${entityKind}`}>
      {entityKind === 'performer' && showPortraitPicker && (
        <PerformerPhotoPicker libraryId={libraryId} performerId={entityId} />
      )}
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1">
          <h3 id={`metadata-refresh-${entityKind}`} className="text-sm font-medium text-pearl-200">
            {t`Metadata providers`}
          </h3>
          {entityKind === 'scene' && (
            <section
              aria-label={t`Fingerprint`}
              className={`inline-flex items-center gap-1.5 rounded border px-2 py-0.5 text-xs font-medium ${
                fingerprintState === 'ready' ? 'border-emerald-700/60' : 'border-noir-600'
              }`}
            >
              <span className="text-pearl-400">{t`Fingerprint`}</span>
              <span
                className={fingerprintState === 'ready' ? 'text-emerald-300' : 'text-pearl-200'}
              >
                {sceneEvidenceQuery.isLoading
                  ? t`Checking…`
                  : sceneEvidenceQuery.isError
                    ? t`Status unavailable`
                    : fingerprintMutation.isPending
                      ? t`Running`
                      : processingStateLabel(fingerprintState)}
              </span>
            </section>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {entityKind === 'scene' && (
            <button
              type="button"
              disabled={fingerprintMutation.isPending}
              onClick={() => fingerprintMutation.mutate()}
              className="inline-flex min-h-[44px] items-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
            >
              <ArrowPathIcon
                className={`h-4 w-4 ${fingerprintMutation.isPending ? 'motion-allowed:animate-spin' : ''}`}
                aria-hidden="true"
              />
              {fingerprintMutation.isPending ? t`Fingerprinting…` : t`Force fingerprint`}
            </button>
          )}
          {providers.length > 0 && (
            <button
              type="button"
              disabled={providersQuery.isLoading || refreshMutation.isPending}
              onClick={() => refreshMutation.mutate()}
              className="inline-flex min-h-[44px] items-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-700 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
            >
              <ArrowPathIcon
                className={`h-4 w-4 ${refreshMutation.isPending ? 'motion-allowed:animate-spin' : ''}`}
                aria-hidden="true"
              />
              {entityKind === 'scene' ? t`Refresh metadata` : t`Refresh`}
            </button>
          )}
        </div>
      </div>
      {entityKind === 'scene' && sceneEvidenceQuery.isError && (
        <button
          type="button"
          onClick={() => sceneEvidenceQuery.refetch()}
          className="mt-2 min-h-[44px] text-sm text-pearl-300 underline focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          {t`Fingerprint status could not be loaded. Try again.`}
        </button>
      )}
      {entityKind === 'scene' &&
        !fingerprintMutation.isPending &&
        (fingerprintMutation.isError || fingerprintState === 'failed') && (
          <p role="alert" className="mt-2 text-sm text-crimson-300">
            {t`Fingerprint failed: ${fingerprintFailureReason}`}
          </p>
        )}
      {(sceneFolderPaths.length > 0 || studioHint) && (
        <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-3">
          {sceneFolderPaths.length > 0 && (
            <ul aria-label={t`File paths`} className="min-w-0 max-w-full">
              {sceneFolderPaths.map((folderPath) => (
                <FolderPathLine key={folderPath} path={folderPath} />
              ))}
            </ul>
          )}
          {studioHint && (
            <span className="inline-block max-w-full truncate rounded border border-noir-600 px-2 py-0.5 text-xs text-pearl-300">
              {t`Studio from folder: ${studioHint}`}
            </span>
          )}
        </div>
      )}

      {providersQuery.isLoading ? (
        <p role="status" className="mt-3 text-sm text-pearl-500">{t`Loading`}</p>
      ) : providersQuery.isError ? (
        <button
          type="button"
          onClick={() => providersQuery.refetch()}
          className="mt-3 min-h-[40px] text-sm text-pearl-300 underline"
        >
          {t`Try again`}
        </button>
      ) : providers.length === 0 ? (
        <p className="mt-3 text-sm text-pearl-500">{t`No providers connected yet.`}</p>
      ) : (
        <div
          className={
            compactList
              ? 'mt-3 min-w-0 divide-y divide-noir-700 border-y border-noir-700'
              : 'mt-3 grid min-w-0 grid-cols-1 items-start gap-3 md:grid-cols-2'
          }
        >
          {providers.map((provider) => (
            <ProviderMatchRow
              key={provider.id}
              libraryId={libraryId}
              entityId={entityId}
              entityName={entityName}
              searchSuggestion={
                entityKind === 'scene'
                  ? sceneProviderSearchSuggestion(sceneEvidenceQuery.data, entityName)
                  : undefined
              }
              pathStashDbIds={
                entityKind === 'scene' ? sceneEvidenceQuery.data?.pathStashDbIds : undefined
              }
              provider={provider}
              workflow={workflow}
              imagesAllowed={imagesAllowed}
              refreshing={refreshMutation.isPending}
              refreshProblem={refreshMutation.data?.problems.find(
                (problem) => problem.providerId === provider.id
              )}
              refreshOutcome={refreshMutation.data?.outcomes[provider.id]}
              compact={compactList}
              savedAliases={uniqueProviderAliases(
                withRetiredMarks(aliasDetails ?? externalAliases, externalAliases).filter((alias) =>
                  providerAliasNamespaces(provider, entityKind).has(alias.namespace)
                )
              )}
              aliasDetailsIncomplete={aliasDetailsIncomplete}
            />
          ))}
        </div>
      )}

      {entityKind === 'scene' && (
        <section
          aria-labelledby={pendingDecisions ? decisionsHeadingId : undefined}
          className={pendingDecisions ? 'mt-4' : undefined}
        >
          {pendingDecisions && (
            <h4 id={decisionsHeadingId} className="text-sm font-medium text-pearl-200">
              {t`Needs your decision`}
            </h4>
          )}
          {providers.map((provider) => (
            <SceneLinkReviews
              key={provider.id}
              libraryId={libraryId}
              sceneId={entityId}
              provider={provider}
              onPendingCount={(count) =>
                setDecisionCounts((current) =>
                  current[provider.id] === count ? current : { ...current, [provider.id]: count }
                )
              }
            />
          ))}
        </section>
      )}

      {entityKind !== 'scene' &&
        providers.map((provider) => (
          <EntityMergeReviews
            key={provider.id}
            libraryId={libraryId}
            entityId={entityId}
            entityName={entityName}
            provider={provider}
          />
        ))}

      {entityKind === 'scene' && sceneEvidenceQuery.data && (
        <details className="mt-3 text-sm text-pearl-400">
          <summary className="min-h-[44px] cursor-pointer py-2 text-pearl-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400">
            {t`Processing details`}
            {Object.values(sceneEvidenceQuery.data.processing ?? {}).some(
              (stage) => stage.state === 'failed'
            ) && <span className="ms-3 text-amber-300">{t`Needs attention`}</span>}
          </summary>
          <div className="space-y-2 pb-3">
            {fingerprintLabels.length > 0 && <p>{fingerprintLabels.join(', ')}</p>}
            {studioNames.length > 0 ? (
              <p>{t`Studio attached: ${studioNames.join(', ')}`}</p>
            ) : studioHint ? (
              <p>{t`Folder suggests: ${sceneEvidenceQuery.data.studioHints[0]}`}</p>
            ) : null}
            {sceneEvidenceQuery.data.processing && (
              <dl className="divide-y divide-noir-700">
                {Object.entries(sceneEvidenceQuery.data.processing).map(([key, stage]) => (
                  <div key={key} className="py-2">
                    <dt className="flex flex-wrap justify-between gap-2 text-pearl-200">
                      <span>
                        {
                          (
                            {
                              file: t`Video file`,
                              fingerprint: t`Fingerprint`,
                              metadata: t`Provider metadata`,
                              artwork: t`Cover image`,
                            } as Record<string, string>
                          )[key]
                        }
                      </span>
                      <span>{processingStateLabel(stage.state)}</span>
                    </dt>
                    <dd className="mt-1">{stage.message}</dd>
                  </div>
                ))}
              </dl>
            )}
            {sceneEvidenceQuery.data.processing?.artwork.state === 'failed' &&
              sceneEvidenceQuery.data.processing.artwork.assetId && (
                <button
                  type="button"
                  disabled={artworkRetryMutation.isPending}
                  onClick={() => artworkRetryMutation.mutate()}
                  className="min-h-[44px] text-pearl-200 underline focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
                >
                  {artworkRetryMutation.isPending ? t`Retrying artwork…` : t`Retry artwork`}
                </button>
              )}
            {artworkRetryMutation.isError && (
              <p role="alert" className="text-crimson-300">
                {t`Artwork could not be generated. Check Activity for details.`}
              </p>
            )}
          </div>
        </details>
      )}

      {/* Each row says what happened to its provider; this only counts them. */}
      {refreshMutation.isSuccess && refreshMutation.data.problems.length > 0 ? (
        <p role="alert" className="mt-3 text-sm text-amber-300">
          {plural(refreshMutation.data.problems.length, {
            one: "# provider couldn't refresh.",
            other: "# providers couldn't refresh.",
          })}
        </p>
      ) : refreshMutation.isSuccess &&
        Object.values(refreshMutation.data.outcomes).length > 0 &&
        Object.values(refreshMutation.data.outcomes).every((code) => code === 'matched') ? (
        // Only an import is claimed; a provider that found nothing says so on its row.
        <p role="status" className="mt-3 inline-flex items-center gap-2 text-sm text-emerald-300">
          <CheckCircleIcon className="h-4 w-4" aria-hidden="true" />
          {t`Refresh finished.`}
        </p>
      ) : null}
      {refreshMutation.isError && refreshMutation.error.name !== 'AbortError' && (
        <p role="alert" className="mt-3 text-sm text-crimson-300">{t`Try again`}</p>
      )}
    </section>
  );
};

/** The quiet line naming a provider's retired IDs, with one named provider placeholder. */
const RetiredProviderIDs: React.FC<{ count: number; providerName: string }> = ({
  count,
  providerName,
}) =>
  plural(count, {
    one: `Also: # retired ${providerName} ID, merged on ${providerName}`,
    other: `Also: # retired ${providerName} IDs, merged on ${providerName}`,
  });

export default EntityMetadataRefresh;
