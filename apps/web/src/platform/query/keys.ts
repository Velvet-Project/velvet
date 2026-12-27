import { accountListKey, currentAccountKey, type AccountKey } from './accountQueries';

export type QueryKeyPrimitive = string | number | boolean | null | undefined;

export type QueryKeyValue =
  QueryKeyPrimitive | readonly QueryKeyValue[] | { readonly [key: string]: QueryKeyValue };

const createScopedKey = <const TScope extends string, const TParams extends QueryKeyValue>(
  scope: TScope,
  params: TParams
) => [scope, params] as const;

export const queryKeys = {
  mailDirectory: (kind: string, query: string, video?: string, blocked: object = {}) =>
    [
      ...accountListKey(['velvet', 'mail-directory'], currentAccountKey()),
      kind,
      query,
      video,
      blocked,
    ] as const,
  recommendationFeedback: (account: AccountKey) =>
    accountListKey(['velvet', 'recommendation-feedback'], account),
  recommendationCandidates: (
    libraryId: string,
    video: string,
    seed: string,
    account: AccountKey,
    personalized: boolean,
    category = 'all',
    page?: 'more'
  ) =>
    [
      ...accountListKey(['velvet', 'recommendation-candidates'], account),
      personalized,
      libraryId,
      video,
      seed,
      category,
      ...(page ? [page] : []),
    ] as const,
  relatedScenes: (libraryId: string, sceneId: string, limit: number) =>
    ['velvet', 'related-scenes', libraryId, sceneId, limit] as const,
  processingMonitor: () => ['admin', 'processing-monitor'] as const,
  serverIdentity: () => ['admin', 'server-identity'] as const,
  gpuQuarantine: (decision?: string) =>
    decision
      ? (['admin', 'gpu-quarantine', decision] as const)
      : (['admin', 'gpu-quarantine'] as const),
  sceneCardTimeline: (url: string) => ['velvet', 'scene-card-timeline', url] as const,
  userDataStatus: () => ['velvet', 'user-data-status'] as const,
  serverName: () => ['velvet', 'server-name'] as const,
  userDataActivation: () => ['velvet', 'user-data-activation'] as const,
  releaseFollowing: (account: AccountKey) =>
    accountListKey(['velvet', 'release-following'], account),
  /** Prefixes of every account's queries of one user-data category (a clear refreshes them). */
  releaseFollowingRoot: () => ['velvet', 'release-following'] as const,
  recommendationFeedbackRoot: () => ['velvet', 'recommendation-feedback'] as const,
  recommendationCandidatesRoot: () => ['velvet', 'recommendation-candidates'] as const,
  sceneWatchedRoot: () => ['velvet', 'scene-watched'] as const,
  sceneWatched: (sceneId: string, account: { subject: string | null; epoch: number }) =>
    ['velvet', 'scene-watched', 'list', account.subject, account.epoch, sceneId] as const,
  sceneResumeRoot: () => ['velvet', 'scene-resume'] as const,
  playlistContinuationRoot: () => ['velvet', 'playlist-continuation'] as const,
  playlistRoot: () => ['playlist'] as const,
  sceneSubtitles: (libraryId: string, sceneId: string) =>
    ['velvet', 'subtitles', libraryId, sceneId] as const,
  userDataCapability: () => ['velvet', 'user-data-capability'] as const,
  pluginSources: () => ['admin', 'plugin-sources'] as const,
  availablePlugins: () => ['admin', 'available-plugins'] as const,
  installedPlugins: () => ['admin', 'installed-plugins'] as const,
  pluginSetup: () => ['admin', 'plugin-setup'] as const,
  enabledClientPlugins: () => ['admin', 'client-plugins'] as const,
  sceneMatchEvidence: (libraryId: string, sceneId: string) =>
    ['velvet', 'scene-match-evidence', libraryId, sceneId] as const,
  reviewInbox: (libraryId: string) => ['velvet', 'review-inbox', libraryId] as const,
  historySceneSummariesRoot: () => ['velvet', 'history-scene-summaries'] as const,
  historySceneSummaries: (account: AccountKey, ids: readonly string[]) =>
    [...accountListKey(['velvet', 'history-scene-summaries'], account), ids] as const,
  canonicalSceneDetailsRoot: () => ['velvet', 'scene'] as const,
  canonicalScene: (sceneId: string) => [...queryKeys.canonicalSceneDetailsRoot(), sceneId] as const,
  sceneMarkers: (sceneId: string) => ['velvet', 'scene-markers', sceneId] as const,
  sceneResume: (account: AccountKey, libraryId: string, sceneId: string) =>
    [...accountListKey(['velvet', 'scene-resume'], account), libraryId, sceneId] as const,
  canonicalSceneRelationships: (sceneId: string, kind: string) =>
    ['velvet', 'scene', sceneId, 'relationships', kind] as const,
  /** Prefix of every catalog query, used to search cached lists for a scene. */
  velvetRoot: () => ['velvet'] as const,
  sceneIdentity: (requestedId: string) => ['velvet', 'scene-identity', requestedId] as const,
  sceneFiles: (sceneId: string) => ['velvet', 'scene-files', sceneId] as const,
  sceneRecommendations: (sceneId: string, kind: string, targetId: string) =>
    ['velvet', 'scene', sceneId, 'recommendations', kind, targetId] as const,
  timedActionCandidates: (libraryId: string | undefined) =>
    ['velvet', 'timed-action-candidates', libraryId] as const,
  provisionalTitles: (
    libraryId: string,
    epoch: number,
    kind: string,
    search: string,
    cursor?: string
  ) => ['velvet', 'provisional-titles', libraryId, epoch, kind, search, cursor] as const,
  provisionalPlayback: (
    libraryId: string,
    epoch: number,
    titleId: string | undefined,
    attempt: number
  ) => ['velvet', 'provisional-play', libraryId, epoch, titleId, attempt] as const,
  /** Prefix of every canonical scene list (the Scenes page). */
  canonicalScenesRoot: () => ['velvet', 'scenes'] as const,
  canonicalScenes: <const TOptions>(
    libraryId: string,
    query: string | undefined,
    options: TOptions
  ) => ['velvet', 'scenes', libraryId, query, options] as const,
  /** The card artwork a scene id resolves to (shared by rails and grids). */
  homepageScenesRoot: () => ['velvet', 'homepage-scenes'] as const,
  homepageFilms: (libraryId: string, video: string, category: string) =>
    ['velvet', 'homepage-scenes', libraryId, video, category, 'film'] as const,
  homepageScenes: (libraryId: string, video: string, category = 'all') =>
    ['velvet', 'homepage-scenes', libraryId, video, category] as const,
  /** Home's performer row, by sort, content category and VR choice ('all' for none). */
  homepagePerformers: (sort?: string, category = 'all', video = 'all', libraryId = '') =>
    sort
      ? (['velvet', 'homepage-performers', sort, category, video, libraryId] as const)
      : (['velvet', 'homepage-performers'] as const),
  playlistContinuation: (
    account: AccountKey,
    playlistId: string | undefined,
    sceneIds: readonly string[]
  ) =>
    [
      ...accountListKey(['velvet', 'playlist-continuation'], account),
      playlistId,
      sceneIds,
    ] as const,
  playbackTargets: (viewerId: string | undefined) =>
    ['velvet', 'playback-targets', viewerId] as const,
  clientAppsAll: () => ['web', 'client-apps'] as const,
  clientApps: (viewerId: string | undefined) => ['web', 'client-apps', viewerId] as const,
  externalPlayback: (viewerId: string | undefined) =>
    ['velvet', 'external-playback', viewerId] as const,
  scenes: <const TParams extends QueryKeyValue>(params: TParams) =>
    createScopedKey('scenes', params),
  // Each view stores its own shape of scene data, so the view is part of the key.
  scene: (params: { id: string; view: string }) => createScopedKey('scene', params),
  performer: (id: string) => ['performer', id] as const,
  performers: <const TParams extends QueryKeyValue>(params: TParams) =>
    createScopedKey('performers', params),
  performersRoot: () => ['performers'] as const,
  studios: <const TParams extends QueryKeyValue>(params: TParams) =>
    createScopedKey('studios', params),
  studiosRoot: () => ['studios'] as const,
  scenesRoot: () => ['scenes'] as const,
  tags: <const TParams extends QueryKeyValue>(params: TParams) => createScopedKey('tags', params),
  galleries: <const TParams extends QueryKeyValue>(params: TParams) =>
    createScopedKey('galleries', params),
  images: <const TParams extends QueryKeyValue>(params: TParams) =>
    createScopedKey('images', params),
  version: () => ['version'] as const,
  session: () => ['session'] as const,
  deviceTokens: () => ['device-tokens'] as const,
  adminDeviceCredentials: () => ['admin', 'device-credentials'] as const,
  vrTags: () => ['vr-tags'] as const,
  jellyfinStats: () => ['jellyfin-stats'] as const,
  jellyfinScene: <const TParams extends QueryKeyValue>(params: TParams) =>
    createScopedKey('jellyfin-scene', params),
  jellyfinRelatedScenes: <const TParams extends QueryKeyValue>(params: TParams) =>
    createScopedKey('jellyfin-related-scenes', params),
  playlists: () => ['playlists'] as const,
  playlistList: (account: AccountKey) => accountListKey(['playlists'], account),
  playlistFolders: (account: AccountKey) =>
    [...accountListKey(['playlists'], account), 'folders'] as const,
  /** Saved searches and clips: every account's lists, by root. */
  savedSearchesRoot: () => ['saved-searches'] as const,
  savedSearchesAvailable: () => ['saved-searches', 'available'] as const,
  searchSavedSearchesAvailable: () => ['saved-searches', 'search-page-available'] as const,
  clipsRoot: () => ['clips'] as const,
  clipsAvailable: () => ['clips', 'available'] as const,
  playlist: (id: string, account: AccountKey = currentAccountKey()) =>
    [...accountListKey(['playlist'], account), id] as const,
  // `core` is the only source: TV mode reads Core or this browser too. The unused
  // `_userId` keeps existing callers' argument order.
  continueWatching: (source: 'core', _userId?: string, account = currentAccountKey()) =>
    accountListKey(['continue-watching', source], account),
  /** Every account's Continue rail for a source. */
  continueWatchingForSource: (source: 'core') => ['continue-watching', source] as const,
  playbackProgress: (source: 'core', _userId?: string, account = currentAccountKey()) =>
    accountListKey(['playback-progress', source], account),
  /** Every account's playback progress for a source. */
  playbackProgressForSource: (source: 'core') => ['playback-progress', source] as const,
  search: (entity: string, term: string) => ['search', entity, term] as const,
  /** Typeahead suggestions for one debounced query, viewer scope and default library. */
  searchSuggestions: (query: string, scope: object, libraryId: string) =>
    ['search', 'suggestions', query, scope, libraryId] as const,
  pluginAvailability: () => ['plugin-availability'] as const,
  // One library list for browse and admin views; see platform/velvet/librarySelection.
  catalogVisibilityRoot: (library: string) => ['velvet', 'catalog-visibility', library] as const,
  catalogVisibility: (library: string, viewer: string) =>
    [...queryKeys.catalogVisibilityRoot(library), viewer] as const,
  libraries: () => ['velvet', 'libraries'] as const,
  sourceTagChoices: (libraryId: string, term: string) =>
    ['admin', 'libraries', libraryId, 'source-tag-choices', term] as const,
  sourceConflicts: (libraryId: string) =>
    ['admin', 'libraries', libraryId, 'source-conflicts'] as const,
  sourceTypeTitles: (libraryId: string, contentType: 'conflict' | 'unclassified') =>
    [...queryKeys.sourceConflicts(libraryId), contentType] as const,
  conflictLocations: (sceneId: string) => ['admin', 'source-conflict-locations', sceneId] as const,
  sourceTypeReview: (libraryId: string) =>
    ['admin', 'libraries', libraryId, 'sources', 'classification'] as const,
  librarySources: (libraryId: string) => ['admin', 'libraries', libraryId, 'sources'] as const,
  libraryScans: (libraryId: string) => ['admin', 'libraries', libraryId, 'scans'] as const,
  libraryProcessing: (libraryId: string) =>
    ['admin', 'libraries', libraryId, 'processing'] as const,
  libraryFingerprints: (libraryId: string) =>
    ['admin', 'libraries', libraryId, 'fingerprints'] as const,
  operationalJobs: (libraryId: string, status: string, type: string) =>
    ['admin', 'operational-jobs', libraryId, status, type] as const,
  operationalJobsRoot: () => ['admin', 'operational-jobs'] as const,
  operationalJob: (libraryId: string, jobId: string) =>
    ['admin', 'operational-job', libraryId, jobId] as const,
  operationalJobEvents: (libraryId: string, jobId: string, after: number) =>
    ['admin', 'operational-job-events', libraryId, jobId, after] as const,
  catalogEntityById: (entityId: string | undefined) =>
    ['velvet', 'entity-by-id', entityId] as const,
  catalogEntity: (libraryId: string, entityId: string | undefined) =>
    ['velvet', 'entity', libraryId, entityId] as const,
  catalogEntityAlias: (libraryId: string, alias: string) =>
    ['velvet', 'entity-alias', libraryId, alias] as const,
  entityScenes: (
    libraryId: string,
    kind: string,
    entityId: string | undefined,
    video: string,
    contentType: 'scene' | 'film' | 'all' = 'all',
    /** What the viewer blocked, which the read leaves out. */
    blocks: object = {}
  ) => ['velvet', 'entity-scenes', libraryId, kind, entityId, video, contentType, blocks] as const,
  entityRecommendations: (
    libraryId: string,
    performerId: string,
    video: string,
    category = 'all'
  ) => ['velvet', 'entity-recommendations', libraryId, performerId, video, category] as const,
  entityGalleries: (libraryId: string, entityId: string | undefined) =>
    ['velvet', 'entity-galleries', libraryId, entityId] as const,
  /** `blocks` is what the viewer blocked, which the read leaves out. */
  entityGalleryList: (libraryId: string, entityId: string | undefined, blocks: object) =>
    [...queryKeys.entityGalleries(libraryId, entityId), blocks] as const,
  entityMergeSearch: (libraryId: string, kind: string, query: string) =>
    ['velvet', 'entity-merge-search', libraryId, kind, query] as const,
  entityMerges: (libraryId: string, entityId: string) =>
    ['velvet', 'entity-merges', libraryId, entityId] as const,
  entityMergeCheck: (libraryId: string, destinationId: string, sourceId: string) =>
    ['velvet', 'entity-merge-check', libraryId, destinationId, sourceId] as const,
  /** Prefix of a library's possible-same-performer lists and count. */
  performerProposalsRoot: (libraryId: string) =>
    ['velvet', 'performer-proposals', libraryId] as const,
  performerProposals: (libraryId: string, status: string, reasons: string) =>
    ['velvet', 'performer-proposals', libraryId, 'list', status, reasons] as const,
  performerProposalCount: (libraryId: string) =>
    ['velvet', 'performer-proposals', libraryId, 'count'] as const,
  entitySplits: (libraryId: string, entityId: string) =>
    ['velvet', 'entity-splits', libraryId, entityId] as const,
  /** Prefix of every scene's linking reviews in a library. */
  sceneLinkReviewsRoot: (libraryId: string) => ['velvet', 'scene-link-reviews', libraryId] as const,
  sceneLinkReviews: (libraryId: string, providerId: string, sceneId: string) =>
    ['velvet', 'scene-link-reviews', libraryId, providerId, sceneId] as const,
  metadataMatchCandidates: (libraryId: string, providerId: string, entityId: string) =>
    ['velvet', 'metadata-match-candidates', libraryId, providerId, entityId] as const,
  providerPortraits: (libraryId: string, performerId: string) =>
    ['velvet', 'provider-portraits', libraryId, performerId] as const,

  // Velvet catalog browse surfaces (images, galleries, entity directories, catalog search); see
  // modules/browse/catalogBrowseRouteState and modules/browse/catalogCollection.
  // `blocks` is what the viewer blocked, which the read leaves out.
  catalogImages: (libraryId: string) => ['velvet', 'images', libraryId] as const,
  catalogImageList: (libraryId: string, blocks: object) =>
    [...queryKeys.catalogImages(libraryId), blocks] as const,
  catalogImageForLibrary: (libraryId: string) => ['velvet', 'image', libraryId] as const,
  catalogImage: (libraryId: string, imageId: string, blocks: object) =>
    ['velvet', 'image', libraryId, imageId, blocks] as const,
  catalogGalleriesForLibrary: (libraryId: string) => ['velvet', 'galleries', libraryId] as const,
  catalogGalleries: (libraryId: string, entityId: string, blocks: object) =>
    ['velvet', 'galleries', libraryId, entityId, 'v2', blocks] as const,
  catalogGalleryForLibrary: (libraryId: string) => ['velvet', 'gallery', libraryId] as const,
  catalogGallery: (libraryId: string, galleryId: string | null, blocks: object) =>
    ['velvet', 'gallery', libraryId, galleryId, blocks] as const,
  entityDirectory: (libraryId: string, kind: string) =>
    ['velvet', 'entity-directory', libraryId, kind] as const,
  entityDirectoryFiltered: (libraryId: string, kind: string, filters: object) =>
    [...queryKeys.entityDirectory(libraryId, kind), filters] as const,
  /**
   * A summary-row search or page of a directory. Under entityDirectory, so a catalog
   * write that refreshes the directory refreshes these too; never persisted.
   */
  entityDirectorySummary: (libraryId: string, kind: string, request: object) =>
    [...queryKeys.entityDirectory(libraryId, kind), 'summary', request] as const,
  /** Admin provider-match view of a directory, paged from the server instead of cached A–Z. */
  entityProviderMatch: (
    libraryId: string,
    kind: string,
    organization: string | undefined,
    query: string
  ) =>
    [...queryKeys.entityDirectory(libraryId, kind), 'provider-match', organization, query] as const,
  /** Every featured-categories read of a library; a curation save refreshes them all. */
  featuredCategoriesForLibrary: (libraryId: string) =>
    ['velvet', 'featured-categories', libraryId] as const,
  featuredCategories: (libraryId: string, category: string | undefined) =>
    [...queryKeys.featuredCategoriesForLibrary(libraryId), category ?? 'all'] as const,
  featuredCategoryCuration: (libraryId: string) =>
    [...queryKeys.featuredCategoriesForLibrary(libraryId), 'curation'] as const,
  featuredCategoryStatus: (libraryId: string) =>
    [...queryKeys.featuredCategoriesForLibrary(libraryId), 'status'] as const,
  catalogDiscovery: (libraryId: string, request: object) =>
    ['velvet', 'catalog-discovery', libraryId, request] as const,
  catalogStatistics: (libraryId: string) => ['velvet', 'catalog-statistics', libraryId] as const,

  // Admin area reads. Each area module in platform/admin/*Queries.ts owns which of these a
  // mutation refreshes; pages never build or invalidate admin keys themselves.
  sourceDirectories: (path: string | undefined) =>
    ['admin', 'source-directories', path ?? 'root'] as const,
  adminCatalogEntitiesRoot: (libraryId?: string) =>
    libraryId
      ? (['admin', 'catalog-entities', libraryId] as const)
      : (['admin', 'catalog-entities'] as const),
  adminCatalogEntities: (libraryId: string, kind: string) =>
    ['admin', 'catalog-entities', libraryId, kind] as const,
  adminCatalogEntity: (libraryId: string, entityId: string | null) =>
    ['admin', 'catalog-entity', libraryId, entityId] as const,
  dedupeCandidatesRoot: () => ['admin', 'dedupe-candidates'] as const,
  dedupeCandidates: (libraryId: string, status: string) =>
    ['admin', 'dedupe-candidates', libraryId, status] as const,
  dedupeDecisionsRoot: () => ['admin', 'dedupe-decisions'] as const,
  dedupeDecisions: (libraryId: string, candidateId: string) =>
    ['admin', 'dedupe-decisions', libraryId, candidateId] as const,
  generatedAssetsRoot: () => ['admin', 'generated-assets'] as const,
  generatedAssets: (libraryId: string, status: string) =>
    ['admin', 'generated-assets', libraryId, status] as const,
  generatedAsset: (libraryId: string, assetId: string) =>
    ['admin', 'generated-assets', libraryId, assetId, 'detail'] as const,
  mediaCapabilities: () => ['admin', 'media-capabilities'] as const,
  mediaDevices: () => ['admin', 'media-devices'] as const,
  catalogArtworkRoot: () => ['admin', 'catalog-artwork'] as const,
  catalogArtwork: (target: {
    libraryId: string;
    targetKind: string;
    targetId: string;
    role: string;
  }) =>
    [
      'admin',
      'catalog-artwork',
      target.libraryId,
      target.targetKind,
      target.targetId,
      target.role,
    ] as const,
  storageFiles: (libraryId: string) => ['admin', 'storage-files', libraryId] as const,
  metadataProvidersRoot: () => ['admin', 'metadata-providers'] as const,
  metadataProviders: (libraryId: string) => ['admin', 'metadata-providers', libraryId] as const,
  metadataProviderEvents: (libraryId: string, providerId: string) =>
    ['admin', 'metadata-provider-events', libraryId, providerId] as const,
  metadataProviderBacklog: (libraryId: string) =>
    ['admin', 'metadata-provider-backlog', libraryId] as const,
  metadataProviderCredential: (libraryId: string, providerId: string) =>
    ['admin', 'metadata-provider-credential', libraryId, providerId] as const,
  metadataEntityEvents: (libraryId: string, providerId: string, entityId: string) =>
    ['admin', 'metadata-entity-events', libraryId, providerId, entityId] as const,
  metadataComparison: (libraryId: string, entityId: string, field: string) =>
    ['admin', 'metadata-comparison', libraryId, entityId, field] as const,
  reviewInboxScenes: (libraryId: string, filter: string) =>
    ['velvet', 'review-inbox', libraryId, filter] as const,
  clientPolicyRoot: () => ['client-policy'] as const,
  clientPolicyScopes: () => ['client-policy', 'scopes'] as const,
  clientPolicyPreview: (deviceClass: string) => ['client-policy', 'preview', deviceClass] as const,
  clientPolicyEffective: (deviceClass: string, libraryId: string, subject?: string | null) =>
    ['client-policy', 'effective', deviceClass, libraryId, ...(subject ? [subject] : [])] as const,
  componentHealth: () => ['admin', 'component-health'] as const,
  authorizationAudit: () => ['admin', 'authorization-audit'] as const,
  pluginRetirement: () => ['admin', 'plugin-retirement'] as const,
  performanceJourneys: (window: string) => ['admin', 'performance', 'journeys', window] as const,
  playbackStartup: () => ['admin', 'performance', 'playback-startup'] as const,
  playbackDelivery: () => ['admin', 'performance', 'playback-delivery'] as const,
  /**
   * Problem reports: never persisted (no PERSISTED_QUERY_SCOPES entry), and keyed by
   * the account and its epoch under these roots (accountListKey), so no answer outlives the
   * account it was read for.
   */
  ownProblemReportsRoot: () => ['velvet', 'problem-reports', 'own'] as const,
  adminProblemReportsRoot: () => ['admin', 'problem-reports'] as const,
  /** The administrator's report pages, one report, one of its parts, for one account epoch. */
  adminProblemReportPages: (subject: string | null, epoch: number) =>
    ['admin', 'problem-reports', 'list', subject, epoch, 'pages'] as const,
  adminProblemReport: (subject: string | null, epoch: number, reportId: string) =>
    ['admin', 'problem-reports', 'list', subject, epoch, 'report', reportId] as const,
  adminProblemReportPart: (subject: string | null, epoch: number, reportId: string, part: string) =>
    ['admin', 'problem-reports', 'list', subject, epoch, 'report', reportId, 'part', part] as const,
  peopleIdentificationRoot: () => ['people-identification'] as const,
  peopleInstallation: () => ['people-identification', 'installation'] as const,
  peopleStatus: () => ['people-identification', 'status'] as const,
  peopleClusters: () => ['people-identification', 'clusters'] as const,
  peopleEvidence: () => ['people-identification', 'evidence'] as const,
  peopleReviews: () => ['people-identification', 'reviews'] as const,
  peopleProposals: (libraryId: string) =>
    ['people-identification', 'proposals', libraryId] as const,
  peoplePortraits: (libraryId: string) =>
    ['people-identification', 'portraits', libraryId] as const,
  peopleJobs: (libraryId: string) => ['people-identification', 'jobs', libraryId] as const,
};

/** Every problem-report query lives under one of these; all are dropped on an account change. */
export const PROBLEM_REPORT_QUERY_ROOTS = [
  ['velvet', 'problem-reports'],
  ['admin', 'problem-reports'],
] as const;

/** User-data queries held by the shared client and retired with the account. */
export const ACCOUNT_DATA_QUERY_ROOTS = [
  queryKeys.userDataStatus(),
  queryKeys.userDataCapability(),
  queryKeys.userDataActivation(),
  queryKeys.playlists(),
  queryKeys.playlistRoot(),
  queryKeys.playlistContinuationRoot(),
  queryKeys.sceneResumeRoot(),
  queryKeys.sceneWatchedRoot(),
  queryKeys.historySceneSummariesRoot(),
  queryKeys.recommendationFeedbackRoot(),
  queryKeys.recommendationCandidatesRoot(),
  queryKeys.releaseFollowingRoot(),
  queryKeys.continueWatchingForSource('core'),
  queryKeys.playbackProgressForSource('core'),
];
