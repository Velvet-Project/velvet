package httpapi

import (
	"net/http"
	"net/http/pprof"
)

// access is how central authorization treats one operation.
type access int

const (
	// administer is the safe default: server administration.
	administer access = iota
	// public operations need no credentials (liveness, readiness, discovery).
	public
	// selfAuthenticated operations verify a bounded capability in the URL
	// themselves (external player grants).
	selfAuthenticated
	readCatalog
	// readImages and readGalleries are catalog reads that the effective
	// client policy can additionally deny.
	readImages
	readGalleries
	writeCatalog
	// triggerScan is the library-change webhook's dedicated automation scope.
	triggerScan
	useExtension
	downloadOriginal
)

// command is the authorization command access requires; protected is false
// for operations central authorization leaves alone.
func (a access) command() (command Command, protected bool) {
	switch a {
	case public, selfAuthenticated:
		return "", false
	case readCatalog, readImages, readGalleries:
		return CommandReadCatalog, true
	case writeCatalog:
		return CommandWriteCatalog, true
	case triggerScan:
		return CommandTriggerScan, true
	case useExtension:
		return CommandUseExtension, true
	case downloadOriginal:
		return CommandDownloadOriginal, true
	default:
		return CommandAdmin, true
	}
}

// policyCapability names the client-policy capability that gates access, if any.
func (a access) policyCapability() string {
	switch a {
	case readImages:
		return "images"
	case readGalleries:
		return "galleries"
	}
	return ""
}

type versionNegotiation bool

const (
	// versioned operations answer with Velvet-API-Version and reject an
	// unsupported requested version with 426.
	versioned   versionNegotiation = true
	unversioned versionNegotiation = false
)

const (
	get   = http.MethodGet
	head  = http.MethodHead
	post  = http.MethodPost
	put   = http.MethodPut
	patch = http.MethodPatch
	del   = http.MethodDelete
)

// route is one served operation. The route table is the single source for
// the mux, central authorization, client-policy gates, and version
// negotiation.
type route struct {
	method     string
	path       string
	serve      http.HandlerFunc
	access     access
	negotiated versionNegotiation
}

func (r route) pattern() string { return r.method + " " + r.path }

// unknownRoute answers every request no table route matches.
var unknownRoute = route{access: public, negotiated: unversioned}

