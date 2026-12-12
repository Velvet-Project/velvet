import type { QueryClient } from '@tanstack/react-query';

import { configService } from '../../config/runtime';
import {
  canonicalSceneBrowseRequest,
  canonicalScenesQueryOptions,
  requestedSceneBrowseLibrary,
} from '../../modules/browse/canonicalSceneBrowseQuery';
import { getInitialVisualSettings } from '../settings/settingsPersistence';
import { readViewingHistory } from '../../modules/user-data/viewingHistory';
import { hasAdminAccess } from '../admin/access';
import { sessionAuthQueryOptions, type SessionUser } from '../query/sessionAuthQueryOptions';
import {
  canonicalSceneQueryOptions,
  isCanonicalSceneId,
  sceneIdentityQueryOptions,
  sceneRelationshipKinds,
  sceneRelationshipsQueryOptions,
} from '../velvet/canonicalSceneQueries';
import { librariesQueryOptions, browseLibraryId } from '../velvet/librarySelection';
import { prefetchPlaybackPlayer } from '../../components/playerChunks';

// Route loaders only warm the TanStack Query cache, through the same query options the pages
// render with and the generated-SDK wrappers. They never fail a navigation: a read that fails
// here is left to the page, which shows its own loading and error states.

/**
 * The signed-in viewer, or null when signed out. Reuses the session the app already loaded
 * (or is loading); with authentication disabled every viewer is the local administrator,
 * as SessionAuthProvider reports.
 */
const routeViewer = async (queryClient: QueryClient): Promise<SessionUser | null> => {
  if (configService.getConfigSync().VITE_DISABLE_AUTH === 'true') {
    return { id: 'dev-user', email: 'local@localhost', name: 'Local User', authDisabled: true };
  }
  return queryClient.ensureQueryData(sessionAuthQueryOptions());
};

/** Loads the first Scenes page the way CanonicalScenes reads it. */
export const loadScenesRoute = async (
  queryClient: QueryClient,
  search: Record<string, unknown>
): Promise<void> => {
  try {
    const viewer = await routeViewer(queryClient);
    if (!viewer) return;
    const libraries = await queryClient.ensureQueryData(librariesQueryOptions());
    const libraryId = browseLibraryId(
      libraries,
      search.contentType,
      requestedSceneBrowseLibrary(search)
    );
    const visualSettings = getInitialVisualSettings();
    const request = canonicalSceneBrowseRequest(search, {
      isAdmin: hasAdminAccess(viewer),
      vrFilter: visualSettings.vrFilter || 'all',
      contentCategory: visualSettings.contentCategory,
      excludedEntities: visualSettings.excludedEntities,
      watchedSceneVisibility: visualSettings.watchedSceneVisibility,
      viewedSceneIds: readViewingHistory().map((entry) => entry.id),
    });
    const options = canonicalScenesQueryOptions(libraryId, request);
    if (!options.enabled) return;
    await queryClient.ensureInfiniteQueryData(options);
  } catch {
    // The page reads the same queries and reports the failure itself.
  }
};

/** Starts the scene and its relationship reads together, the way CanonicalSceneDetail reads them. */
export const loadSceneRoute = async (queryClient: QueryClient, requestedId: string) => {
  try {
    if (!requestedId) return;
    const viewer = await routeViewer(queryClient);
    if (!viewer) return;
    // The scene page plays at once: its player code loads with the scene, on intent preload too.
    prefetchPlaybackPlayer();
    const sceneId = isCanonicalSceneId(requestedId)
      ? requestedId
      : await queryClient.ensureQueryData(sceneIdentityQueryOptions(requestedId));
    await Promise.all([
      queryClient.prefetchQuery(canonicalSceneQueryOptions(sceneId)),
      ...sceneRelationshipKinds.map((kind) =>
        queryClient.prefetchQuery(sceneRelationshipsQueryOptions(sceneId, kind))
      ),
    ]);
  } catch {
    // The page resolves the alias itself and reports the failure.
  }
};