// routeTable lists every operation the handler serves. Requests matching no
// entry answer unknown_operation.
func (handler *Handler) routeTable() []route {
	routes := []route{
		{get, "/api/v1/libraries/{libraryId}/account-recommendations", handler.listRecommendations, readCatalog, versioned},
		{get, "/api/v1/account/recommendation-feedback", handler.getRecommendationFeedback, readCatalog, versioned},
		{put, "/api/v1/account/recommendation-feedback", handler.putRecommendationFeedback, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/recommendations", handler.listRecommendations, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/recommendations", handler.listRecommendations, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/entities/{entityId}/recommendations", handler.listRecommendations, readCatalog, versioned},
		{get, "/api/v1/admin/recommendations/diagnostics", handler.recommendationDiagnostics, administer, versioned},
		{get, "/healthz", handler.health, public, unversioned},
		{get, "/readyz", handler.readiness, public, unversioned},
		{get, "/api/v1/system/info", handler.systemInfo, public, versioned},
		{post, "/api/v1/auth/administrator", handler.loginAdministrator, public, versioned},
		{get, "/api/v1/auth/administrator/session", handler.getAdministratorSession, administer, versioned},
		{del, "/api/v1/auth/administrator/session", handler.logoutAdministrator, administer, versioned},
		{post, "/api/v1/account-sync/read", handler.readAccountSyncResource, readCatalog, versioned},
		{post, "/api/v1/account-sync/apply", handler.applyAccountSyncMutation, readCatalog, versioned},
		{get, "/api/v1/offline-authorization", handler.offlineAuthorizationContext, downloadOriginal, versioned},
		{post, "/api/v1/scenes/{sceneId}/renditions/{renditionId}/offline-authorization", handler.issueOfflineAuthorization, downloadOriginal, versioned},
		{post, "/api/v1/offline-playback-grants", handler.issueOfflineGrant, downloadOriginal, versioned},
		{post, "/api/v1/offline-playback-grants/status", handler.checkOfflineGrants, readCatalog, versioned},
		{post, "/api/v1/offline-playback-grants/revoke", handler.revokeOfflineGrants, readCatalog, versioned},
		{post, "/api/v1/admin/offline-playback-grants/revoke", handler.adminRevokeOfflineGrants, administer, versioned},
		{post, "/api/v1/scenes/{sceneId}/renditions/{renditionId}/device-downloads", handler.createDeviceDownload, downloadOriginal, versioned},
		{get, "/api/v1/device-downloads/{downloadId}", handler.getDeviceDownload, downloadOriginal, versioned},
		{del, "/api/v1/device-downloads/{downloadId}", handler.deleteDeviceDownload, readCatalog, versioned},
		{get, "/api/v1/device-download-files/{token}/{file}", handler.serveDeviceDownloadFile, selfAuthenticated, unversioned},
		{head, "/api/v1/device-download-files/{token}/{file}", handler.serveDeviceDownloadFile, selfAuthenticated, unversioned},
		{get, "/api/v1/account/device-credentials", handler.listDeviceCredentials, readCatalog, versioned},
		{post, "/api/v1/account/device-credentials", handler.createDeviceCredential, readCatalog, versioned},
		{get, "/api/v1/account/device-credentials/current", handler.getCurrentDeviceCredential, readCatalog, versioned},
		{del, "/api/v1/account/device-credentials/{credentialId}", handler.revokeDeviceCredential, readCatalog, versioned},
		{post, "/api/v1/account/device-credentials/revoke-all", handler.revokeAllDeviceCredentials, readCatalog, versioned},
		// Pairing a player: the signed-in OIDC owner only, checked in the handlers.
		{post, "/api/v1/account/device-pairings", handler.createDevicePairingCode, readCatalog, versioned},
		{post, "/api/v1/account/device-pairings/quick-connect/approve", handler.approveQuickConnect, readCatalog, versioned},
		{post, "/api/v1/admin/device-credentials/revoke", handler.revokeAccountDeviceCredentials, administer, versioned},
		{get, "/api/v1/admin/device-credentials", handler.listAllDeviceCredentials, administer, versioned},
		{del, "/api/v1/admin/device-credentials/{credentialId}", handler.adminRevokeDeviceCredential, administer, versioned},
		// The protocol service relaying a verified back-channel logout; checked in the handler.
		{post, "/api/v1/device-credentials/logout-revocations", handler.revokeDeviceCredentialsOnLogout, readCatalog, versioned},
		{get, "/api/v1/client-policy", handler.effectiveClientPolicy, readCatalog, versioned},
		{get, "/api/v1/account/release-following", handler.getReleaseFollowing, readCatalog, versioned},
		{put, "/api/v1/account/release-following", handler.putReleaseFollowing, readCatalog, versioned},
		{get, "/api/v1/account/personalization-pin", handler.getPersonalizationPINStatus, readCatalog, versioned},
		{post, "/api/v1/account/personalization-pin/verify", handler.verifyPersonalizationPIN, readCatalog, versioned},
		{get, "/api/v1/release-sources/javdb/performers/{actorId}", handler.getPerformerReleases, readCatalog, versioned},
		{get, "/api/v1/continue", handler.listAccountContinue, readCatalog, versioned},
		{get, "/api/v1/favorites", handler.listAccountFavorites, readCatalog, versioned},
		{get, "/api/v1/favorites/{kind}", handler.listEntityFavorites, readCatalog, versioned},
		{del, "/api/v1/favorites/{kind}", handler.clearEntityFavorites, readCatalog, versioned},
		{put, "/api/v1/favorites/{kind}/{entityId}", handler.putEntityFavorite, readCatalog, versioned},
		{del, "/api/v1/favorites/{kind}/{entityId}", handler.deleteEntityFavorite, readCatalog, versioned},
		{get, "/api/v1/user-settings/{document}", handler.getUserSettings, readCatalog, versioned},
		{put, "/api/v1/user-settings/{document}", handler.putUserSettings, readCatalog, versioned},
		{del, "/api/v1/user-settings/{document}", handler.deleteUserSettings, readCatalog, versioned},
		{get, "/api/v1/playlists", handler.listPlaylists, readCatalog, versioned},
		{get, "/api/v1/playlists/{playlistId}", handler.getPlaylist, readCatalog, versioned},
		{put, "/api/v1/playlists/{playlistId}", handler.putPlaylist, readCatalog, versioned},
		{del, "/api/v1/playlists/{playlistId}", handler.deletePlaylist, readCatalog, versioned},
		{get, "/api/v1/saved-searches", handler.listSavedSearches, readCatalog, versioned},
		{put, "/api/v1/saved-searches/{savedSearchId}", handler.putSavedSearch, readCatalog, versioned},
		{del, "/api/v1/saved-searches/{savedSearchId}", handler.deleteSavedSearch, readCatalog, versioned},
		{get, "/api/v1/clips", handler.listClips, readCatalog, versioned},
		{put, "/api/v1/clips/{clipId}", handler.putClip, readCatalog, versioned},
		{del, "/api/v1/clips/{clipId}", handler.deleteClip, readCatalog, versioned},
		{get, "/api/v1/timed-action-choices/{sceneId}", handler.getTimedActionChoices, readCatalog, versioned},
		{put, "/api/v1/timed-action-choices/{sceneId}/{axis}", handler.putTimedActionChoice, readCatalog, versioned},
		{del, "/api/v1/timed-action-choices/{sceneId}/{axis}", handler.deleteTimedActionChoice, readCatalog, versioned},
		{get, "/api/v1/history", handler.listViewingHistory, readCatalog, versioned},
		{del, "/api/v1/history", handler.clearViewingHistory, readCatalog, versioned},
		{get, "/api/v1/history/{sceneId}/watched", handler.getSceneWatched, readCatalog, versioned},
		{put, "/api/v1/history/{sceneId}", handler.recordViewingHistory, readCatalog, versioned},
		{del, "/api/v1/history/{sceneId}", handler.removeViewingHistoryEntry, readCatalog, versioned},
		{get, "/api/v1/user-data/consent", handler.userDataConsent, readCatalog, versioned},
		{put, "/api/v1/user-data/consent", handler.userDataConsent, readCatalog, versioned},
		{get, "/api/v1/user-data", handler.getUserDataStatus, readCatalog, versioned},
		{del, "/api/v1/user-data", handler.eraseUserData, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles", handler.listSceneSubtitles, readCatalog, versioned},
		{post, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles", handler.attachSceneSubtitle, writeCatalog, versioned},
		{del, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles/{subtitleId}", handler.deleteSceneSubtitle, writeCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles/{subtitleId}/content", handler.serveSceneSubtitle, readCatalog, versioned},
		{head, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles/{subtitleId}/content", handler.serveSceneSubtitle, readCatalog, versioned},
		{get, "/api/v1/playback-targets", handler.listPlaybackTargets, readCatalog, unversioned},
		{get, "/api/v1/external-playback", handler.listExternalPlayback, readCatalog, unversioned},
		{post, "/api/v1/scenes/{sceneId}/external-playback", handler.createExternalPlayback, readCatalog, unversioned},
		{del, "/api/v1/external-playback/{grantId}", handler.revokeExternalPlayback, readCatalog, unversioned},
		{get, "/api/v1/playback-grants/{grant}/video.json", handler.serveExternalDescriptor, selfAuthenticated, unversioned},
		{head, "/api/v1/playback-grants/{grant}/video.json", handler.serveExternalDescriptor, selfAuthenticated, unversioned},
		{get, "/api/v1/playback-grants/{grant}/media.mp4", handler.serveExternalMedia, selfAuthenticated, unversioned},
		{head, "/api/v1/playback-grants/{grant}/media.mp4", handler.serveExternalMedia, selfAuthenticated, unversioned},
		// Protocol plugins (Jellyfin plan piece 3): the enabled prefixes the
		// Web gateway forwards, and redirect-resource capability links.
		{get, "/api/v1/protocol-prefixes", handler.listProtocolPrefixes, public, unversioned},
		{get, "/api/v1/protocol-resources/{grant}", handler.serveProtocolGrant, selfAuthenticated, unversioned},
		{head, "/api/v1/protocol-resources/{grant}", handler.serveProtocolGrant, selfAuthenticated, unversioned},
		{get, "/api/v1/client-policy/scopes", handler.listClientPolicyScopes, administer, versioned},
		{put, "/api/v1/client-policy/scopes/{scopeKind}/{scopeId}", handler.updateClientPolicyScope, administer, versioned},
		{post, "/api/v1/client-policy/preview", handler.previewClientPolicy, administer, versioned},
		{get, "/api/v1/health", handler.componentHealth, public, versioned},
		{get, "/api/v1/audit/events", handler.listAuthorizationAuditEvents, administer, unversioned},
		{get, "/api/v1/extensions", handler.listExtensions, administer, versioned},
		{post, "/api/v1/extensions", handler.installExtension, administer, versioned},
		{put, "/api/v1/extensions/{extensionId}", handler.upgradeExtension, administer, versioned},
		{get, "/api/v1/plugin-sources", handler.listPluginSources, administer, versioned},
		{post, "/api/v1/plugin-sources", handler.addPluginSource, administer, versioned},
		{patch, "/api/v1/plugin-sources/{sourceId}", handler.updatePluginSource, administer, versioned},
		{del, "/api/v1/plugin-sources/{sourceId}", handler.removePluginSource, administer, versioned},
		{get, "/api/v1/plugins", handler.listAvailablePlugins, administer, versioned},
		{post, "/api/v1/plugins/install", handler.installPluginFromSource, administer, versioned},
		{get, "/api/v1/plugins/setup", handler.getPluginSetup, administer, versioned},
		{post, "/api/v1/plugins/setup/skip", handler.skipPluginSetup, administer, versioned},
		{post, "/api/v1/plugins/setup/confirm", handler.confirmPluginSetup, administer, versioned},
		{get, "/api/v1/extensions/{extensionId}/export", handler.exportExtension, administer, versioned},
		{post, "/api/v1/extensions/{extensionId}/restore", handler.restoreExtension, administer, versioned},
		{post, "/api/v1/extensions/{extensionId}/activate", handler.activateExtension, administer, versioned},
		{post, "/api/v1/extensions/{extensionId}/enable", handler.enableExtension, administer, versioned},
		{post, "/api/v1/extensions/{extensionId}/disable", handler.disableExtension, administer, versioned},
		{post, "/api/v1/extensions/{extensionId}/invocation/abort", handler.abortExtensionInvocation, administer, versioned},
		{post, "/api/v1/extensions/{extensionId}/events/gap/resolve", handler.resolveExtensionEventGap, administer, versioned},
		{del, "/api/v1/extensions/{extensionId}", handler.uninstallExtension, administer, versioned},
		{get, "/api/v1/client-plugins", handler.listClientPlugins, readCatalog, versioned},
		{get, "/api/v1/client-plugins/{extensionId}/files/{sha256}", handler.serveClientPluginFile, readCatalog, versioned},
		{post, "/api/v1/extensions/{extensionId}/tasks/{task}", handler.invokeExtensionTask, administer, versioned},
		{get, "/api/v1/extensions/{extensionId}/routes/{route}", handler.invokeExtensionRoute, useExtension, versioned},
		{post, "/api/v1/extensions/{extensionId}/routes/{route}", handler.invokeExtensionRoute, useExtension, versioned},
		{get, "/api/v1/extensions/{extensionId}/resources/{resource}", handler.invokeExtensionResource, useExtension, versioned},
		{put, "/api/v1/extensions/{extensionId}/resources/{resource}", handler.invokeExtensionResource, useExtension, versioned},
		{get, "/api/v1/libraries/{libraryId}/extension-relationship-proposals", handler.listExtensionRelationshipProposals, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/extension-relationship-proposals/{proposalId}/review", handler.reviewExtensionRelationshipProposal, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/provider-portrait-candidates", handler.listProviderPortraitCandidates, administer, versioned},
		{get, "/api/v1/scenes/summaries", handler.listSceneSummaries, readCatalog, versioned},
		{get, "/api/v1/scenes/{sceneId}", handler.getCanonicalScene, readCatalog, versioned},
		{get, "/api/v1/scene-numbers/{numericId}", handler.resolveSceneNumber, readCatalog, versioned},
		{get, "/api/v1/scenes/{sceneId}/files", handler.listSceneFileLocations, administer, versioned},
		{post, "/api/v1/scenes/{sceneId}/playback-plans", handler.resolvePlaybackPlan, readCatalog, versioned},
		{get, "/api/v1/playback-sessions/{sessionId}", handler.getPlaybackSessionManifest, readCatalog, versioned},
		{get, "/api/v1/playback-sessions/{sessionId}/master.m3u8", handler.servePlaybackMasterManifest, readCatalog, versioned},
		{head, "/api/v1/playback-sessions/{sessionId}/master.m3u8", handler.servePlaybackMasterManifest, readCatalog, versioned},
		{get, "/api/v1/playback-sessions/{sessionId}/resources/{resourceId}", handler.servePlaybackResource, readCatalog, versioned},
		{head, "/api/v1/playback-sessions/{sessionId}/resources/{resourceId}", handler.servePlaybackResource, readCatalog, versioned},
		{del, "/api/v1/playback-sessions/{sessionId}", handler.revokePlaybackSession, readCatalog, versioned},
		{post, "/api/v1/playback-sessions/{sessionId}/activity", handler.recordPlaybackActivity, readCatalog, versioned},
		{post, "/api/v1/playback-sessions/{sessionId}/resources/{resourceId}/device-link", handler.createTimedActionLink, readCatalog, versioned},
		{get, "/api/v1/timed-action-links/{token}/{file}", handler.serveTimedActionLink, selfAuthenticated, unversioned},
		{head, "/api/v1/timed-action-links/{token}/{file}", handler.serveTimedActionLink, selfAuthenticated, unversioned},
		{get, "/api/v1/scenes/{sceneId}/renditions/{renditionId}/original", handler.serveRenditionOriginal, downloadOriginal, unversioned},
		{head, "/api/v1/scenes/{sceneId}/renditions/{renditionId}/original", handler.serveRenditionOriginal, downloadOriginal, unversioned},
		{get, "/api/v1/scenes/{sceneId}/renditions/{renditionId}/media", handler.serveRenditionMedia, readCatalog, unversioned},
		{head, "/api/v1/scenes/{sceneId}/renditions/{renditionId}/media", handler.serveRenditionMedia, readCatalog, unversioned},
		{post, "/api/v1/scenes/{sceneId}/renditions/{renditionId}/seek-video", handler.requestSeekVideo, readCatalog, versioned},
		{patch, "/api/v1/scenes/{sceneId}", handler.updateCanonicalScene, writeCatalog, versioned},
		{post, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/local-metadata", handler.importLocalMetadata, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/rescan", handler.rescanCanonicalScene, administer, versioned},
		{get, "/api/v1/scenes/resolve", handler.resolveCanonicalSceneAlias, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/continue", handler.listLibraryContinue, readCatalog, versioned},
		{del, "/api/v1/libraries/{libraryId}/continue/{sceneId}", handler.hideContinueItem, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/favorites", handler.listLibraryFavorites, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/resume", handler.getSceneResume, readCatalog, versioned},
		{put, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/resume", handler.putSceneResume, readCatalog, versioned},
		{del, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/resume", handler.deleteSceneResume, readCatalog, versioned},
		{put, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/favorite", handler.putSceneFavorite, readCatalog, versioned},
		{del, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/favorite", handler.deleteSceneFavorite, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/ratings", handler.listLibraryRatings, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/rating", handler.getSceneRating, readCatalog, versioned},
		{put, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/rating", handler.putSceneRating, readCatalog, versioned},
		{del, "/api/v1/libraries/{libraryId}/scenes/{sceneId}/rating", handler.deleteSceneRating, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/catalog-visibility", handler.getCatalogVisibility, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/scenes", handler.listCanonicalScenes, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/provisional-titles", handler.listProvisionalTitles, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/provisional-titles/{titleId}", handler.provisionalPlayback, readCatalog, versioned},
		{post, "/api/v1/libraries/{libraryId}/provisional-titles/{titleId}/play", handler.provisionalPlayback, readCatalog, versioned},
		// Scene cards ask for their pending scrubbers first.
		{post, "/api/v1/libraries/{libraryId}/scrubber-priority", handler.prioritizeSceneScrubbers, readImages, versioned},
		{get, "/api/v1/libraries/{libraryId}/renditions/{renditionId}/timed-actions", handler.listTimedActions, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/timed-action-candidates", handler.listTimedActionCandidates, administer, versioned},
		{put, "/api/v1/libraries/{libraryId}/renditions/{renditionId}/timed-actions", handler.setTimedActionBinding, administer, versioned},
		{del, "/api/v1/libraries/{libraryId}/renditions/{renditionId}/timed-actions/{axis}", handler.deleteTimedActionBinding, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/search", handler.searchCatalog, readCatalog, versioned},
		{get, "/api/v1/libraries/{libraryId}/entities/resolve", handler.resolveCatalogEntityAlias, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/statistics", handler.getCatalogStatistics, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/content-categories", handler.getContentCategoryDiagnostics, administer, versioned},
		{put, "/api/v1/scenes/{sceneId}/relationships/{kind}", handler.setSceneCatalogEntities, writeCatalog, unversioned},
		{get, "/api/v1/scenes/{sceneId}/relationships/{kind}", handler.listSceneCatalogEntities, readCatalog, unversioned},
		{get, "/api/v1/scenes/{sceneId}/markers", handler.listSceneMarkers, readCatalog, unversioned},
		{post, "/api/v1/scenes/{sceneId}/markers", handler.createSceneMarker, writeCatalog, unversioned},
		{post, "/api/v1/scenes/{sceneId}/markers/bulk", handler.bulkCreateSceneMarkers, writeCatalog, unversioned},
		{patch, "/api/v1/scenes/{sceneId}/markers/bulk", handler.bulkUpdateSceneMarkers, writeCatalog, unversioned},
		{del, "/api/v1/scenes/{sceneId}/markers/bulk", handler.bulkDeleteSceneMarkers, writeCatalog, unversioned},
		{patch, "/api/v1/scenes/{sceneId}/markers/{markerId}", handler.updateSceneMarker, writeCatalog, unversioned},
		{del, "/api/v1/scenes/{sceneId}/markers/{markerId}", handler.deleteSceneMarker, writeCatalog, unversioned},
		{put, "/api/v1/groups/{groupId}/scenes", handler.replaceGroupScenes, writeCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entities", handler.listCatalogEntities, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entity-directory", handler.listCatalogEntityDirectory, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entity-directory/summary", handler.listCatalogEntityDirectorySummary, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entity-directory/letters", handler.listCatalogEntityDirectoryLetters, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/featured-categories", handler.listFeaturedCategories, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/featured-categories/curation", handler.featuredCategoryCuration, administer, unversioned},
		{put, "/api/v1/libraries/{libraryId}/featured-categories/curation", handler.featuredCategoryCuration, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/featured-categories/status", handler.featuredCategoryStatus, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/entities", handler.createCatalogEntity, writeCatalog, unversioned},
		{post, "/api/v1/libraries/{libraryId}/entities/bulk", handler.bulkCreateCatalogEntities, writeCatalog, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/entities/bulk", handler.bulkUpdateCatalogEntities, writeCatalog, unversioned},
		{del, "/api/v1/libraries/{libraryId}/entities/bulk", handler.bulkDeleteCatalogEntities, writeCatalog, unversioned},
		{get, "/api/v1/entities/{entityId}", handler.getCatalogEntity, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entities/{entityId}", handler.getCatalogEntity, readCatalog, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/entities/{entityId}", handler.updateCatalogEntity, writeCatalog, unversioned},
		{del, "/api/v1/libraries/{libraryId}/entities/{entityId}", handler.deleteCatalogEntity, writeCatalog, unversioned},
		{post, "/api/v1/libraries/{libraryId}/entities/{entityId}/merge", handler.mergeCatalogEntity, writeCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entities/{entityId}/merges", handler.listCatalogEntityMerges, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/entities/{entityId}/unmerge", handler.unmergeCatalogEntity, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entities/{entityId}/splits", handler.listCatalogEntitySplits, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/performer-proposals", handler.listPerformerProposals, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/performer-proposals/count", handler.countPerformerProposals, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/performer-proposals/{proposalId}/decision", handler.decidePerformerProposal, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/performer-proposals/{proposalId}/seen", handler.markPerformerProposalSeen, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/entities/{entityId}/splits/{splitId}/unsplit", handler.unsplitCatalogEntity, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/entities/{entityId}/metadata", handler.getEntityMetadata, readCatalog, unversioned},
		{put, "/api/v1/libraries/{libraryId}/entities/{entityId}/metadata/override/{field}", handler.setEntityMetadataOverride, writeCatalog, unversioned},
		{del, "/api/v1/libraries/{libraryId}/entities/{entityId}/metadata/override/{field}", handler.clearEntityMetadataOverride, writeCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/metadata/providers", handler.listMetadataProviders, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/metadata/provider-backlog", handler.getMetadataProviderBacklog, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers", handler.createMetadataProvider, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers/setup/test", handler.testMetadataProviderSetup, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers/setup", handler.setupMetadataProvider, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/credential/reveal", handler.revealMetadataProviderCredential, administer, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/policy", handler.updateMetadataProviderPolicy, administer, unversioned},
		{put, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/host-approvals", handler.approveMetadataProviderHosts, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/hold", handler.clearMetadataProviderHold, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/discoveries", handler.queueMetadataProviderDiscovery, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/refreshes", handler.queueMetadataProviderRefresh, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/studios/{studioId}/metadata/refreshes", handler.forceStudioMetadataRefresh, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/studios/{studioId}/fingerprints", handler.forceStudioFingerprints, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/performers/{performerId}/metadata/refreshes", handler.forcePerformerMetadataRefresh, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/performers/{performerId}/fingerprints", handler.forcePerformerFingerprints, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/metadata/scenes/{sceneId}/match-evidence", handler.getSceneMetadataMatchEvidence, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/scenes/{sceneId}/fingerprint", handler.forceSceneFingerprint, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/events", handler.listMetadataProviderEvents, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/runs", handler.runMetadataProvider, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/matches", handler.listMetadataMatchCandidates, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/matches/{candidateId}/image", handler.getMetadataMatchCandidateImage, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/matches/{candidateId}/review", handler.reviewMetadataMatchCandidate, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/scenes/{sceneId}/markers", handler.listProviderMarkers, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/scenes/{sceneId}/markers/review", handler.reviewProviderMarkers, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/dedupe/discover", handler.discoverDedupeCandidates, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/dedupe/candidates", handler.listDedupeCandidates, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/dedupe/candidates/{candidateId}", handler.getDedupeCandidate, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/dedupe/candidates/{candidateId}/review", handler.reviewDedupeCandidate, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/dedupe/candidates/{candidateId}/decisions", handler.listDedupeDecisions, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/jobs/synthetic-media", handler.startSyntheticMediaJob, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/webhooks/library-change", handler.receiveLibraryChangeWebhook, triggerScan, unversioned},
		// Deprecated alias for *arr senders; removed after one release.
		{post, "/api/v1/libraries/{libraryId}/webhooks/whisparr", handler.receiveDeprecatedArrWebhook, triggerScan, unversioned},
		{post, "/api/v1/libraries/{libraryId}/generated-assets/thumbnails", handler.startThumbnailGeneration, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/generated-assets/clips", handler.startClipGeneration, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/generated-assets/seek", handler.startSeekAssetGeneration, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/renditions/{renditionId}/transcodes", handler.startTranscodedRendition, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/generated-assets", handler.listGeneratedAssets, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/generated-assets/{assetId}", handler.getGeneratedAsset, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/generated-assets/{assetId}/regenerate", handler.regenerateGeneratedAsset, administer, unversioned},
		{get, "/api/v1/system/media-capabilities", handler.listMediaCapabilities, administer, versioned},
		{get, "/api/v1/system/media-devices", handler.listMediaDevices, administer, versioned},
		{post, "/api/v1/system/media-devices/probes", handler.reprobeMediaDevices, administer, versioned},
		{get, "/api/v1/system/source-directories", handler.browseSourceDirectories, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/generated-assets/{assetId}/content", handler.serveGeneratedAssetContent, readImages, unversioned},
		{get, "/api/v1/libraries/{libraryId}/generated-assets/{assetId}/backup-still", handler.serveBackupStill, readImages, unversioned},
		// The frame at a saved clip's start, made on demand.
		{get, "/api/v1/scenes/{sceneId}/clip-thumbnails/{startMs}", handler.serveClipThumbnail, readImages, unversioned},
		{get, "/api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}", handler.getArtwork, readImages, unversioned},
		{post, "/api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}", handler.startArtwork, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}/upload", handler.uploadArtwork, writeCatalog, unversioned},
		{put, "/api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}", handler.selectArtwork, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}", handler.resetArtwork, administer, unversioned},
		{put, "/api/v1/libraries/{libraryId}/artwork/studio/{studioId}/mark/crop-rejection", handler.rejectStudioMarkCrop, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}/artwork/studio/{studioId}/mark/crop-rejection", handler.undoStudioMarkCropRejection, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/images", handler.listCatalogImages, readImages, unversioned},
		{post, "/api/v1/libraries/{libraryId}/images", handler.createCatalogImage, administer, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/images/bulk", handler.bulkUpdateCatalogImages, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/images/{imageId}", handler.getCatalogImage, readImages, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/images/{imageId}", handler.updateCatalogImage, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}/images/{imageId}", handler.deleteCatalogImage, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/images/{imageId}/original", handler.serveCatalogImageOriginal, readImages, unversioned},
		{get, "/api/v1/libraries/{libraryId}/galleries", handler.listCatalogGalleries, readGalleries, unversioned},
		{post, "/api/v1/libraries/{libraryId}/galleries", handler.createCatalogGallery, administer, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/galleries/bulk", handler.bulkUpdateCatalogGalleries, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/galleries/{galleryId}", handler.getCatalogGallery, readGalleries, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/galleries/{galleryId}", handler.updateCatalogGallery, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}/galleries/{galleryId}", handler.deleteCatalogGallery, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/image-gallery-export", handler.exportImageGalleryCatalog, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/image-gallery-import", handler.importImageGalleryCatalog, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/catalog-export", handler.exportPortableCatalog, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/catalog-import", handler.importPortableCatalog, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/stash-imports/plan", handler.planStashImport, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/stash-imports", handler.applyStashImport, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/stash-imports/connection/test", handler.testStashConnection, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/stash-imports/connection/plan", handler.planStashConnection, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/stash-imports/connection/apply", handler.applyStashConnection, administer, versioned},
		{get, "/api/v1/processing", handler.processingMonitor, administer, unversioned},
		{put, "/api/v1/processing", handler.processingMonitor, administer, unversioned},
		{patch, "/api/v1/processing", handler.processingMonitor, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/jobs", handler.listJobs, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}/jobs/{jobId}", handler.getJob, readCatalog, unversioned},
		{del, "/api/v1/libraries/{libraryId}/jobs/{jobId}", handler.cancelJob, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/jobs/{jobId}/retry", handler.retryExtensionJob, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/jobs/{jobId}/events", handler.listJobEvents, readCatalog, unversioned},
		{post, "/api/v1/libraries/{libraryId}/assisted/filename-previews", handler.createFilenamePreview, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/assisted/auto-tag-previews", handler.createAutoTagPreview, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/assisted/previews/{previewId}", handler.getAssistedPreview, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/assisted/previews/{previewId}/apply", handler.applyAssistedPreview, administer, unversioned},
		{post, "/api/v1/libraries", handler.createLibrary, administer, unversioned},
		{get, "/api/v1/libraries", handler.listLibraries, readCatalog, unversioned},
		{get, "/api/v1/libraries/{libraryId}", handler.getLibrary, readCatalog, unversioned},
		{patch, "/api/v1/libraries/{libraryId}", handler.updateLibrary, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}", handler.deleteLibrary, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/source-classifications/resolve", handler.resolveSourceConflict, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/source-classifications", handler.sourceClassifications, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/source-classifications", handler.sourceClassifications, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/sources", handler.createNestedLibrarySource, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/sources", handler.listNestedLibrarySources, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/sources/{sourceId}", handler.getNestedLibrarySource, administer, unversioned},
		{patch, "/api/v1/libraries/{libraryId}/sources/{sourceId}", handler.updateNestedLibrarySource, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}/sources/{sourceId}", handler.deleteNestedLibrarySource, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/scans", handler.startLibraryScan, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/scans", handler.listLibraryScans, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/processing", handler.getLibraryProcessing, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/processing/inspections/{blobId}/retry", handler.retryLibraryInspection, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/fingerprints", handler.getLibraryFingerprints, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/fingerprints/queue-missing", handler.queueMissingLibraryFingerprints, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/fingerprints/retry-failed", handler.retryFailedLibraryFingerprints, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/presentations/{presentationId}/projection", handler.getPresentationProjection, administer, versioned},
		{put, "/api/v1/libraries/{libraryId}/presentations/{presentationId}/projection", handler.setPresentationProjection, administer, versioned},
		{del, "/api/v1/libraries/{libraryId}/presentations/{presentationId}/projection", handler.resetPresentationProjection, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/vr-reclassifications", handler.getLibraryVRReclassifications, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/vr-reclassifications", handler.startLibraryVRReclassification, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}", handler.getLibraryVRReclassification, administer, versioned},
		{del, "/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}", handler.cancelLibraryVRReclassification, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/performer-identity-backfills", handler.startLibraryPerformerIdentityBackfill, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/performer-identity-backfills/{jobId}/actions", handler.listPerformerIdentityBackfillActions, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}/proposals", handler.listLibraryVRReclassificationProposals, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}/proposals.csv", handler.exportLibraryVRReclassificationProposals, administer, versioned},
		{get, "/api/v1/libraries/{libraryId}/scans/{scanId}", handler.getLibraryScan, administer, unversioned},
		{del, "/api/v1/libraries/{libraryId}/scans/{scanId}", handler.cancelLibraryScan, administer, unversioned},
		{get, "/api/v1/libraries/{libraryId}/files", handler.listLibraryFiles, administer, unversioned},
		{post, "/api/v1/libraries/{libraryId}/files/{locationId}/move", handler.moveLibraryFile, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/files/{locationId}/trash", handler.trashLibraryFile, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/files/{locationId}/recover", handler.recoverLibraryFile, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/files/{locationId}/remove-metadata", handler.removeLibraryFileMetadata, administer, versioned},
		{post, "/api/v1/libraries/{libraryId}/files/{locationId}/delete-physical", handler.deleteLibraryFilePhysical, administer, versioned},
		{post, "/api/v1/library-sources", handler.createLibrarySource, administer, unversioned},
		{get, "/api/v1/library-sources", handler.listLibrarySources, administer, unversioned},
		{get, "/api/v1/library-sources/{id}", handler.getLibrarySource, administer, unversioned},
		{patch, "/api/v1/library-sources/{id}", handler.updateLibrarySource, administer, unversioned},
		{del, "/api/v1/library-sources/{id}", handler.deleteLibrarySource, administer, unversioned},
		{post, "/api/v1/performance/journey-timings", handler.recordJourneyTimings, readCatalog, unversioned},
		{get, "/api/v1/performance/journey-timings/summary", handler.getJourneyTimingSummary, administer, unversioned},
		{get, "/api/v1/performance/playback-startup", handler.getPlaybackStartupSummary, administer, unversioned},
		{get, "/api/v1/performance/playback-delivery", handler.getPlaybackDeliverySummary, administer, unversioned},
		{del, "/api/v1/admin/playback/direct-play-failures", handler.clearDirectPlayFailures, administer, unversioned},
		// Opt-in problem reports: a person sends one to their own
		// server; only administrators read them.
		{get, "/api/v1/problem-reports/status", handler.getProblemReportStatus, readCatalog, versioned},
		{get, "/api/v1/problem-reports", handler.listOwnProblemReports, readCatalog, versioned},
		{post, "/api/v1/problem-reports", handler.createProblemReport, readCatalog, versioned},
		{put, "/api/v1/problem-reports/{reportId}/parts/{part}", handler.uploadProblemReportPart, readCatalog, versioned},
		{post, "/api/v1/problem-reports/{reportId}/finish", handler.finishProblemReport, readCatalog, versioned},
		{del, "/api/v1/problem-reports/{referenceCode}", handler.deleteOwnProblemReport, readCatalog, versioned},
		{get, "/api/v1/admin/problem-reports", handler.listProblemReports, administer, versioned},
		{del, "/api/v1/admin/problem-reports", handler.deleteAllProblemReports, administer, versioned},
		{get, "/api/v1/admin/problem-reports/settings", handler.getProblemReportSettings, administer, versioned},
		{put, "/api/v1/admin/problem-reports/settings", handler.putProblemReportSettings, administer, versioned},
		{get, "/api/v1/admin/server-identity", handler.getServerIdentity, administer, versioned},
		{put, "/api/v1/admin/server-identity", handler.putServerIdentity, administer, versioned},
		{get, "/api/v1/admin/problem-reports/{reportId}", handler.getProblemReport, administer, versioned},
		{del, "/api/v1/admin/problem-reports/{reportId}", handler.deleteProblemReport, administer, versioned},
		{get, "/api/v1/admin/problem-reports/{reportId}/parts/{part}", handler.getProblemReportPart, administer, versioned},
		{get, "/api/v1/admin/problem-reports/{reportId}/download", handler.downloadProblemReport, administer, versioned},
		{get, "/api/v1/admin/gpu-quarantine", handler.listGPUQuarantine, administer, unversioned},
		{post, "/api/v1/admin/gpu-quarantine/decisions", handler.decideGPUQuarantine, administer, unversioned},
	}
	if handler.performance.pprofEnabled {
		routes = append(routes, handler.pprofRoutes()...)
	}
	return routes
}

// pprofRoutes mount net/http/pprof for administrators. cmdline is
// deliberately omitted: process arguments are not a profiling signal and may
// carry operator-supplied values.
func (handler *Handler) pprofRoutes() []route {
	index := http.StripPrefix("/api/v1/admin", http.HandlerFunc(pprof.Index))
	return []route{
		{get, "/api/v1/admin/debug/pprof/", noStore(index).ServeHTTP, administer, unversioned},
		{get, "/api/v1/admin/debug/pprof/profile", noStore(http.HandlerFunc(pprof.Profile)).ServeHTTP, administer, unversioned},
		{get, "/api/v1/admin/debug/pprof/trace", noStore(http.HandlerFunc(pprof.Trace)).ServeHTTP, administer, unversioned},
		{get, "/api/v1/admin/debug/pprof/symbol", noStore(http.HandlerFunc(pprof.Symbol)).ServeHTTP, administer, unversioned},
		{post, "/api/v1/admin/debug/pprof/symbol", noStore(http.HandlerFunc(pprof.Symbol)).ServeHTTP, administer, unversioned},
	}
}

// routing is the mux and the table entry for each registered pattern.
type routing struct {
	mux    *http.ServeMux
	routes map[string]route
}

func (handler *Handler) newRouting() routing {
	mux := http.NewServeMux()
	routes := map[string]route{}
	for _, entry := range handler.routeTable() {
		mux.Handle(entry.pattern(), entry.serve)
		routes[entry.pattern()] = entry
	}
	mux.HandleFunc("/api/", handler.unknownOperation)
	// Every other path is a protocol plugin's prefix, or Go's plain 404.
	mux.HandleFunc("/", handler.serveProtocol)
	mux.HandleFunc("/graphql", handler.unknownOperation)
	mux.HandleFunc("/graphql/", handler.unknownOperation)
	return routing{mux: mux, routes: routes}
}

// match returns the table entry serving request and its mux pattern.
func (routing routing) match(request *http.Request) (route, string) {
	_, pattern := routing.mux.Handler(request)
	if entry, ok := routing.routes[pattern]; ok {
		return entry, pattern
	}
	if pattern == "" {
		pattern = request.Method + " /api/v1/protected"
	}
	return unknownRoute, pattern
}
