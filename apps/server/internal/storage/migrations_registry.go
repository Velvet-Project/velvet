package storage

import (
	"context"
	"database/sql"
	"fmt"
)

const (
	migrationServerSettingsFoundation          int64 = 20260809090000
	migrationLibrarySources                    int64 = 20260809091000
	migrationMultiSourceLibraries              int64 = 20260809092000
	migrationLibraryScanInventory              int64 = 20260809093000
	migrationIncrementalInventory              int64 = 20260809094000
	migrationMediaInspection                   int64 = 20260809095000
	migrationCanonicalMediaGraph               int64 = 20260810100000
	migrationScannerCatalogReconciliation      int64 = 20260810101000
	migrationRelationalCatalogEntities         int64 = 20260810102000
	migrationMetadataProvidersResolution       int64 = 20260810103000
	migrationDedupeEvidenceDecisions           int64 = 20260810104000
	migrationDurableOperationalJobs            int64 = 20260810105000
	migrationAssistedCurationProvenance        int64 = 20260810110000
	migrationRedactedAuthorizationAudit        int64 = 20260811090000
	migrationGeneratedAssetIdentity            int64 = 20260811100000
	migrationImageGalleryCatalog               int64 = 20260811110000
	migrationCatalogArtworkBindings            int64 = 20260812090000
	migrationEditionMarkerTimings              int64 = 20260812091000
	migrationSeekAssetRenditionLinks           int64 = 20260812092000
	migrationPlaybackSessions                  int64 = 20260812093000
	migrationPlaybackResources                 int64 = 20260812094000
	migrationPlaybackExecutionPlans            int64 = 20260812095000
	migrationPlaybackReplicaSelection          int64 = 20260812100000
	migrationPlaybackExecutorDevice            int64 = 20260812101000
	migrationPlaybackSessionOwnership          int64 = 20260812102000
	migrationPlaybackStreamPlans               int64 = 20260812103000
	migrationCatalogEventOutbox                int64 = 20260812104000
	migrationMetadataProviderAdapters          int64 = 20260812105000
	migrationMetadataProviderRefreshGovernance int64 = 20260812110000
	migrationMetadataMatchCandidates           int64 = 20260812111000
	migrationMetadataPagedSync                 int64 = 20260812112000
	migrationMetadataMatchAvailability         int64 = 20260812113000
	migrationProviderGalleryScenes             int64 = 20260812114000
	migrationMetadataRefreshTargets            int64 = 20260812115000
	migrationMetadataGalleryPolicy             int64 = 20260812120000
	migrationTimedActionSidecars               int64 = 20260812121000
	migrationTimedActionSummaries              int64 = 20260813001000
	migrationPlaybackActivityLifecycle         int64 = 20260813002000
	migrationPhysicalFileLifecycle             int64 = 20260813003000
	migrationInstallationBackups               int64 = 20260813004000
	migrationExtensionRelationshipProposals    int64 = 20260817001000
	migrationExtensionJobOwnership             int64 = 20260817002000
	migrationManualRelationshipRejections      int64 = 20260817002100
	migrationExtensionProposalGenerations      int64 = 20260817002200
	migrationClientPolicyEnforcement           int64 = 20260817003000
	migrationPlaybackClientXRMode              int64 = 20260818001000
	migrationPresentationRenderingMetadata     int64 = 20260818002000
	migrationMediaFingerprints                 int64 = 20260820001000
	migrationMetadataProviderCredentials       int64 = 20260821001000
	migrationMetadataProviderDiscovery         int64 = 20260821002000
	migrationGeneratedAssetRepairLookup        int64 = 20260823001000
	migrationDiscoveryFirstScanInventory       int64 = 20260824001000
	migrationBackfillScanPhases                int64 = 20260824002000
	migrationScanInventoryPagination           int64 = 20260824003000
	migrationMetadataDiscoveryBackfill         int64 = 20260824004000
	migrationTMDBSceneIdentityClaims           int64 = 20260824005000
	migrationScopedMetadataRefresh             int64 = 20260825001000
	migrationSystemManagedLibrarySources       int64 = 20260827001000
	migrationFingerprintBackfillLookup         int64 = 20260827002000
	migrationRunnableJobOrder                  int64 = 20260904195000
	migrationIncrementalScanCounts             int64 = 20260904221000
	migrationMonorepoCompatibility             int64 = 20260919001000
	migrationSceneMetadataOverrides            int64 = 20260919002000
	migrationSceneMetadataOverrideHistory      int64 = 20260919002100
	migrationArtworkCandidates                 int64 = 20260920001000
	migrationArtworkCandidateRequests          int64 = 20260920002000
	migrationGalleryImportPolicy               int64 = 20260920003000
	migrationScanSourceScope                   int64 = 20260921001000
	migrationSceneIdentityMerges               int64 = 20260924001000
	migrationGalleryEntityLookup               int64 = 20260925001000
	migrationProviderGalleryLocationLookup     int64 = 20260925002000
	migrationCatalogMergeReversal              int64 = 20261001001000
	migrationUnreviewedVRCanvas                int64 = 20261002040000
	migrationMetadataCredentialEndpointHost    int64 = 20261003001000
	migrationPerformanceJourneySamples         int64 = 20261005001000
	migrationHomeRails                         int64 = 20261005002000
	migrationUserDataHandoff                   int64 = 20261006001000

	migrationPluginSources                   int64 = 20261006002000
	migrationMetadataProviderPlugin          int64 = 20261010001000
	migrationTimestampTradePlugin            int64 = 20261010002000
	migrationThePornDBMarkersPlugin          int64 = 20261010003000
	migrationProviderHostApprovals           int64 = 20261010004000
	migrationBuiltInMetadataPlugins          int64 = 20261011001000
	migrationGeneratedAssetBlobLookup        int64 = 20261017001000
	migrationJobReferenceIndexes             int64 = 20261017002000
	migrationCatalogImageBlobLookup          int64 = 20261017003000
	migrationJobRetentionIndexes             int64 = 20261018001000
	migrationProviderImagePulls              int64 = 20261019001000
	migrationMetadataProviderRefreshPolicy   int64 = 20261020000000
	migrationInteractiveAssetQueueIndexes    int64 = 20261021001000
	migrationMetadataEntityEventIndex        int64 = 20261021002000
	migrationGalleryContentClassification    int64 = 20261022001000
	migrationSceneSubtitleAttachments        int64 = 20261024001000
	migrationGeneratedAssetRecoveryIndex     int64 = 20261026001000
	migrationSceneBrowseSortIndexes          int64 = 20261106001000
	migrationCatalogEntityCreatedIndex       int64 = 20261106002000
	migrationCatalogEventAncestry            int64 = 20261106003000
	migrationMetadataProviderHold            int64 = 20261106005000
	migrationScanPresenceBatches             int64 = 20261106005100
	migrationMetadataQueueClass              int64 = 20261107004800
	migrationDimensionOnlyPresentationRepair int64 = 20261108001000
	migrationProcessingSummaryIndex          int64 = 20261108002000
	migrationPHashBackfillSafety             int64 = 20261109001000
	migrationSceneDataLinking                int64 = 20261109002000
	migrationSceneLinkProvenance             int64 = 20261109003000
	migrationOfflinePlaybackGrants           int64 = 20261111001000
	migrationOfflineGrantRevocations         int64 = 20261111002000
	migrationOfflineGrantSeries              int64 = 20261111003000
	migrationOfflineGrantSeriesNumbers       int64 = 20261111004000
	migrationContentCategoryFlags            int64 = 20261112001000
	migrationUserDeviceCredentials           int64 = 20261112002000
	migrationDeviceCredentialRetirements     int64 = 20261112003000
	migrationAuthorizationAuditOrder         int64 = 20261112004000
	migrationFeaturedCategorySnapshots       int64 = 20261112005000
	migrationPHashSlowSeekDeferral           int64 = 20261113001000
	migrationDirectoryVideoIndex             int64 = 20261113064000
	migrationVRDetection                     int64 = 20261113070000
	migrationDirectPlayFirst                 int64 = 20261113080000
	migrationDirectPlayFirstConverge         int64 = 20261113080100
	migrationDirectPlayFirstColour           int64 = 20261113080200
	migrationRefreshTargetEntityIndex        int64 = 20261113090000
	migrationPlaybackFailureCode             int64 = 20261113120000
	migrationPlaybackStartPosition           int64 = 20261113130000
	migrationEvidenceJSONHelper              int64 = 20261113140000
	migrationSceneNumericIDs                 int64 = 20261113150000
	migrationInspectionNominalFrameRate      int64 = 20261113150100
	migrationNominalFrameRateBackfillIndex   int64 = 20261113150200
	migrationInspectionRetryAfter            int64 = 20261113150300
	migrationInspectionDeferralCount         int64 = 20261113150400
	migrationSourceDisabledReason            int64 = 20261113150500
	migrationSourceDisabledReasonRepair      int64 = 20261113150600
	migrationGeneratedAssetReopenCount       int64 = 20261113150700
	migrationGeneratedAssetSourceWaitIndex   int64 = 20261114100000
	migrationGeneratedAssetCopyWaitIndex     int64 = 20261114110000
	migrationSceneMetadataDiscoveryRuns      int64 = 20261117090000
	migrationSceneDiscoveryRunsByJob         int64 = 20261118090000
	migrationJobClaimBackoff                 int64 = 20261118100000
	migrationSpriteBackupStills              int64 = 20261119090000
	migrationContentCategoryV2               int64 = 20261119120000
	migrationContentCategoryV2Repairs        int64 = 20261119130000
	migrationContentCategoryV3               int64 = 20261119140000
	migrationStudioProviderGalleries         int64 = 20261119150000
	migrationGeneratedAssetImageTone         int64 = 20261119200000
	migrationProcessingSummaryRetries        int64 = 20261119220000
	migrationPerformerPortraitGalleries      int64 = 20261119230000
	migrationMainImageRanking                int64 = 20261119230100
	migrationStudioMarks                     int64 = 20261119230200
	migrationProblemReports                  int64 = 20261120090000
	migrationProblemReportClaimLease         int64 = 20261120090100
	migrationGPUFileQuarantine               int64 = 20261122000000
	migrationGPUFileQuarantineRepair         int64 = 20261122000100
	// After the GPU quarantine repair (20261122000100); the performer identity migrations (20261124000000 on) follow.
	migrationStudioContentMemberships  int64 = 20261123000000
	migrationPerformerIdentity         int64 = 20261124000000
	migrationPerformerIdentityChecks   int64 = 20261124000100
	migrationPerformerIdentityBackfill int64 = 20261124000200
	migrationPerformerSplits           int64 = 20261124000300
	migrationRetiredProviderIDs        int64 = 20261124000400
	migrationPerformerIdentityActions  int64 = 20261124000500
	migrationPerformerProposalList     int64 = 20261124000600
	migrationPerformerIdentityRetries  int64 = 20261124000700
	migrationContentGenderExpiryIndex  int64 = 20261124000800
	migrationMetadataRefreshPriority   int64 = 20261124000900

	migrationSceneLinkSourceInferenceV2     int64 = 20261124001100
	migrationVerifyContentGenderIndex       int64 = 20261124001200
	migrationPerformerProposalPageOrder     int64 = 20261124002000
	migrationPerformerProposalPriority      int64 = 20261124002100
	migrationPreviewRefreshBacklog          int64 = 20261124002200
	migrationPreviewRefreshActive           int64 = 20261124002300
	migrationPerformerRehomes               int64 = 20261124002400
	migrationPerformerCastLookup            int64 = 20261124002500
	migrationPerformerRehomePriority        int64 = 20261124002600
	migrationDropPerformerProposalPageIndex int64 = 20261124003001
	migrationPerformerSceneSuppressions     int64 = 20261124003100
	migrationLibraryDeleteIndexes           int64 = 20261124003200
	migrationSceneMatchTransfers            int64 = 20261124003300
	migrationSceneTransferUndo              int64 = 20261124003400
	migrationScrubberPriority               int64 = 20261124003500
	migrationDevicePairings                 int64 = 20261128100000
	migrationPerformerStaysSeen             int64 = 20261129200000
	migrationMetadataConnectionSettings     int64 = 20261129210000
	migrationMetadataSceneCredits           int64 = 20261129210100
	migrationTimedActionVariants            int64 = 20261129220000
	migrationDeviceDownloads                int64 = 20261130100000
	migrationMarkerTitleLanguages           int64 = 20261201100000
	migrationGPUQuarantineTimeoutRelease    int64 = 20261202100000
	migrationPlaybackNetworkCaps            int64 = 20261203100000
	migrationSceneSearchDocuments           int64 = 20261205100000
	migrationSearchDocumentQueues           int64 = 20261205200000
	migrationSceneSearchDescriptions        int64 = 20261205230000
	migrationLocationContentTypes           int64 = 20261211100000
	migrationSourceOrganization             int64 = 20261211110000
	migrationProviderArtworkQueue           int64 = 20261211120000
	migrationNonSpriteQueue                 int64 = 20261212100000
	migrationRetryAssetQueue                int64 = 20261212110000
	migrationCompletedLookupWindow          int64 = 20261212120000
	migrationBrowseIndexes                  int64 = 20261212130000
	migrationBrowsePages                    int64 = 20261212140000
	migrationDurableBrowsePages             int64 = 20261212150000
	migrationImageSortKey                   int64 = 20261213000000
	migrationDiscoveryNameIndexes           int64 = 20261213010000
	migrationVisibleImageDate               int64 = 20261213013000
	migrationDiscoveryBrowseIndexes         int64 = 20261213020000
	migrationBrowseWriteCost                int64 = 20261213030000
	migrationSceneLength                    int64 = 20261224120000
	migrationSceneLengthIndexes             int64 = 20261224121000
	currentSchemaVersion                          = migrationSceneLengthIndexes
)

const defaultLibraryID = "00000000-0000-4000-8000-000000000001"

var contentGenderExpiryIndex = concurrentMigrationIndex{
	name:       "relational_metadata_claims_gender_observed_idx",
	table:      "relational_metadata_claims",
	definition: `USING btree (observed_at COLLATE "C") WHERE ((field_name)::text = 'gender'::text)`,
}

var performerProposalPriorityIndex = concurrentMigrationIndex{
	name:  "metadata_provider_match_candidates_proposal_priority_idx",
	table: "metadata_provider_match_candidates",
	definition: `USING btree (library_id, review_status, (
` + performerProposalPrioritySQL + `), id) WHERE ((match_kind)::text = ANY (ARRAY['performer_identity'::text, 'performer_tie'::text]))`,
}

type migration struct {
	version         int64
	name            string
	statements      []string
	repair          func(context.Context, *Database, *sql.Tx) error
	concurrentIndex *concurrentMigrationIndex
	indexes         []concurrentMigrationIndex
}

func (item migration) concurrentIndexes() []concurrentMigrationIndex {
	if item.concurrentIndex != nil {
		return []concurrentMigrationIndex{*item.concurrentIndex}
	}
	return item.indexes
}

var migrations = []migration{
	{
		version: migrationServerSettingsFoundation,
		name:    "server settings foundation",
		statements: []string{
			`CREATE TABLE server_settings (
				key VARCHAR(191) PRIMARY KEY,
				value TEXT NOT NULL,
				updated_at VARCHAR(35) NOT NULL
			)`,
		},
	},
	{
		version: migrationLibrarySources,
		name:    "library sources",
		statements: []string{
			`CREATE TABLE library_sources (
				id VARCHAR(36) PRIMARY KEY,
				name VARCHAR(120) NOT NULL,
				name_key VARCHAR(191) NOT NULL UNIQUE,
				kind VARCHAR(32) NOT NULL,
				locator TEXT NOT NULL,
				locator_hash VARCHAR(64) NOT NULL,
				enabled BOOLEAN NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (kind, locator_hash)
			)`,
			`CREATE INDEX library_sources_created_at_id_idx ON library_sources (created_at, id)`,
		},
	},
	{
		version: migrationMultiSourceLibraries,
		name:    "multi-source libraries",
		statements: []string{
			`CREATE TABLE libraries (
				id VARCHAR(36) PRIMARY KEY,
				name VARCHAR(120) NOT NULL,
				name_key VARCHAR(191) NOT NULL UNIQUE,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL
			)`,
			`INSERT INTO libraries (id, name, name_key, created_at, updated_at)
				VALUES ('00000000-0000-4000-8000-000000000001', 'Main Library', 'main library', '1970-01-01T00:00:00Z', '1970-01-01T00:00:00Z')`,
			`CREATE TABLE library_source_memberships (
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL UNIQUE,
				PRIMARY KEY (library_id, source_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE
			)`,
			`INSERT INTO library_source_memberships (library_id, source_id)
				SELECT '00000000-0000-4000-8000-000000000001', id FROM library_sources`,
			`CREATE INDEX library_source_memberships_library_id_idx ON library_source_memberships (library_id, source_id)`,
		},
	},
	{
		version: migrationLibraryScanInventory,
		name:    "library scan inventory",
		statements: []string{
			`CREATE TABLE media_blobs (
				id VARCHAR(36) PRIMARY KEY,
				sha256 VARCHAR(64) NOT NULL UNIQUE,
				size_bytes BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL
			)`,
			`CREATE TABLE file_locations (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				blob_id VARCHAR(36) NOT NULL,
				relative_path TEXT NOT NULL,
				path_hash VARCHAR(64) NOT NULL,
				size_bytes BIGINT NOT NULL,
				modified_at VARCHAR(35) NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (source_id, path_hash),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id)
			)`,
			`CREATE INDEX file_locations_library_id_idx ON file_locations (library_id, source_id)`,
			`CREATE TABLE scan_jobs (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				status VARCHAR(24) NOT NULL,
				active_key VARCHAR(36) UNIQUE,
				observed_files BIGINT NOT NULL,
				hashed_files BIGINT NOT NULL,
				failed_files BIGINT NOT NULL,
				bytes_hashed BIGINT NOT NULL,
				error_message TEXT,
				started_at VARCHAR(35),
				completed_at VARCHAR(35),
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX scan_jobs_library_created_idx ON scan_jobs (library_id, created_at, id)`,
			`CREATE TABLE scan_source_errors (
				scan_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				code VARCHAR(64) NOT NULL,
				message TEXT NOT NULL,
				PRIMARY KEY (scan_id, source_id, code),
				FOREIGN KEY (scan_id) REFERENCES scan_jobs(id) ON DELETE CASCADE
			)`,
		},
	},
	{
		version: migrationIncrementalInventory,
		name:    "incremental scan reconciliation",
		statements: []string{
			`ALTER TABLE scan_jobs ADD COLUMN unchanged_files BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE scan_jobs ADD COLUMN missing_files BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE file_locations ADD COLUMN last_scan_id VARCHAR(36)`,
			`ALTER TABLE file_locations ADD COLUMN available BOOLEAN NOT NULL DEFAULT TRUE`,
			`ALTER TABLE file_locations ADD COLUMN missing_at VARCHAR(35)`,
			`CREATE INDEX file_locations_reconcile_idx ON file_locations (library_id, source_id, available, last_scan_id)`,
		},
	},
	{
		version: migrationMediaInspection,
		name:    "technical media inspection",
		statements: []string{
			`CREATE TABLE media_inspections (
				blob_id VARCHAR(36) PRIMARY KEY,
				status VARCHAR(24) NOT NULL,
				attempt_count BIGINT NOT NULL,
				container VARCHAR(160),
				duration_ms BIGINT,
				video_codec VARCHAR(80),
				width BIGINT,
				height BIGINT,
				frame_rate VARCHAR(40),
				audio_streams_json TEXT NOT NULL,
				projection VARCHAR(80),
				stereo_mode VARCHAR(80),
				hardware_acceleration_used BOOLEAN NOT NULL,
				error_code VARCHAR(64),
				error_message TEXT,
				started_at VARCHAR(35),
				inspected_at VARCHAR(35),
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX media_inspections_status_idx ON media_inspections (status, created_at, blob_id)`,
			`INSERT INTO media_inspections (blob_id, status, attempt_count, audio_streams_json,
				hardware_acceleration_used, created_at, updated_at)
				SELECT id, 'pending', 0, '[]', FALSE, created_at, created_at FROM media_blobs`,
		},
	},
	{
		version: migrationCanonicalMediaGraph,
		name:    "canonical media graph",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS scenes (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				title VARCHAR(500) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scenes_library_created_idx ON scenes (library_id, created_at, id)`,
			`CREATE TABLE IF NOT EXISTS editions (
				id VARCHAR(36) PRIMARY KEY,
				scene_id VARCHAR(36) NOT NULL,
				position BIGINT NOT NULL,
				name VARCHAR(240) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS editions_scene_position_idx ON editions (scene_id, position, id)`,
			`CREATE TABLE IF NOT EXISTS presentations (
				id VARCHAR(36) PRIMARY KEY,
				edition_id VARCHAR(36) NOT NULL,
				position BIGINT NOT NULL,
				kind VARCHAR(64) NOT NULL,
				projection VARCHAR(80) NOT NULL,
				horizontal_fov DOUBLE PRECISION NOT NULL,
				vertical_fov DOUBLE PRECISION NOT NULL,
				stereo_layout VARCHAR(64) NOT NULL,
				eye_order VARCHAR(64) NOT NULL,
				lens_profile VARCHAR(191) NOT NULL,
				flat_view_mode VARCHAR(64) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (edition_id) REFERENCES editions(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS presentations_edition_position_idx ON presentations (edition_id, position, id)`,
			`CREATE TABLE IF NOT EXISTS renditions (
				id VARCHAR(36) PRIMARY KEY,
				presentation_id VARCHAR(36) NOT NULL,
				blob_id VARCHAR(36) NOT NULL,
				position BIGINT NOT NULL,
				label VARCHAR(240) NOT NULL,
				container VARCHAR(160) NOT NULL,
				video_codec VARCHAR(80) NOT NULL,
				audio_codec VARCHAR(80) NOT NULL,
				width BIGINT NOT NULL,
				height BIGINT NOT NULL,
				bitrate BIGINT NOT NULL,
				duration_ms BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (presentation_id) REFERENCES presentations(id) ON DELETE CASCADE,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id)
			)`,
			`CREATE INDEX IF NOT EXISTS renditions_presentation_position_idx ON renditions (presentation_id, position, id)`,
			`CREATE INDEX IF NOT EXISTS renditions_blob_idx ON renditions (blob_id, id)`,
			`CREATE TABLE IF NOT EXISTS scene_external_aliases (
				namespace VARCHAR(120) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (namespace, external_id),
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scene_external_aliases_scene_idx ON scene_external_aliases (scene_id, namespace, external_id)`,
		},
	},
	{
		version: migrationScannerCatalogReconciliation,
		name:    "scanner catalog reconciliation",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS file_location_lineage (
				id VARCHAR(36) PRIMARY KEY,
				location_id VARCHAR(36) NOT NULL,
				from_blob_id VARCHAR(36) NOT NULL,
				to_blob_id VARCHAR(36) NOT NULL,
				scan_id VARCHAR(36) NOT NULL,
				observed_at VARCHAR(35) NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS file_location_lineage_location_idx
				ON file_location_lineage (location_id, observed_at, id)`,
			`CREATE TABLE IF NOT EXISTS projection_evidence (
				presentation_id VARCHAR(36) PRIMARY KEY,
				value VARCHAR(80) NOT NULL,
				origin VARCHAR(64) NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				review_status VARCHAR(24) NOT NULL,
				available BOOLEAN NOT NULL DEFAULT TRUE,
				observed_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (presentation_id) REFERENCES presentations(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS projection_evidence_review_idx
				ON projection_evidence (review_status, observed_at, presentation_id)`,
			`CREATE TABLE IF NOT EXISTS scanner_renditions (
				library_id VARCHAR(36) NOT NULL,
				blob_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				presentation_id VARCHAR(36) NOT NULL,
				rendition_id VARCHAR(36) NOT NULL,
				managed BOOLEAN NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (library_id, blob_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id),
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (presentation_id) REFERENCES presentations(id) ON DELETE CASCADE,
				FOREIGN KEY (rendition_id) REFERENCES renditions(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scanner_renditions_scene_idx
				ON scanner_renditions (scene_id, rendition_id)`,
			`CREATE TABLE IF NOT EXISTS catalog_transfer_events (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				presentation_id VARCHAR(36) NOT NULL,
				rendition_id VARCHAR(36) NOT NULL,
				from_blob_id VARCHAR(36) NOT NULL,
				to_blob_id VARCHAR(36) NOT NULL,
				reason VARCHAR(80) NOT NULL,
				occurred_at VARCHAR(35) NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS catalog_transfer_events_rendition_idx
				ON catalog_transfer_events (rendition_id, occurred_at, id)`,
		},
	},
	{
		version: migrationRelationalCatalogEntities,
		name:    "relational catalog entities",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS catalog_entities (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				kind VARCHAR(24) NOT NULL,
				name VARCHAR(240) NOT NULL,
				name_key VARCHAR(240) NOT NULL,
				description TEXT NOT NULL,
				parent_id VARCHAR(36),
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (parent_id) REFERENCES catalog_entities(id) ON DELETE SET NULL
			)`,
			`CREATE INDEX IF NOT EXISTS catalog_entities_library_kind_name_idx
				ON catalog_entities (library_id, kind, name_key, id)`,
			`CREATE INDEX IF NOT EXISTS catalog_entities_parent_idx ON catalog_entities (parent_id, name_key, id)`,
			`CREATE TABLE IF NOT EXISTS scene_entity_relationships (
				scene_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				position BIGINT NOT NULL,
				PRIMARY KEY (scene_id, entity_id),
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scene_entity_relationships_entity_idx
				ON scene_entity_relationships (entity_id, scene_id)`,
			`CREATE TABLE IF NOT EXISTS group_scene_memberships (
				group_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				position BIGINT NOT NULL,
				PRIMARY KEY (group_id, scene_id),
				UNIQUE (group_id, position),
				FOREIGN KEY (group_id) REFERENCES catalog_entities(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE IF NOT EXISTS scene_markers (
				id VARCHAR(36) PRIMARY KEY,
				scene_id VARCHAR(36) NOT NULL,
				title VARCHAR(240) NOT NULL,
				start_ms BIGINT NOT NULL,
				end_ms BIGINT,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scene_markers_scene_time_idx ON scene_markers (scene_id, start_ms, id)`,
			`CREATE TABLE IF NOT EXISTS marker_tags (
				marker_id VARCHAR(36) NOT NULL,
				tag_id VARCHAR(36) NOT NULL,
				PRIMARY KEY (marker_id, tag_id),
				FOREIGN KEY (marker_id) REFERENCES scene_markers(id) ON DELETE CASCADE,
				FOREIGN KEY (tag_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE IF NOT EXISTS catalog_entity_aliases (
				library_id VARCHAR(36) NOT NULL,
				namespace VARCHAR(120) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (library_id, namespace, external_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS catalog_entity_aliases_entity_idx
				ON catalog_entity_aliases (entity_id, namespace, external_id)`,
			`CREATE TABLE IF NOT EXISTS relational_metadata_claims (
				id VARCHAR(36) PRIMARY KEY,
				entity_id VARCHAR(36) NOT NULL,
				field_name VARCHAR(80) NOT NULL,
				value_json TEXT NOT NULL,
				provider VARCHAR(120) NOT NULL,
				provider_version VARCHAR(80) NOT NULL,
				evidence_json TEXT NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				authority BIGINT NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS relational_metadata_claims_entity_field_idx
				ON relational_metadata_claims (entity_id, field_name, authority, observed_at, id)`,
			`CREATE TABLE IF NOT EXISTS catalog_entity_merge_events (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				kind VARCHAR(24) NOT NULL,
				destination_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				reason VARCHAR(120) NOT NULL,
				occurred_at VARCHAR(35) NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS catalog_entity_merge_events_identity_idx
				ON catalog_entity_merge_events (destination_id, source_id, occurred_at, id)`,
		},
	},
	{
		version: migrationMetadataProvidersResolution,
		name:    "metadata providers and resolution",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS metadata_providers (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				provider_key VARCHAR(120) NOT NULL,
				name VARCHAR(240) NOT NULL,
				provider_version VARCHAR(80) NOT NULL,
				endpoint TEXT NOT NULL,
				secret_reference VARCHAR(191) NOT NULL,
				allowed_fields_json TEXT NOT NULL,
				enabled BOOLEAN NOT NULL,
				outbound_enabled BOOLEAN NOT NULL,
				include_drafts BOOLEAN NOT NULL,
				include_fingerprints BOOLEAN NOT NULL,
				timeout_ms BIGINT NOT NULL,
				max_retries BIGINT NOT NULL,
				max_result_bytes BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (library_id, provider_key),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS metadata_providers_library_idx
				ON metadata_providers (library_id, provider_key, id)`,
			`CREATE TABLE IF NOT EXISTS metadata_provider_events (
				id VARCHAR(36) PRIMARY KEY,
				provider_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				action VARCHAR(40) NOT NULL,
				actor VARCHAR(191) NOT NULL,
				entity_id VARCHAR(36),
				detail_json TEXT NOT NULL,
				occurred_at VARCHAR(35) NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS metadata_provider_events_provider_idx
				ON metadata_provider_events (provider_id, occurred_at, id)`,
			`CREATE TABLE IF NOT EXISTS metadata_overrides (
				id VARCHAR(36) PRIMARY KEY,
				entity_id VARCHAR(36) NOT NULL,
				field_name VARCHAR(80) NOT NULL,
				value_json TEXT NOT NULL,
				actor VARCHAR(191) NOT NULL,
				active_key VARCHAR(16),
				created_at VARCHAR(35) NOT NULL,
				cleared_at VARCHAR(35),
				cleared_by VARCHAR(191) NOT NULL,
				UNIQUE (entity_id, field_name, active_key),
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS metadata_overrides_entity_field_idx
				ON metadata_overrides (entity_id, field_name, created_at, id)`,
		},
	},
	{
		version: migrationDedupeEvidenceDecisions,
		name:    "dedupe evidence and decisions",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS dedupe_candidates (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				left_scene_id VARCHAR(36) NOT NULL,
				right_scene_id VARCHAR(36) NOT NULL,
				suggested_relationship VARCHAR(32) NOT NULL,
				score DOUBLE PRECISION NOT NULL,
				evidence_revision BIGINT NOT NULL,
				review_status VARCHAR(24) NOT NULL,
				classification VARCHAR(32) NOT NULL,
				reviewed_revision BIGINT NOT NULL,
				updated_unix_nano BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (library_id, left_scene_id, right_scene_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (left_scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (right_scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS dedupe_candidates_library_status_idx
				ON dedupe_candidates (library_id, review_status, updated_unix_nano, id)`,
			`CREATE TABLE IF NOT EXISTS dedupe_evidence (
				id VARCHAR(36) PRIMARY KEY,
				candidate_id VARCHAR(36) NOT NULL,
				evidence_key VARCHAR(64) NOT NULL,
				kind VARCHAR(32) NOT NULL,
				algorithm VARCHAR(120) NOT NULL,
				algorithm_version VARCHAR(80) NOT NULL,
				score DOUBLE PRECISION NOT NULL,
				observations_json TEXT NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				UNIQUE (candidate_id, evidence_key),
				FOREIGN KEY (candidate_id) REFERENCES dedupe_candidates(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS dedupe_evidence_candidate_idx
				ON dedupe_evidence (candidate_id, created_at, id)`,
			`CREATE TABLE IF NOT EXISTS dedupe_decision_events (
				id VARCHAR(36) PRIMARY KEY,
				candidate_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				left_scene_id VARCHAR(36) NOT NULL,
				right_scene_id VARCHAR(36) NOT NULL,
				decision VARCHAR(24) NOT NULL,
				classification VARCHAR(32) NOT NULL,
				actor VARCHAR(191) NOT NULL,
				reason VARCHAR(500) NOT NULL,
				evidence_revision BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS dedupe_decision_events_candidate_idx
				ON dedupe_decision_events (candidate_id, created_at, id)`,
		},
	},
	{
		version: migrationDurableOperationalJobs,
		name:    "durable operational jobs",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS operational_jobs (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				job_type VARCHAR(48) NOT NULL,
				idempotency_key VARCHAR(128),
				parent_job_id VARCHAR(36),
				status VARCHAR(24) NOT NULL,
				progress_current BIGINT NOT NULL,
				progress_total BIGINT NOT NULL,
				progress_unit VARCHAR(40) NOT NULL,
				attempt BIGINT NOT NULL,
				max_attempts BIGINT NOT NULL,
				lease_owner VARCHAR(191) NOT NULL,
				lease_expires_at VARCHAR(35),
				cancellation_requested_at VARCHAR(35),
				result_json TEXT NOT NULL,
				error_code VARCHAR(64) NOT NULL,
				error_message VARCHAR(1000) NOT NULL,
				next_event_sequence BIGINT NOT NULL,
				started_at VARCHAR(35),
				completed_at VARCHAR(35),
				updated_unix_nano BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (library_id, job_type, idempotency_key),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (parent_job_id) REFERENCES operational_jobs(id) ON DELETE SET NULL
			)`,
			`CREATE INDEX IF NOT EXISTS operational_jobs_library_status_idx
				ON operational_jobs (library_id, status, updated_unix_nano, id)`,
			`CREATE INDEX IF NOT EXISTS operational_jobs_claim_idx
				ON operational_jobs (job_type, status, lease_expires_at, created_at, id)`,
			`CREATE TABLE IF NOT EXISTS operational_job_events (
				id VARCHAR(36) PRIMARY KEY,
				job_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				sequence_number BIGINT NOT NULL,
				event_type VARCHAR(40) NOT NULL,
				status VARCHAR(24) NOT NULL,
				progress_current BIGINT NOT NULL,
				progress_total BIGINT NOT NULL,
				progress_unit VARCHAR(40) NOT NULL,
				detail_json TEXT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				UNIQUE (job_id, sequence_number),
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS operational_job_events_reconnect_idx
				ON operational_job_events (job_id, sequence_number)`,
			`CREATE TABLE IF NOT EXISTS operational_job_subtasks (
				id VARCHAR(36) PRIMARY KEY,
				job_id VARCHAR(36) NOT NULL,
				subtask_key VARCHAR(80) NOT NULL,
				label VARCHAR(160) NOT NULL,
				status VARCHAR(24) NOT NULL,
				progress_current BIGINT NOT NULL,
				progress_total BIGINT NOT NULL,
				error_code VARCHAR(64) NOT NULL,
				error_message VARCHAR(1000) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (job_id, subtask_key),
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS operational_job_subtasks_job_idx
				ON operational_job_subtasks (job_id, created_at, id)`,
			`INSERT INTO operational_jobs (id, library_id, job_type, idempotency_key, parent_job_id,
				status, progress_current, progress_total, progress_unit, attempt, max_attempts, lease_owner,
				lease_expires_at, cancellation_requested_at, result_json, error_code, error_message,
				next_event_sequence, started_at, completed_at, updated_unix_nano, created_at, updated_at)
				SELECT id, library_id, 'library_scan', NULL, NULL,
				CASE WHEN status = 'completed' THEN 'succeeded' ELSE status END,
				observed_files, 0, 'files', CASE WHEN started_at IS NULL THEN 0 ELSE 1 END, 1, '', NULL,
				CASE WHEN status = 'cancelling' THEN updated_at ELSE NULL END, '{}',
				CASE WHEN status = 'failed' THEN 'scan_failed' ELSE '' END, COALESCE(error_message, ''),
				2, started_at, completed_at, 1, created_at, updated_at FROM scan_jobs`,
			`INSERT INTO operational_job_events (id, job_id, library_id, sequence_number, event_type,
				status, progress_current, progress_total, progress_unit, detail_json, created_at)
				SELECT id, id, library_id, 1, 'migrated',
				CASE WHEN status = 'completed' THEN 'succeeded' ELSE status END,
				observed_files, 0, 'files', '{}', updated_at FROM scan_jobs`,
		},
	},
	{
		version: migrationAssistedCurationProvenance,
		name:    "assisted curation previews and provenance",
		statements: []string{
			`ALTER TABLE operational_jobs ADD COLUMN request_json TEXT NOT NULL DEFAULT '{}'`,
			`CREATE TABLE IF NOT EXISTS assisted_curation_previews (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				preview_type VARCHAR(24) NOT NULL,
				parser_name VARCHAR(80) NOT NULL,
				parser_version VARCHAR(40) NOT NULL,
				scope_json TEXT NOT NULL,
				evidence_digest VARCHAR(64) NOT NULL,
				scene_count BIGINT NOT NULL,
				proposal_count BIGINT NOT NULL,
				conflict_count BIGINT NOT NULL,
				field_count BIGINT NOT NULL,
				relation_count BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS assisted_curation_previews_library_idx
				ON assisted_curation_previews (library_id, created_at, id)`,
			`CREATE TABLE IF NOT EXISTS assisted_curation_proposals (
				id VARCHAR(36) PRIMARY KEY,
				preview_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				position BIGINT NOT NULL,
				proposal_kind VARCHAR(24) NOT NULL,
				field_name VARCHAR(80) NOT NULL,
				target_entity_id VARCHAR(36),
				target_kind VARCHAR(24) NOT NULL,
				target_name VARCHAR(160) NOT NULL,
				relationship_present BOOLEAN NOT NULL,
				value_json TEXT NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				conflict BOOLEAN NOT NULL,
				conflict_reason VARCHAR(500) NOT NULL,
				evidence_origin VARCHAR(40) NOT NULL,
				evidence_version VARCHAR(40) NOT NULL,
				evidence_input_digest VARCHAR(64) NOT NULL,
				evidence_filename VARCHAR(500) NOT NULL,
				evidence_matched_value VARCHAR(160) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				UNIQUE (preview_id, position),
				FOREIGN KEY (preview_id) REFERENCES assisted_curation_previews(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (target_entity_id) REFERENCES catalog_entities(id) ON DELETE SET NULL
			)`,
			`CREATE INDEX IF NOT EXISTS assisted_curation_proposals_preview_idx
				ON assisted_curation_proposals (preview_id, position, id)`,
			`CREATE TABLE IF NOT EXISTS scene_metadata_claims (
				id VARCHAR(36) PRIMARY KEY,
				scene_id VARCHAR(36) NOT NULL,
				field_name VARCHAR(80) NOT NULL,
				value_json TEXT NOT NULL,
				provider VARCHAR(120) NOT NULL,
				provider_version VARCHAR(40) NOT NULL,
				evidence_json TEXT NOT NULL,
				evidence_digest VARCHAR(64) NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				authority BIGINT NOT NULL,
				preview_id VARCHAR(36) NOT NULL,
				job_id VARCHAR(36) NOT NULL,
				actor VARCHAR(191) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				UNIQUE (scene_id, field_name, provider, provider_version, evidence_digest),
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (preview_id) REFERENCES assisted_curation_previews(id) ON DELETE CASCADE,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scene_metadata_claims_scene_idx
				ON scene_metadata_claims (scene_id, field_name, created_at, id)`,
			`CREATE TABLE IF NOT EXISTS scene_catalog_entity_claims (
				id VARCHAR(36) PRIMARY KEY,
				scene_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				provider VARCHAR(120) NOT NULL,
				provider_version VARCHAR(40) NOT NULL,
				evidence_json TEXT NOT NULL,
				evidence_digest VARCHAR(64) NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				relationship_created BOOLEAN NOT NULL,
				preview_id VARCHAR(36) NOT NULL,
				job_id VARCHAR(36) NOT NULL,
				actor VARCHAR(191) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				UNIQUE (scene_id, entity_id, provider, provider_version, evidence_digest),
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE,
				FOREIGN KEY (preview_id) REFERENCES assisted_curation_previews(id) ON DELETE CASCADE,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scene_catalog_entity_claims_scene_idx
				ON scene_catalog_entity_claims (scene_id, entity_id, created_at, id)`,
		},
	},
	{
		version: migrationRedactedAuthorizationAudit,
		name:    "redacted authorization audit",
		statements: []string{
			`CREATE TABLE authorization_audit_events (
				id VARCHAR(36) PRIMARY KEY,
				actor_kind VARCHAR(24) NOT NULL,
				actor_subject_digest VARCHAR(64) NOT NULL,
				actor_role VARCHAR(24) NOT NULL,
				action VARCHAR(160) NOT NULL,
				outcome VARCHAR(24) NOT NULL,
				request_id VARCHAR(64) NOT NULL,
				created_at VARCHAR(35) NOT NULL
			)`,
			`CREATE INDEX authorization_audit_events_created_idx
				ON authorization_audit_events (created_at, id)`,
		},
	},
	{
		version: migrationGeneratedAssetIdentity,
		name:    "generated asset identity",
		statements: []string{
			`CREATE TABLE generated_assets (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				blob_id VARCHAR(36) NOT NULL,
				asset_type VARCHAR(40) NOT NULL,
				generator_version VARCHAR(40) NOT NULL,
				parameters_json TEXT NOT NULL,
				identity_digest VARCHAR(64) NOT NULL,
				status VARCHAR(24) NOT NULL,
				storage_key VARCHAR(191),
				checksum VARCHAR(64),
				size_bytes BIGINT,
				attempt_count BIGINT NOT NULL,
				error_code VARCHAR(64),
				error_message TEXT,
				job_id VARCHAR(36),
				stale_at VARCHAR(35),
				completed_at VARCHAR(35),
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id) ON DELETE CASCADE,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE SET NULL,
				UNIQUE (library_id, identity_digest)
			)`,
			`CREATE INDEX generated_assets_library_status_idx ON generated_assets (library_id, status, created_at, id)`,
			`CREATE TABLE generated_asset_attempts (
				id VARCHAR(36) PRIMARY KEY,
				asset_id VARCHAR(36) NOT NULL,
				job_id VARCHAR(36) NOT NULL,
				attempt BIGINT NOT NULL,
				executor VARCHAR(40) NOT NULL,
				capability_key VARCHAR(191) NOT NULL,
				status VARCHAR(24) NOT NULL,
				error_code VARCHAR(64),
				error_message TEXT,
				started_at VARCHAR(35) NOT NULL,
				completed_at VARCHAR(35),
				FOREIGN KEY (asset_id) REFERENCES generated_assets(id) ON DELETE CASCADE,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX generated_asset_attempts_asset_idx ON generated_asset_attempts (asset_id, attempt, id)`,
		},
	},
	{
		version: migrationImageGalleryCatalog,
		name:    "image and gallery catalog",
		statements: []string{
			`CREATE TABLE catalog_images (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				blob_id VARCHAR(36),
				blob_sha256 VARCHAR(64) NOT NULL,
				identity_namespace VARCHAR(80) NOT NULL,
				identity_key VARCHAR(191) NOT NULL,
				title VARCHAR(160) NOT NULL,
				description TEXT NOT NULL,
				captured_at VARCHAR(35),
				width BIGINT NOT NULL,
				height BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id) ON DELETE SET NULL,
				UNIQUE (library_id, identity_namespace, identity_key)
			)`,
			`CREATE INDEX catalog_images_library_created_idx ON catalog_images (library_id, created_at, id)`,
			`CREATE TABLE archive_image_locations (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				archive_location_id VARCHAR(36) NOT NULL,
				archive_blob_id VARCHAR(36) NOT NULL,
				member_blob_id VARCHAR(36) NOT NULL,
				image_id VARCHAR(36) NOT NULL,
				member_path TEXT NOT NULL,
				member_path_hash VARCHAR(64) NOT NULL,
				size_bytes BIGINT NOT NULL,
				position BIGINT NOT NULL,
				available BOOLEAN NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				last_scan_id VARCHAR(36) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE,
				FOREIGN KEY (archive_location_id) REFERENCES file_locations(id) ON DELETE CASCADE,
				FOREIGN KEY (archive_blob_id) REFERENCES media_blobs(id) ON DELETE CASCADE,
				FOREIGN KEY (member_blob_id) REFERENCES media_blobs(id) ON DELETE CASCADE,
				FOREIGN KEY (image_id) REFERENCES catalog_images(id) ON DELETE CASCADE,
				UNIQUE (archive_location_id, member_path_hash)
			)`,
			`CREATE INDEX archive_image_locations_image_idx
				ON archive_image_locations (library_id, image_id, available, position)`,
			`CREATE TABLE catalog_galleries (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				identity_namespace VARCHAR(80) NOT NULL,
				identity_key VARCHAR(191) NOT NULL,
				name VARCHAR(160) NOT NULL,
				description TEXT NOT NULL,
				gallery_kind VARCHAR(24) NOT NULL,
				origin_digest VARCHAR(64) NOT NULL,
				cover_image_id VARCHAR(36),
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (cover_image_id) REFERENCES catalog_images(id) ON DELETE SET NULL,
				UNIQUE (library_id, identity_namespace, identity_key)
			)`,
			`CREATE INDEX catalog_galleries_library_created_idx ON catalog_galleries (library_id, created_at, id)`,
			`CREATE TABLE scanner_folder_galleries (
				gallery_id VARCHAR(36) PRIMARY KEY,
				source_id VARCHAR(36) NOT NULL,
				directory_path TEXT NOT NULL,
				FOREIGN KEY (gallery_id) REFERENCES catalog_galleries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX scanner_folder_galleries_source_idx ON scanner_folder_galleries (source_id, gallery_id)`,
			`CREATE TABLE gallery_chapters (
				gallery_id VARCHAR(36) NOT NULL,
				chapter_index BIGINT NOT NULL,
				title VARCHAR(160) NOT NULL,
				PRIMARY KEY (gallery_id, chapter_index),
				FOREIGN KEY (gallery_id) REFERENCES catalog_galleries(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE gallery_items (
				gallery_id VARCHAR(36) NOT NULL,
				image_id VARCHAR(36) NOT NULL,
				position BIGINT NOT NULL,
				chapter_index BIGINT,
				PRIMARY KEY (gallery_id, position),
				FOREIGN KEY (gallery_id) REFERENCES catalog_galleries(id) ON DELETE CASCADE,
				FOREIGN KEY (image_id) REFERENCES catalog_images(id) ON DELETE RESTRICT
			)`,
			`CREATE INDEX gallery_items_image_idx ON gallery_items (image_id, gallery_id, position)`,
			`CREATE TABLE image_catalog_entities (
				image_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				PRIMARY KEY (image_id, entity_id),
				FOREIGN KEY (image_id) REFERENCES catalog_images(id) ON DELETE CASCADE,
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE gallery_catalog_entities (
				gallery_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				PRIMARY KEY (gallery_id, entity_id),
				FOREIGN KEY (gallery_id) REFERENCES catalog_galleries(id) ON DELETE CASCADE,
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE catalog_relationship_evidence (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				target_kind VARCHAR(24) NOT NULL,
				target_id VARCHAR(36) NOT NULL,
				namespace VARCHAR(80) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				evidence_json TEXT NOT NULL,
				resolved_entity_id VARCHAR(36),
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (resolved_entity_id) REFERENCES catalog_entities(id) ON DELETE SET NULL,
				UNIQUE (target_kind, target_id, namespace, external_id)
			)`,
			`CREATE INDEX catalog_relationship_evidence_target_idx
				ON catalog_relationship_evidence (target_kind, target_id, created_at, id)`,
		},
	},
	{
		version: migrationCatalogArtworkBindings,
		name:    "catalog artwork bindings",
		statements: []string{
			`CREATE TABLE catalog_artwork_bindings (
				library_id VARCHAR(36) NOT NULL,
				target_kind VARCHAR(24) NOT NULL,
				target_id VARCHAR(36) NOT NULL,
				role VARCHAR(24) NOT NULL,
				asset_id VARCHAR(36) NOT NULL,
				recipe_version VARCHAR(40) NOT NULL,
				selected_by VARCHAR(191) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (library_id, target_kind, target_id, role),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (asset_id) REFERENCES generated_assets(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX catalog_artwork_asset_idx ON catalog_artwork_bindings (asset_id)`,
		},
	},
	{
		version: migrationEditionMarkerTimings,
		name:    "edition marker timings",
		statements: []string{
			`CREATE TABLE scene_marker_edition_timings (
				marker_id VARCHAR(36) NOT NULL,
				edition_id VARCHAR(36) NOT NULL,
				start_ms BIGINT NOT NULL,
				end_ms BIGINT,
				PRIMARY KEY (marker_id, edition_id),
				FOREIGN KEY (marker_id) REFERENCES scene_markers(id) ON DELETE CASCADE,
				FOREIGN KEY (edition_id) REFERENCES editions(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX scene_marker_edition_timings_edition_idx
				ON scene_marker_edition_timings (edition_id, start_ms, marker_id)`,
		},
	},
	{
		version: migrationSeekAssetRenditionLinks,
		name:    "seek asset rendition links",
		statements: []string{
			`CREATE TABLE generated_asset_renditions (
				asset_id VARCHAR(36) PRIMARY KEY,
				rendition_id VARCHAR(36) NOT NULL,
				FOREIGN KEY (asset_id) REFERENCES generated_assets(id) ON DELETE CASCADE,
				FOREIGN KEY (rendition_id) REFERENCES renditions(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX generated_asset_renditions_lookup_idx
				ON generated_asset_renditions (rendition_id, asset_id)`,
		},
	},
	{
		version: migrationPlaybackSessions,
		name:    "opaque playback sessions",
		statements: []string{
			`CREATE TABLE playback_sessions (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				edition_id VARCHAR(36) NOT NULL,
				presentation_id VARCHAR(36) NOT NULL,
				rendition_id VARCHAR(36) NOT NULL,
				blob_id VARCHAR(36) NOT NULL,
				intent VARCHAR(16) NOT NULL,
				status VARCHAR(24) NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (edition_id) REFERENCES editions(id) ON DELETE CASCADE,
				FOREIGN KEY (presentation_id) REFERENCES presentations(id) ON DELETE CASCADE,
				FOREIGN KEY (rendition_id) REFERENCES renditions(id) ON DELETE CASCADE,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX playback_sessions_expiry_idx ON playback_sessions (expires_at, id)`,
		},
	},
	{
		version: migrationPlaybackResources,
		name:    "opaque playback resources",
		statements: []string{
			`CREATE TABLE playback_resources (
				id VARCHAR(36) PRIMARY KEY,
				session_id VARCHAR(36) NOT NULL,
				kind VARCHAR(24) NOT NULL,
				sequence_number INTEGER NOT NULL,
				storage_key VARCHAR(512) NOT NULL,
				content_type VARCHAR(128) NOT NULL,
				size_bytes BIGINT NOT NULL,
				checksum_sha256 VARCHAR(64) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				UNIQUE (session_id, kind, sequence_number),
				FOREIGN KEY (session_id) REFERENCES playback_sessions(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX playback_resources_session_idx
				ON playback_resources (session_id, kind, sequence_number, id)`,
		},
	},
	{
		version: migrationPlaybackExecutionPlans,
		name:    "playback execution plans",
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN view_mode VARCHAR(24) NOT NULL DEFAULT 'native'`,
			`ALTER TABLE playback_sessions ADD COLUMN projection VARCHAR(80) NOT NULL DEFAULT 'rectilinear'`,
			`ALTER TABLE playback_sessions ADD COLUMN stereo_layout VARCHAR(64) NOT NULL DEFAULT 'mono'`,
			`ALTER TABLE playback_sessions ADD COLUMN horizontal_fov DOUBLE PRECISION NOT NULL DEFAULT 0`,
			`ALTER TABLE playback_sessions ADD COLUMN vertical_fov DOUBLE PRECISION NOT NULL DEFAULT 0`,
			`ALTER TABLE playback_sessions ADD COLUMN bitrate BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE playback_sessions ADD COLUMN executor VARCHAR(40) NOT NULL DEFAULT 'software'`,
			`ALTER TABLE playback_sessions ADD COLUMN capability_key VARCHAR(191) NOT NULL DEFAULT ''`,
		},
	},
	{
		version: migrationPlaybackReplicaSelection,
		name:    "playback replica selection",
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN selected_location_id VARCHAR(36) NOT NULL DEFAULT ''`,
			`CREATE INDEX playback_sessions_selected_location_idx
				ON playback_sessions (selected_location_id, id)`,
		},
	},
	{
		version: migrationPlaybackExecutorDevice,
		name:    "playback executor device",
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN executor_device VARCHAR(191) NOT NULL DEFAULT ''`,
		},
	},
	{
		version: migrationPlaybackSessionOwnership,
		name:    "playback session ownership",
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN owner_subject_digest VARCHAR(64) NOT NULL DEFAULT ''`,
			`CREATE INDEX playback_sessions_owner_idx ON playback_sessions (owner_subject_digest, id)`,
		},
	},
	{
		version: migrationPlaybackStreamPlans,
		name:    "playback stream plans",
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN stream_plan_json TEXT NOT NULL DEFAULT '{}'`,
			`ALTER TABLE media_inspections ADD COLUMN subtitle_codec VARCHAR(80) NOT NULL DEFAULT ''`,
			`ALTER TABLE media_inspections ADD COLUMN hdr_format VARCHAR(80) NOT NULL DEFAULT ''`,
			`ALTER TABLE media_inspections ADD COLUMN bit_depth BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE renditions ADD COLUMN subtitle_codec VARCHAR(80) NOT NULL DEFAULT ''`,
			`ALTER TABLE renditions ADD COLUMN hdr_format VARCHAR(80) NOT NULL DEFAULT ''`,
			`ALTER TABLE renditions ADD COLUMN bit_depth BIGINT NOT NULL DEFAULT 0`,
			`UPDATE media_inspections SET status = 'pending', started_at = NULL, inspected_at = NULL,
				updated_at = '1970-01-01T00:00:00Z' WHERE status = 'completed'`,
		},
	},
	{
		version: migrationCatalogEventOutbox,
		name:    "transactional catalog event outbox",
		statements: []string{
			`CREATE TABLE catalog_event_sequence (
				id INTEGER PRIMARY KEY,
				value BIGINT NOT NULL
			)`,
			`INSERT INTO catalog_event_sequence (id, value) VALUES (1, 0)`,
			`CREATE TABLE catalog_event_outbox (
				id VARCHAR(36) PRIMARY KEY,
				event_type VARCHAR(160) NOT NULL,
				origin VARCHAR(160) NOT NULL,
				transaction_id VARCHAR(160) NOT NULL,
				ordering_key VARCHAR(240) NOT NULL,
				sequence BIGINT NOT NULL UNIQUE,
				payload_json TEXT NOT NULL,
				occurred_at VARCHAR(35) NOT NULL,
				attempts INTEGER NOT NULL DEFAULT 0,
				last_error TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX catalog_event_outbox_sequence_idx
				ON catalog_event_outbox (sequence, id)`,
		},
	},
	{
		version: migrationMetadataProviderAdapters,
		name:    "metadata provider adapters",
		statements: []string{
			`ALTER TABLE metadata_providers ADD COLUMN adapter_kind VARCHAR(40) NOT NULL DEFAULT 'custom_json'`,
			`ALTER TABLE metadata_providers ADD COLUMN content_profile VARCHAR(24) NOT NULL DEFAULT 'unspecified'`,
			`ALTER TABLE metadata_providers ADD COLUMN request_budget INTEGER NOT NULL DEFAULT 25`,
			`ALTER TABLE metadata_providers ADD COLUMN auto_gallery_pull BOOLEAN NOT NULL DEFAULT FALSE`,
			`ALTER TABLE metadata_providers ADD COLUMN terms_accepted_at VARCHAR(35) NULL`,
			`CREATE TABLE scene_provider_metadata_claims (
				id VARCHAR(36) PRIMARY KEY,
				scene_id VARCHAR(36) NOT NULL,
				provider_id VARCHAR(36) NOT NULL,
				field_name VARCHAR(80) NOT NULL,
				value_json TEXT NOT NULL,
				evidence_json TEXT NOT NULL,
				evidence_digest VARCHAR(64) NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				authority BIGINT NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				UNIQUE (scene_id, provider_id, field_name, evidence_digest),
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX scene_provider_metadata_claims_scene_idx
				ON scene_provider_metadata_claims (scene_id, field_name, observed_at, id)`,
		},
	},
	{
		version: migrationMetadataProviderRefreshGovernance,
		name:    "metadata provider refresh governance",
		statements: []string{
			`ALTER TABLE metadata_providers ADD COLUMN image_hosts_json TEXT NOT NULL DEFAULT '[]'`,
			`CREATE TABLE metadata_provider_sync_state (
				provider_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				capability VARCHAR(80) NOT NULL,
				cursor_value VARCHAR(1024) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (provider_id, entity_id, capability),
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE metadata_provider_marker_items (
				id VARCHAR(36) PRIMARY KEY,
				provider_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				marker_id VARCHAR(36) NULL,
				claim_id VARCHAR(36) NOT NULL,
				title VARCHAR(240) NOT NULL,
				start_ms BIGINT NOT NULL,
				end_ms BIGINT NOT NULL,
				status VARCHAR(24) NOT NULL,
				policy VARCHAR(24) NOT NULL,
				evidence_json TEXT NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				reviewed_at VARCHAR(35) NULL,
				reviewed_by VARCHAR(191) NOT NULL DEFAULT '',
				removed_at VARCHAR(35) NULL,
				UNIQUE (provider_id, scene_id, external_id),
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (claim_id) REFERENCES scene_provider_metadata_claims(id) ON DELETE CASCADE,
				FOREIGN KEY (marker_id) REFERENCES scene_markers(id) ON DELETE SET NULL
			)`,
			`CREATE INDEX metadata_provider_marker_review_idx
				ON metadata_provider_marker_items (provider_id, scene_id, status, start_ms, id)`,
		},
	},
	{
		version: migrationMetadataMatchCandidates,
		name:    "metadata provider match review",
		statements: []string{
			`CREATE TABLE metadata_provider_match_candidates (
				id VARCHAR(36) PRIMARY KEY,
				provider_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				entity_kind VARCHAR(24) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				display_name VARCHAR(240) NOT NULL,
				evidence_json TEXT NOT NULL,
				review_status VARCHAR(24) NOT NULL,
				reviewed_by VARCHAR(191) NOT NULL DEFAULT '',
				observed_at VARCHAR(35) NOT NULL,
				reviewed_at VARCHAR(35) NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (provider_id, entity_id, external_id),
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX metadata_provider_match_review_idx
				ON metadata_provider_match_candidates (provider_id, entity_id, review_status, observed_at, id)`,
		},
	},
	{
		version: migrationMetadataPagedSync,
		name:    "metadata provider paged sync evidence",
		statements: []string{
			`CREATE TABLE metadata_provider_sync_seen (
				provider_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				capability VARCHAR(80) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (provider_id, entity_id, capability, external_id),
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE
			)`,
		},
	},
	{
		version: migrationMetadataMatchAvailability,
		name:    "metadata provider match availability",
		statements: []string{
			`ALTER TABLE metadata_provider_match_candidates ADD COLUMN available BOOLEAN NOT NULL DEFAULT TRUE`,
		},
	},
	{
		version: migrationProviderGalleryScenes,
		name:    "provider gallery scene relationships",
		statements: []string{
			`CREATE TABLE catalog_gallery_scenes (
				gallery_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (gallery_id, scene_id),
				FOREIGN KEY (gallery_id) REFERENCES catalog_galleries(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX catalog_gallery_scenes_scene_idx ON catalog_gallery_scenes (scene_id, gallery_id)`,
		},
	},
	{
		version: migrationMetadataRefreshTargets,
		name:    "metadata provider refresh targets",
		statements: []string{
			`CREATE TABLE metadata_provider_refresh_targets (
				provider_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				next_refresh_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (provider_id, entity_id),
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX metadata_provider_refresh_due_idx
				ON metadata_provider_refresh_targets (next_refresh_at, provider_id, entity_id)`,
		},
	},
	{
		version: migrationMetadataGalleryPolicy,
		name:    "metadata gallery refresh policy",
		statements: []string{
			`ALTER TABLE metadata_providers ADD COLUMN refresh_interval_hours BIGINT NOT NULL DEFAULT 24`,
			`CREATE TABLE metadata_provider_refresh_backfills (
				provider_id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				after_entity_id VARCHAR(36) NOT NULL DEFAULT '',
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE metadata_provider_relationship_ownership (
				provider_id VARCHAR(36) NOT NULL,
				target_kind VARCHAR(16) NOT NULL,
				target_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				active BOOLEAN NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (provider_id,target_kind,target_id,entity_id),
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX metadata_provider_relationship_target_idx
				ON metadata_provider_relationship_ownership (target_kind,target_id,entity_id)`,
			`CREATE TABLE catalog_manual_relationship_authority (
				target_kind VARCHAR(16) NOT NULL,
				target_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (target_kind,target_id,entity_id)
			)`,
			`INSERT INTO catalog_manual_relationship_authority (target_kind,target_id,entity_id,updated_at)
				SELECT 'image',image_id,entity_id,'1970-01-01T00:00:00Z' FROM image_catalog_entities`,
			`INSERT INTO catalog_manual_relationship_authority (target_kind,target_id,entity_id,updated_at)
				SELECT 'gallery',gallery_id,entity_id,'1970-01-01T00:00:00Z' FROM gallery_catalog_entities`,
		},
	},
	{
		version: migrationTimedActionSidecars,
		name:    "timed action sidecars",
		statements: []string{
			`ALTER TABLE file_locations ADD COLUMN timed_action_binding_key_hash VARCHAR(64) NOT NULL DEFAULT ''`,
			`ALTER TABLE playback_resources ADD COLUMN metadata_json TEXT NOT NULL DEFAULT '{}'`,
			`CREATE INDEX file_locations_timed_action_binding_idx
				ON file_locations (source_id, timed_action_binding_key_hash, available, id)`,
			`CREATE TABLE timed_action_assets (
				id VARCHAR(36) PRIMARY KEY,
				blob_id VARCHAR(36) NOT NULL UNIQUE,
				format VARCHAR(32) NOT NULL,
				detected_version VARCHAR(40) NOT NULL,
				byte_size BIGINT NOT NULL,
				action_count BIGINT NOT NULL,
				first_at_ms BIGINT NOT NULL,
				last_at_ms BIGINT NOT NULL,
				position_min BIGINT NOT NULL,
				position_max BIGINT NOT NULL,
				parse_status VARCHAR(24) NOT NULL,
				diagnostic_code VARCHAR(64) NOT NULL,
				parser_version VARCHAR(40) NOT NULL,
				normalized_actions_json TEXT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE timed_action_locations (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				asset_id VARCHAR(36) NOT NULL,
				axis VARCHAR(24) NOT NULL,
				binding_key_hash VARCHAR(64) NOT NULL,
				relative_path TEXT NOT NULL,
				path_hash VARCHAR(64) NOT NULL,
				size_bytes BIGINT NOT NULL,
				modified_at VARCHAR(35) NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				last_scan_id VARCHAR(36) NOT NULL,
				available BOOLEAN NOT NULL,
				missing_at VARCHAR(35) NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (source_id, path_hash),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE,
				FOREIGN KEY (asset_id) REFERENCES timed_action_assets(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX timed_action_locations_library_idx
				ON timed_action_locations (library_id, available, observed_at, id)`,
			`CREATE INDEX timed_action_locations_binding_idx
				ON timed_action_locations (source_id, binding_key_hash, available, axis, id)`,
			`CREATE TABLE media_timed_action_bindings (
				rendition_id VARCHAR(36) NOT NULL,
				asset_id VARCHAR(36) NOT NULL,
				axis VARCHAR(24) NOT NULL,
				binding_offset_ms BIGINT NOT NULL,
				association_method VARCHAR(24) NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				enabled BOOLEAN NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (rendition_id, axis),
				FOREIGN KEY (rendition_id) REFERENCES renditions(id) ON DELETE CASCADE,
				FOREIGN KEY (asset_id) REFERENCES timed_action_assets(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX media_timed_action_bindings_asset_idx
				ON media_timed_action_bindings (asset_id, rendition_id, axis)`,
			`CREATE TABLE timed_action_binding_candidates (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				asset_id VARCHAR(36) NOT NULL,
				axis VARCHAR(24) NOT NULL,
				media_stem VARCHAR(512) NOT NULL,
				candidate_count BIGINT NOT NULL,
				diagnostic_code VARCHAR(64) NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				UNIQUE (source_id, asset_id, axis),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE,
				FOREIGN KEY (asset_id) REFERENCES timed_action_assets(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX timed_action_binding_candidates_library_idx
				ON timed_action_binding_candidates (library_id, observed_at, id)`,
		},
	},
	{
		version: migrationTimedActionSummaries,
		name:    "timed action motion summaries",
		statements: []string{
			`ALTER TABLE timed_action_assets ADD COLUMN summary_version VARCHAR(40) NOT NULL DEFAULT ''`,
			`ALTER TABLE timed_action_assets ADD COLUMN heatmap_json TEXT NOT NULL DEFAULT '[]'`,
			`ALTER TABLE timed_action_assets ADD COLUMN average_speed DOUBLE PRECISION NOT NULL DEFAULT 0`,
			`ALTER TABLE timed_action_assets ADD COLUMN peak_speed DOUBLE PRECISION NOT NULL DEFAULT 0`,
			`ALTER TABLE timed_action_assets ADD COLUMN active_duration_ms BIGINT NOT NULL DEFAULT 0`,
		},
	},
	{
		version: migrationPlaybackActivityLifecycle,
		name:    "bounded playback activity lifecycle",
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN activity_sequence BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_event_id VARCHAR(36) NOT NULL DEFAULT ''`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_kind VARCHAR(24) NOT NULL DEFAULT ''`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_position_ms BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_duration_ms BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_rate DOUBLE PRECISION NOT NULL DEFAULT 1`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_loop_start_ms BIGINT NULL`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_loop_end_ms BIGINT NULL`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_reason VARCHAR(40) NOT NULL DEFAULT ''`,
			`ALTER TABLE playback_sessions ADD COLUMN activity_occurred_at VARCHAR(35) NULL`,
		},
	},
	{
		version: migrationPhysicalFileLifecycle,
		name:    "physical file lifecycle",
		statements: []string{
			`ALTER TABLE library_sources ADD COLUMN writable BOOLEAN NOT NULL DEFAULT FALSE`,
			`ALTER TABLE file_locations ADD COLUMN catalog_excluded BOOLEAN NOT NULL DEFAULT FALSE`,
			`CREATE TABLE file_lifecycle_operations (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				location_id VARCHAR(36) NOT NULL,
				action VARCHAR(32) NOT NULL,
				status VARCHAR(24) NOT NULL,
				from_relative_path TEXT NOT NULL,
				to_relative_path TEXT NOT NULL,
				expected_blob_id VARCHAR(36) NOT NULL,
				expected_size_bytes BIGINT NOT NULL,
				expected_modified_at VARCHAR(35) NOT NULL,
				actor_subject_digest VARCHAR(64) NOT NULL,
				error_code VARCHAR(64) NOT NULL DEFAULT '',
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE,
				FOREIGN KEY (location_id) REFERENCES file_locations(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX file_lifecycle_operations_location_idx ON file_lifecycle_operations (location_id, created_at, id)`,
		},
	},
	{
		version: migrationInstallationBackups,
		name:    "installation backup and restore",
		statements: []string{
			`CREATE TABLE installation_backups (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				status VARCHAR(24) NOT NULL,
				format_version BIGINT NOT NULL,
				artifact_name VARCHAR(255) NOT NULL,
				artifact_sha256 VARCHAR(64) NOT NULL DEFAULT '',
				size_bytes BIGINT NOT NULL DEFAULT 0,
				encrypted BOOLEAN NOT NULL,
				include_managed_media BOOLEAN NOT NULL,
				error_code VARCHAR(64) NOT NULL DEFAULT '',
				created_at VARCHAR(35) NOT NULL,
				completed_at VARCHAR(35) NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX installation_backups_library_idx ON installation_backups (library_id, created_at, id)`,
			`CREATE TABLE installation_restore_runs (
				id VARCHAR(36) PRIMARY KEY,
				backup_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				status VARCHAR(24) NOT NULL,
				plan_digest VARCHAR(64) NOT NULL,
				plan_json TEXT NOT NULL,
				error_code VARCHAR(64) NOT NULL DEFAULT '',
				created_at VARCHAR(35) NOT NULL,
				completed_at VARCHAR(35) NULL,
				FOREIGN KEY (backup_id) REFERENCES installation_backups(id) ON DELETE CASCADE,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX installation_restore_runs_backup_idx ON installation_restore_runs (backup_id, created_at, id)`,
		},
	},
	{
		version: migrationExtensionRelationshipProposals,
		name:    "extension relationship proposals",
		statements: []string{
			`CREATE TABLE extension_relationship_proposals (
				id VARCHAR(36) PRIMARY KEY,
				extension_id VARCHAR(160) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				target_kind VARCHAR(24) NOT NULL,
				target_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				detection_id VARCHAR(160) NOT NULL,
				evidence_digest VARCHAR(64) NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				separation DOUBLE PRECISION NOT NULL,
				status VARCHAR(32) NOT NULL,
				reviewed_by_digest VARCHAR(64) NOT NULL DEFAULT '',
				reviewed_at VARCHAR(35) NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (extension_id,evidence_digest),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX extension_relationship_proposals_review_idx
				ON extension_relationship_proposals (library_id,status,updated_at,id)`,
		},
	},
	{
		version: migrationExtensionJobOwnership,
		name:    "extension job ownership",
		statements: []string{
			`ALTER TABLE operational_jobs ADD COLUMN owner_extension_id VARCHAR(160) NOT NULL DEFAULT ''`,
			`UPDATE operational_jobs SET owner_extension_id = '' WHERE owner_extension_id IS NULL`,
			`CREATE INDEX operational_jobs_extension_idx
				ON operational_jobs (library_id,owner_extension_id,updated_unix_nano,id)`,
		},
	},
	{
		version: migrationManualRelationshipRejections,
		name:    "manual relationship rejection authority",
		statements: []string{
			`CREATE TABLE catalog_manual_relationship_rejections (
				extension_id VARCHAR(160) NOT NULL,
				target_kind VARCHAR(24) NOT NULL,
				target_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (extension_id,target_kind,target_id,entity_id)
			)`,
			`CREATE INDEX catalog_manual_relationship_rejections_target_idx
				ON catalog_manual_relationship_rejections (target_kind,target_id,entity_id)`,
		},
	},
	{
		version: migrationExtensionProposalGenerations,
		name:    "extension proposal generations",
		statements: []string{
			`ALTER TABLE extension_relationship_proposals ADD COLUMN generation_id VARCHAR(64) NOT NULL DEFAULT ''`,
			`CREATE INDEX extension_relationship_proposals_generation_idx
				ON extension_relationship_proposals (extension_id,library_id,generation_id,status)`,
		},
	},
	{
		version: migrationClientPolicyEnforcement,
		name:    "server managed client policy",
		statements: []string{
			`CREATE TABLE client_policy_scopes (
				environment VARCHAR(24) NOT NULL,
				scope_kind VARCHAR(24) NOT NULL,
				scope_id VARCHAR(191) NOT NULL,
				policy_json TEXT NOT NULL,
				revision BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (environment,scope_kind,scope_id)
			)`,
			`CREATE INDEX client_policy_scopes_revision_idx
				ON client_policy_scopes (environment,revision,scope_kind,scope_id)`,
			`CREATE TABLE client_policy_download_items (
				environment VARCHAR(24) NOT NULL,
				subject_digest VARCHAR(64) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				rendition_id VARCHAR(36) NOT NULL,
				size_bytes BIGINT NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (environment,subject_digest,library_id,rendition_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX client_policy_download_expiry_idx
				ON client_policy_download_items (environment,subject_digest,expires_at)`,
		},
	},
	{
		version: migrationPlaybackClientXRMode,
		name:    "playback client xr mode",
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN client_xr_mode VARCHAR(24) NOT NULL DEFAULT 'theater'`,
			`ALTER TABLE playback_sessions ADD COLUMN rendition_width BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE playback_sessions ADD COLUMN rendition_height BIGINT NOT NULL DEFAULT 0`,
			`UPDATE playback_sessions SET rendition_width=COALESCE((SELECT width FROM renditions WHERE renditions.id=playback_sessions.rendition_id),0), rendition_height=COALESCE((SELECT height FROM renditions WHERE renditions.id=playback_sessions.rendition_id),0)`,
		},
	},
	{
		version: migrationPresentationRenderingMetadata,
		name:    "canonical presentation rendering metadata",
		statements: []string{
			`ALTER TABLE presentations ADD COLUMN rendering_metadata_json TEXT NOT NULL DEFAULT '{}'`,
		},
	},
	{
		version: migrationMediaFingerprints,
		name:    "typed media fingerprints",
		statements: []string{
			`CREATE TABLE media_fingerprints (
				blob_id VARCHAR(36) NOT NULL,
				algorithm VARCHAR(40) NOT NULL,
				algorithm_version VARCHAR(64) NOT NULL,
				fingerprint_value VARCHAR(128) NOT NULL,
				duration_ms BIGINT NOT NULL DEFAULT 0,
				observed_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (blob_id,algorithm,algorithm_version),
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX media_fingerprints_lookup_idx
				ON media_fingerprints (algorithm,fingerprint_value,duration_ms,blob_id)`,
		},
	},
	{
		version: migrationMetadataProviderCredentials,
		name:    "encrypted metadata provider credentials",
		statements: []string{
			`CREATE TABLE metadata_provider_credentials (
				provider_id VARCHAR(36) PRIMARY KEY,
				nonce VARCHAR(64) NOT NULL,
				ciphertext TEXT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE
			)`,
		},
	},
	{
		version: migrationMetadataProviderDiscovery,
		name:    "one-shot metadata provider discovery",
		statements: []string{
			`ALTER TABLE metadata_provider_refresh_targets ADD COLUMN purpose VARCHAR(24) NOT NULL DEFAULT 'recurring'`,
		},
	},
	{
		version: migrationGeneratedAssetRepairLookup,
		name:    "generated asset repair lookup",
		statements: []string{
			`CREATE INDEX generated_assets_repair_lookup_idx
				ON generated_assets (library_id,blob_id,asset_type,generator_version,status,attempt_count)`,
		},
	},
	{
		version: migrationDiscoveryFirstScanInventory,
		name:    "discovery first scan inventory",
		statements: []string{
			`ALTER TABLE scan_jobs ADD COLUMN phase VARCHAR(24) NOT NULL DEFAULT 'queued'`,
			`CREATE TABLE scan_inventory_entries (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				relative_path TEXT NOT NULL,
				path_hash VARCHAR(64) NOT NULL,
				size_bytes BIGINT NOT NULL,
				modified_at VARCHAR(35) NOT NULL,
				observed_at VARCHAR(35) NOT NULL,
				last_scan_id VARCHAR(36) NOT NULL DEFAULT '',
				available BOOLEAN NOT NULL DEFAULT TRUE,
				missing_at VARCHAR(35) NULL,
				blob_id VARCHAR(36) NULL,
				verified_at VARCHAR(35) NULL,
				created_at VARCHAR(35) NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				UNIQUE (source_id,path_hash),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE,
				FOREIGN KEY (blob_id) REFERENCES media_blobs(id) ON DELETE SET NULL
			)`,
			`CREATE INDEX scan_inventory_scan_idx ON scan_inventory_entries (last_scan_id,source_id,path_hash,id)`,
			`CREATE INDEX scan_inventory_library_path_idx ON scan_inventory_entries (library_id,source_id,available,path_hash)`,
			`INSERT INTO scan_inventory_entries
				(id,library_id,source_id,relative_path,path_hash,size_bytes,modified_at,observed_at,last_scan_id,
				available,missing_at,blob_id,verified_at,created_at,updated_at)
				SELECT id,library_id,source_id,relative_path,path_hash,size_bytes,modified_at,observed_at,
				COALESCE(last_scan_id,''),available,missing_at,blob_id,observed_at,created_at,updated_at FROM file_locations`,
		},
	},
	{
		version: migrationBackfillScanPhases,
		name:    "backfill scan phases",
		statements: []string{
			`UPDATE scan_jobs SET phase = 'discovering' WHERE status IN ('running','cancelling')`,
			`UPDATE scan_jobs SET phase = 'complete' WHERE status IN ('completed','failed','cancelled')`,
		},
	},
	{
		version: migrationScanInventoryPagination,
		name:    "scan inventory pagination index",
		statements: []string{
			`CREATE INDEX scan_inventory_scan_page_idx ON scan_inventory_entries (last_scan_id,id)`,
		},
	},
	{
		version: migrationMetadataDiscoveryBackfill,
		name:    "metadata discovery backfill",
		statements: []string{
			`CREATE TABLE metadata_provider_discovery_backfills (
				provider_id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				after_scene_id VARCHAR(36) NOT NULL DEFAULT '',
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX metadata_provider_discovery_backfill_due_idx
				ON metadata_provider_discovery_backfills (updated_at,provider_id)`,
			`INSERT INTO metadata_provider_discovery_backfills (provider_id,library_id,after_scene_id,updated_at)
				SELECT id,library_id,'',updated_at FROM metadata_providers
				WHERE provider_key IN ('stashdb','theporndb','tmdb') AND enabled=TRUE AND outbound_enabled=TRUE
				AND EXISTS (SELECT 1 FROM scenes WHERE scenes.library_id=metadata_providers.library_id)`,
		},
	},
	{
		version: migrationTMDBSceneIdentityClaims,
		name:    "tmdb scene identity claims",
		statements: []string{
			`UPDATE metadata_providers SET provider_version='tmdb-v3-credits-v1', allowed_fields_json='["external_alias","name","overview","poster_path","release_date","studio","performers"]'
				WHERE provider_key='tmdb'`,
		},
	},
	{
		version: migrationScopedMetadataRefresh,
		name:    "scoped metadata refresh",
		statements: []string{
			`CREATE TABLE metadata_provider_gallery_backfills (
				provider_id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				after_entity_id VARCHAR(36) NOT NULL DEFAULT '',
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
		},
	},
	{
		version: migrationSystemManagedLibrarySources,
		name:    "system-managed library sources",
		statements: []string{
			`ALTER TABLE library_sources ADD COLUMN system_managed BOOLEAN NOT NULL DEFAULT FALSE`,
			`UPDATE library_sources SET system_managed=TRUE
				WHERE name LIKE 'Metadata images %'`,
		},
	},
	{
		version: migrationFingerprintBackfillLookup,
		name:    "fingerprint backfill lookup indexes",
		statements: []string{
			`CREATE INDEX file_locations_fingerprint_source_idx
				ON file_locations (blob_id,library_id,available,source_id)`,
			`CREATE INDEX archive_image_locations_fingerprint_source_idx
				ON archive_image_locations (member_blob_id,library_id,available,source_id,archive_location_id)`,
		},
	},
	{
		version: migrationRunnableJobOrder,
		name:    "runnable job ordering index",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS operational_jobs_runnable_order_idx
				ON operational_jobs (job_type,status,created_at,id)`,
		},
	},
	{
		version: migrationIncrementalScanCounts,
		name:    "incremental scan outcome counts",
		statements: []string{
			`ALTER TABLE scan_jobs ADD COLUMN new_files BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE scan_jobs ADD COLUMN changed_files BIGINT NOT NULL DEFAULT 0`,
		},
	},
	{
		version: migrationMonorepoCompatibility,
		name:    "monorepo compatibility checkpoint",
		// The September 11 deployment added optional home-rails tables. Preserve
		// that history and any data on upgrade, without installing or enabling
		// personalization storage in fresh core installations.
		statements: []string{`SELECT 1`},
	},
	{
		version: migrationSceneMetadataOverrides,
		name:    "scene metadata overrides",
		statements: []string{`CREATE TABLE IF NOT EXISTS scene_metadata_overrides (
			scene_id VARCHAR(36) NOT NULL,
			field_name VARCHAR(80) NOT NULL,
			value_json TEXT NOT NULL,
			updated_at VARCHAR(35) NOT NULL,
			PRIMARY KEY (scene_id, field_name),
			FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
		)`},
	},
	{
		version: migrationSceneMetadataOverrideHistory,
		name:    "scene metadata override history",
		statements: []string{`CREATE TABLE IF NOT EXISTS scene_metadata_override_history (
			id VARCHAR(191) PRIMARY KEY,
			scene_id VARCHAR(36) NOT NULL,
			field_name VARCHAR(80) NOT NULL,
			value_json TEXT NOT NULL,
			action VARCHAR(16) NOT NULL,
			actor VARCHAR(191) NOT NULL,
			created_at VARCHAR(35) NOT NULL,
			FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
		)`,
			`INSERT INTO scene_metadata_override_history (id,scene_id,field_name,value_json,action,actor,created_at)
			SELECT CONCAT(o.scene_id,':',o.field_name),o.scene_id,o.field_name,o.value_json,'set','system:migration',o.updated_at
			FROM scene_metadata_overrides o WHERE NOT EXISTS (SELECT 1 FROM scene_metadata_override_history h WHERE h.scene_id=o.scene_id AND h.field_name=o.field_name)`},
	},
	{
		version: migrationArtworkCandidates,
		name:    "durable automatic artwork candidates",
		statements: []string{`CREATE TABLE IF NOT EXISTS catalog_artwork_candidates (
			library_id VARCHAR(36) NOT NULL,
			target_kind VARCHAR(24) NOT NULL,
			target_id VARCHAR(36) NOT NULL,
			role VARCHAR(24) NOT NULL,
			priority_key VARCHAR(191) NOT NULL,
			asset_id VARCHAR(36) NOT NULL,
			recipe_version VARCHAR(80) NOT NULL,
			selected_by VARCHAR(191) NOT NULL,
			PRIMARY KEY (library_id,target_kind,target_id,role,priority_key),
			FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
			FOREIGN KEY (asset_id) REFERENCES generated_assets(id) ON DELETE CASCADE
		)`,
			`CREATE INDEX IF NOT EXISTS catalog_artwork_candidate_asset_idx ON catalog_artwork_candidates(asset_id)`,
			`INSERT INTO catalog_artwork_candidates (library_id,target_kind,target_id,role,priority_key,asset_id,recipe_version,selected_by)
			SELECT library_id,target_kind,target_id,role,CONCAT('~legacy:',asset_id),asset_id,recipe_version,selected_by
			FROM catalog_artwork_bindings b WHERE
			((target_kind='scene' AND recipe_version='provider-scene-cover-v1')
			OR (target_kind='performer' AND recipe_version='provider-portrait-v1')
			OR (target_kind='studio' AND recipe_version='provider-studio-logo-v1'))
			AND NOT EXISTS (SELECT 1 FROM catalog_artwork_candidates c WHERE c.library_id=b.library_id
			AND c.target_kind=b.target_kind AND c.target_id=b.target_id AND c.role=b.role)`},
	},
	{
		version: migrationArtworkCandidateRequests,
		name:    "artwork candidate request ordering",
		statements: []string{
			`ALTER TABLE catalog_artwork_candidates ADD COLUMN requested_at VARCHAR(35) NOT NULL DEFAULT '1970-01-01T00:00:00Z'`,
		},
	},
	{
		version: migrationGalleryImportPolicy,
		name:    "gallery import policy",
		statements: []string{
			`ALTER TABLE catalog_galleries ADD COLUMN manual_order BOOLEAN NOT NULL DEFAULT FALSE`,
			`ALTER TABLE catalog_galleries ADD COLUMN manual_cover BOOLEAN NOT NULL DEFAULT FALSE`,
			`ALTER TABLE catalog_galleries ADD COLUMN provider_content_role VARCHAR(24) NOT NULL DEFAULT ''`,
			// Historical order has no authority marker. Preserve it rather than
			// guessing that an operator's sequence is safe to replace on upgrade.
			`UPDATE catalog_galleries SET manual_order=TRUE,manual_cover=(cover_image_id IS NOT NULL)`,
			`UPDATE catalog_galleries SET provider_content_role='artwork' WHERE EXISTS (
				SELECT 1 FROM metadata_providers p WHERE p.library_id=catalog_galleries.library_id
				AND catalog_galleries.identity_namespace=CONCAT(p.provider_key,':gallery') AND p.adapter_kind='stash_box')`,
			`UPDATE catalog_galleries SET provider_content_role='photo_set' WHERE EXISTS (
				SELECT 1 FROM metadata_providers p WHERE p.library_id=catalog_galleries.library_id
				AND catalog_galleries.identity_namespace=CONCAT(p.provider_key,':gallery') AND p.adapter_kind='performer_gallery')`,
		},
	},
	{
		version: migrationScanSourceScope,
		name:    "persist single location scan scope",
		statements: []string{
			`ALTER TABLE scan_jobs ADD COLUMN source_id VARCHAR(36) NOT NULL DEFAULT ''`,
		},
	},
	{
		version: migrationSceneIdentityMerges,
		name:    "canonical scene identity merges",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS scene_identity_merges (
				source_scene_id VARCHAR(36) PRIMARY KEY,
				canonical_scene_id VARCHAR(36) NOT NULL,
				namespace VARCHAR(120) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				merged_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (source_scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
				FOREIGN KEY (canonical_scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scene_identity_merges_canonical_idx ON scene_identity_merges (canonical_scene_id, source_scene_id)`,
		},
	},
	{
		version: migrationGalleryEntityLookup,
		name:    "gallery entity lookup",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS gallery_catalog_entities_entity_idx ON gallery_catalog_entities (entity_id, gallery_id)`,
		},
	},
	{
		version: migrationProviderGalleryLocationLookup,
		name:    "provider gallery location lookup",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS file_locations_provider_gallery_idx ON file_locations (source_id, available, relative_path)`,
		},
	},
	{
		version: migrationCatalogMergeReversal,
		name:    "catalog merge reversal",
		statements: []string{
			`ALTER TABLE catalog_entity_merge_events ADD COLUMN snapshot_json TEXT NOT NULL DEFAULT '{}'`,
			`ALTER TABLE catalog_entity_merge_events ADD COLUMN reversed_at VARCHAR(35) NOT NULL DEFAULT ''`,
		},
	},
	{
		version: migrationUnreviewedVRCanvas,
		name:    "unreviewed VR canvas classification",
		statements: []string{
			`SELECT 1`,
		},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.repairUnreviewedVRCanvases(ctx, transaction)
		},
	},
	{
		version:    migrationMetadataCredentialEndpointHost,
		name:       "metadata credential endpoint host binding",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			rows, err := transaction.QueryContext(ctx, `SELECT * FROM metadata_provider_credentials LIMIT 0`)
			if err != nil {
				return fmt.Errorf("inspect metadata provider credential columns: %w", err)
			}
			columns, err := rows.Columns()
			closeErr := rows.Close()
			if err != nil {
				return fmt.Errorf("read metadata provider credential columns: %w", err)
			}
			if closeErr != nil {
				return fmt.Errorf("close metadata provider credential columns: %w", closeErr)
			}
			for _, column := range columns {
				if column == "endpoint_host" {
					return nil
				}
			}
			if _, err := transaction.ExecContext(ctx, database.bind(`ALTER TABLE metadata_provider_credentials ADD COLUMN endpoint_host VARCHAR(255) NOT NULL DEFAULT ''`)); err != nil {
				return fmt.Errorf("add metadata provider credential endpoint host: %w", err)
			}
			return nil
		},
	},
	{
		// Numbers only: no identity, scene, path, address, or user-agent columns exist.
		version: migrationPerformanceJourneySamples,
		name:    "performance journey samples",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS performance_journey_samples (
				id VARCHAR(36) PRIMARY KEY,
				journey VARCHAR(32) NOT NULL,
				platform VARCHAR(16) NOT NULL,
				build VARCHAR(64) NOT NULL,
				duration_ms DOUBLE PRECISION NOT NULL,
				server_ms DOUBLE PRECISION,
				recorded_at VARCHAR(35) NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS performance_journey_samples_recorded_idx ON performance_journey_samples (recorded_at)`,
			`CREATE INDEX IF NOT EXISTS performance_journey_samples_group_idx ON performance_journey_samples (journey, platform, recorded_at)`,
		},
	},
	{
		// Per-subject Continue and Favorites rails. Rows follow their library and
		// scene through foreign-key cascades. A standalone deployment may already
		// hold its own scene_resume/scene_favorites tables; they are left untouched
		// and only copied when they have the standalone subject-scoped shape.
		version: migrationHomeRails,
		name:    "core home rails",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS home_rail_favorites (
				subject VARCHAR(512) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (subject, library_id, scene_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS home_rail_favorites_library_created_idx
				ON home_rail_favorites (subject, library_id, created_at, scene_id)`,
			`CREATE INDEX IF NOT EXISTS home_rail_favorites_subject_created_idx
				ON home_rail_favorites (subject, created_at, scene_id)`,
			`CREATE INDEX IF NOT EXISTS home_rail_favorites_scene_idx ON home_rail_favorites (scene_id)`,
			`CREATE TABLE IF NOT EXISTS home_rail_resume (
				subject VARCHAR(512) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				position_ms BIGINT NOT NULL,
				duration_ms BIGINT NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (subject, library_id, scene_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS home_rail_resume_library_updated_idx
				ON home_rail_resume (subject, library_id, updated_at, scene_id)`,
			`CREATE INDEX IF NOT EXISTS home_rail_resume_subject_updated_idx
				ON home_rail_resume (subject, updated_at, scene_id)`,
			`CREATE INDEX IF NOT EXISTS home_rail_resume_scene_idx ON home_rail_resume (scene_id)`,
		},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.importStandaloneHomeRails(ctx, transaction)
		},
	},
	{
		// Continue, Favorites, and resume belong to the user-data plugin.
		// This migration only records that Core has stopped treating the
		// legacy tables as its source of truth. The runtime handoff exports
		// any remaining rows, waits for acknowledgment, and then drops the
		// tables. Startup stays up when the plugin is not usable yet.
		version: migrationUserDataHandoff,
		name:    "hand off home rails to the user-data extension",
		repair: func(context.Context, *Database, *sql.Tx) error {
			return nil
		},
	},
	{
		version: migrationPluginSources,
		name:    "administrator-managed plugin sources",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS plugin_sources (id VARCHAR(36) PRIMARY KEY, name VARCHAR(160) NOT NULL, url VARCHAR(2048) NOT NULL UNIQUE, enabled BOOLEAN NOT NULL DEFAULT TRUE, official BOOLEAN NOT NULL DEFAULT FALSE)`,
			`INSERT INTO plugin_sources (id,name,url,enabled,official) VALUES ('official','Velvet Project','https://github.com/Velvet-Project/velvet-plugins/releases/latest/download/index.json',TRUE,TRUE) ON CONFLICT (id) DO NOTHING`,
		},
	},
	{
		// A provider with adapter_kind 'plugin' fetches through the named WASI
		// plugin over metadata-provider.v1. Built-in adapters keep ''.
		version:    migrationMetadataProviderPlugin,
		name:       "plugin-backed metadata providers",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			columns, err := database.tableColumns(ctx, transaction, "metadata_providers")
			if err != nil {
				return fmt.Errorf("inspect metadata provider columns: %w", err)
			}
			if columns["plugin_id"] {
				return nil
			}
			if _, err := transaction.ExecContext(ctx, `ALTER TABLE metadata_providers ADD COLUMN plugin_id VARCHAR(160) NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("add metadata provider plugin: %w", err)
			}
			return nil
		},
	},
	{
		// The built-in timestamp_trade adapter moved into the first-party
		// timestamp.trade plugin. Existing providers keep their ID, key,
		// version, policy, claims, and Core-held credential; only how they
		// fetch changes. Without the plugin installed and enabled they report
		// that they need it and their runs fail as plugin_unavailable.
		version: migrationTimestampTradePlugin,
		name:    "timestamp.trade providers fetch through their plugin",
		statements: []string{
			`UPDATE metadata_providers SET adapter_kind='plugin', plugin_id='app.velvet.metadata.timestamp-trade'
				WHERE adapter_kind='timestamp_trade'`,
		},
	},
	{
		// The built-in tpdb_markers adapter moved into the first-party
		// ThePornDB plugin. As with timestamp.trade, only how a provider
		// fetches changes; its credential stays in Core and a missing plugin
		// leaves it needing that plugin rather than running removed code.
		version: migrationThePornDBMarkersPlugin,
		name:    "ThePornDB marker providers fetch through their plugin",
		statements: []string{
			`UPDATE metadata_providers SET adapter_kind='plugin', plugin_id='app.velvet.metadata.theporndb'
				WHERE adapter_kind='tpdb_markers'`,
		},
	},
	{
		// A plugin that declares providerEndpointHosts reaches a provider's
		// endpoint and image hosts only once an administrator approved them.
		// Approvals live with the provider row. Connections already on a
		// preset endpoint host count as approved, as a new preset connection
		// does; custom endpoints wait for an administrator.
		version:    migrationProviderHostApprovals,
		name:       "administrator-approved metadata provider hosts",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			columns, err := database.tableColumns(ctx, transaction, "metadata_providers")
			if err != nil {
				return fmt.Errorf("inspect metadata provider columns: %w", err)
			}
			if !columns["approved_hosts_json"] {
				if _, err := transaction.ExecContext(ctx,
					`ALTER TABLE metadata_providers ADD COLUMN approved_hosts_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
					return fmt.Errorf("add metadata provider host approvals: %w", err)
				}
			}
			return approvePresetProviderHosts(ctx, database, transaction)
		},
	},
	{
		// The built-in tmdb and stash_box adapters moved into the first-party
		// TMDB and stash-box plugins. Existing providers keep their ID, key,
		// endpoint, policy, claims, history, and Core-held credential; only
		// how they fetch changes. The built-in adapter reached the endpoint an
		// administrator configured, so that host is approved for the plugin,
		// as are recorded preset image hosts. Without the plugin installed
		// and enabled the provider reports that it needs it.
		version:    migrationBuiltInMetadataPlugins,
		name:       "TMDB and stash-box providers fetch through their plugins",
		statements: []string{`SELECT 1`},
		repair:     moveBuiltInMetadataProvidersToPlugins,
	},
	{
		// The fingerprint backfill looks up each blob's current fingerprint
		// asset without its library. Without a blob-first index the cached
		// plan of that lookup rescans every fingerprint asset per candidate.
		version: migrationGeneratedAssetBlobLookup,
		name:    "generated asset blob lookup index",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS generated_assets_blob_asset_idx
				ON generated_assets (blob_id,asset_type,generator_version,status)`,
		},
	},
	{
		// Deleting a job deletes its generated asset attempts and clears
		// child jobs' and generated assets' references to it. Without these
		// job-first indexes each deleted job rescans all three tables.
		version: migrationJobReferenceIndexes,
		name:    "job reference indexes",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS generated_asset_attempts_job_idx
				ON generated_asset_attempts (job_id)`,
			`CREATE INDEX IF NOT EXISTS operational_jobs_parent_idx
				ON operational_jobs (parent_job_id) WHERE parent_job_id IS NOT NULL`,
			`CREATE INDEX IF NOT EXISTS generated_assets_job_idx
				ON generated_assets (job_id) WHERE job_id IS NOT NULL`,
		},
	},
	{
		// Listing artwork candidates reads each candidate image's size by its
		// blob. Without a blob-first index every candidate rescans the whole
		// image catalog, and artwork completion waits on it.
		version: migrationCatalogImageBlobLookup,
		name:    "catalog image blob lookup index",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS catalog_images_blob_idx
				ON catalog_images (blob_id,library_id)`,
		},
	},
	{
		// Retention deletes finished jobs and per-run provider history oldest
		// first, and keeps jobs that scene claims name, so each needs an index
		// to find its rows without scanning the whole table.
		version: migrationJobRetentionIndexes,
		name:    "job retention indexes",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS operational_jobs_completed_idx
				ON operational_jobs (completed_at) WHERE completed_at IS NOT NULL`,
			`CREATE INDEX IF NOT EXISTS metadata_provider_events_occurred_idx
				ON metadata_provider_events (occurred_at)`,
			`CREATE INDEX IF NOT EXISTS scene_metadata_claims_job_idx
				ON scene_metadata_claims (job_id)`,
			`CREATE INDEX IF NOT EXISTS scene_catalog_entity_claims_job_idx
				ON scene_catalog_entity_claims (job_id)`,
		},
	},
	{
		// A background refresh saves the provider's image list and queues its
		// download here, so image downloads never hold a refresh worker and a
		// failed download is retried on its own schedule.
		version: migrationProviderImagePulls,
		name:    "provider image pulls",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS provider_image_pulls (
				provider_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				entity_kind VARCHAR(16) NOT NULL,
				image_set_json TEXT NOT NULL,
				actor VARCHAR(191) NOT NULL,
				revision BIGINT NOT NULL,
				attempts BIGINT NOT NULL DEFAULT 0,
				due_unix_nano BIGINT NOT NULL,
				claimed_until_unix_nano BIGINT NOT NULL DEFAULT 0,
				last_error VARCHAR(64) NOT NULL DEFAULT '',
				updated_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (provider_id, entity_id),
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS provider_image_pulls_due_idx ON provider_image_pulls (due_unix_nano)`,
		},
	},
	{
		// full refreshes every linked entity on the provider's interval.
		// on_interest waits until someone plays a scene with the entity or
		// opens its page. Upgrade tests replay this migration on a database
		// that already has the column, so the add is skipped when present.
		version:    migrationMetadataProviderRefreshPolicy,
		name:       "metadata provider refresh policy",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			columns, err := database.tableColumns(ctx, transaction, "metadata_providers")
			if err != nil {
				return fmt.Errorf("inspect metadata provider columns: %w", err)
			}
			if columns["refresh_policy"] {
				return nil
			}
			if _, err := transaction.ExecContext(ctx, `ALTER TABLE metadata_providers ADD COLUMN refresh_policy VARCHAR(16) NOT NULL DEFAULT 'full'`); err != nil {
				return fmt.Errorf("add metadata provider refresh policy: %w", err)
			}
			return nil
		},
	},
	{
		version: migrationInteractiveAssetQueueIndexes,
		name:    "interactive asset queue indexes",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS operational_jobs_interactive_asset_idx
				ON operational_jobs (job_type,status,created_at,id) WHERE ` + interactiveAssetJobSQL,
			`CREATE INDEX IF NOT EXISTS generated_assets_legacy_interactive_idx
				ON generated_assets (job_id) WHERE ` + legacyInteractiveThumbnailSQL,
			`CREATE INDEX IF NOT EXISTS generated_assets_portrait_queue_idx
				ON generated_assets (status,job_id) WHERE ` + providerPortraitAssetSQL,
		},
	},
	{
		version: migrationMetadataEntityEventIndex,
		name:    "metadata entity refresh history index",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS metadata_provider_events_entity_idx
				ON metadata_provider_events (provider_id,entity_id,occurred_at,id)`,
		},
	},
	{
		version: migrationGalleryContentClassification,
		name:    "classify photo albums and scanned artwork folders",
		statements: []string{
			`UPDATE catalog_galleries SET provider_content_role='photo_set'
    WHERE provider_content_role='artwork' AND identity_key LIKE '` + babepediaAlbumPrefix + `%'
    AND LENGTH(identity_key)>18 AND EXISTS (
     SELECT 1 FROM metadata_providers p WHERE p.library_id=catalog_galleries.library_id
     AND catalog_galleries.identity_namespace=CONCAT(p.provider_key,':gallery')
     AND p.plugin_id IN ('app.velvet.metadata.babepedia','` + MetadataBabepediaPluginID + `'))`,
			`UPDATE catalog_galleries SET provider_content_role='artwork'
             WHERE identity_namespace='scanner-folder' AND provider_content_role=''
             AND EXISTS (SELECT 1 FROM gallery_items gi WHERE gi.gallery_id=catalog_galleries.id)
             AND NOT EXISTS (
              SELECT 1 FROM gallery_items gi JOIN catalog_images ci ON ci.id=gi.image_id
              WHERE gi.gallery_id=catalog_galleries.id AND NOT EXISTS (
               SELECT 1 FROM file_locations fl JOIN scanner_folder_galleries sf ON sf.source_id=fl.source_id
               WHERE sf.gallery_id=catalog_galleries.id AND fl.blob_id=ci.blob_id
               AND (` + scannerArtworkPathPredicateSQL() + `)))`,
		},
	},
	{
		version: migrationSceneSubtitleAttachments,
		name:    "managed scene subtitle attachments",
		statements: []string{`CREATE TABLE IF NOT EXISTS scene_subtitles (
		 id TEXT PRIMARY KEY, library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
		 scene_id TEXT NOT NULL REFERENCES scenes(id) ON DELETE CASCADE,
		 label TEXT NOT NULL, language TEXT NOT NULL, content_ref TEXT NOT NULL,
		 sha256 TEXT NOT NULL, size_bytes BIGINT NOT NULL, created_at TEXT NOT NULL,
		 UNIQUE(scene_id,sha256,language)
		)`, `CREATE INDEX IF NOT EXISTS scene_subtitles_scene_idx ON scene_subtitles(library_id,scene_id,created_at,id)`},
	},
	{
		version: migrationGeneratedAssetRecoveryIndex,
		name:    "generated asset terminal recovery index",
		statements: []string{`CREATE INDEX IF NOT EXISTS generated_assets_active_job_idx
			ON generated_assets (status,job_id) WHERE status IN ('pending','running')`},
	},
	{
		// Browse selects page keys from scenes in sort order before aggregating;
		// these match the updated and title sort expressions with the ID tie-break.
		version: migrationSceneBrowseSortIndexes,
		name:    "scene browse sort indexes",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS scenes_library_updated_idx ON scenes (library_id, updated_at, id)`,
			`CREATE INDEX IF NOT EXISTS scenes_library_title_idx ON scenes (library_id, LOWER(title), id)`,
		},
	},
	{
		// The entity directory pages by created_at with an ID tie-break.
		version: migrationCatalogEntityCreatedIndex,
		name:    "catalog entity created-order index",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS catalog_entities_library_kind_created_idx ON catalog_entities (library_id, kind, created_at, id)`,
		},
	},
	{
		version: migrationCatalogEventAncestry,
		name:    "host-owned catalog event ancestry",
		// TEXT/NULL is additive. Old rows
		// keep NULL and dispatch with empty ancestry.
		statements: []string{`ALTER TABLE catalog_event_outbox ADD COLUMN trace_json TEXT`},
	},
	{
		version: migrationMetadataProviderHold,
		name:    "durable metadata provider hold",
		// A nullable fixed-width UTC timestamp, so SQL compares holds in time
		// order. Existing providers start unheld.
		statements: []string{`ALTER TABLE metadata_providers ADD COLUMN hold_until VARCHAR(35)`},
	},
	{
		version: migrationScanPresenceBatches,
		name:    "scan presence batches",
		// A scan records the unchanged paths it saw here instead of rewriting
		// their location and inventory rows. Rows belong to one scan and are
		// removed when that scan completes or can no longer be resumed.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS scan_presence_batches (
				id VARCHAR(36) PRIMARY KEY,
				scan_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				path_count INTEGER NOT NULL,
				path_hashes TEXT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (source_id) REFERENCES library_sources(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scan_presence_batches_scan_idx ON scan_presence_batches (scan_id)`,
		},
	},
	{
		version: migrationMetadataQueueClass,
		name:    "metadata job queue class",
		// A nullable class only metadata provider jobs populate, indexed for
		// the queued admission count. The column is added only when missing,
		// so the migration replays over a schema rebuilt from older history.
		// Existing jobs are classified after the migration commits, in
		// batches (backfillMetadataQueueClasses), never in this transaction.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, _ *Database, transaction *sql.Tx) error {
			if err := addMetadataQueueClassColumn(ctx, transaction); err != nil {
				return err
			}
			_, err := transaction.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS operational_jobs_metadata_queue_class_idx
				ON operational_jobs (job_type, status, queue_class) WHERE queue_class IS NOT NULL`)
			return err
		},
	},
	{
		version:    migrationDimensionOnlyPresentationRepair,
		name:       "remove unreviewed dimension-only VR classification",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.repairDimensionOnlyPresentations(ctx, transaction)
		},
	},
	{
		version: migrationProcessingSummaryIndex,
		name:    "cover processing counts without scanning terminal job payloads",
		statements: []string{`CREATE INDEX IF NOT EXISTS operational_jobs_processing_summary_idx
			ON operational_jobs (status,completed_at) WHERE status IN ('queued','running','cancelling','failed')`},
	},
	{
		version: migrationPHashBackfillSafety,
		name:    "pHash backfill repair backoff and paced discovery",
		// repair_count and retry_after give automatic fingerprint repairs an
		// exponential backoff; retry_after is a fixed-width UTC timestamp so
		// SQL compares it in time order. paced marks a discovery a pHash
		// backfill enrolled, and paced_discovery_at records when the
		// provider last dispatched one, so dispatch keeps them spaced.
		// Columns are added only when missing, so the migration replays over
		// a schema rebuilt from older history.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			for _, column := range []struct{ table, name, definition string }{
				{"generated_assets", "repair_count", "INTEGER NOT NULL DEFAULT 0"},
				{"generated_assets", "retry_after", "VARCHAR(35)"},
				{"metadata_provider_refresh_targets", "paced", "BOOLEAN NOT NULL DEFAULT FALSE"},
				{"metadata_providers", "paced_discovery_at", "VARCHAR(35)"},
			} {
				if err := database.addColumnIfMissing(ctx, transaction, column.table, column.name, column.definition); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		version: migrationSceneDataLinking,
		name:    "scene-data linking review",
		// match_kind tells a search candidate (identity) from the linking
		// items a scene apply holds for Match Review: a studio conflict or a
		// studio or performer name tie. Existing rows are search
		// candidates. A constant default is a catalog-only change, so no row
		// is rewritten. The column is added only
		// when missing, so the migration replays over a rebuilt schema. Only
		// the two small candidate-table indexes are built here; nothing scans
		// relational_metadata_claims inside the startup transaction.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			columns, err := database.tableColumns(ctx, transaction, "metadata_provider_match_candidates")
			if err != nil {
				return err
			}
			if !columns["match_kind"] {
				if _, err := transaction.ExecContext(ctx, `ALTER TABLE metadata_provider_match_candidates
					ADD COLUMN match_kind VARCHAR(24) NOT NULL DEFAULT 'identity'`); err != nil {
					return fmt.Errorf("add match kind: %w", err)
				}
			}
			for _, statement := range []string{
				`CREATE INDEX IF NOT EXISTS metadata_provider_match_linking_idx
					ON metadata_provider_match_candidates (entity_id, match_kind, review_status)`,
				`CREATE INDEX IF NOT EXISTS metadata_provider_match_kind_external_idx
					ON metadata_provider_match_candidates (provider_id, match_kind, external_id)`,
			} {
				if _, err := transaction.ExecContext(ctx, statement); err != nil {
					return fmt.Errorf("create scene-data linking index: %w", err)
				}
			}
			// Name match keys. catalog_entities.match_key is nullable, so
			// adding it rewrites no row; a background backfill fills it, and
			// matching reads unfilled rows by name until then. The AKA key
			// tables start empty.
			entityColumns, err := database.tableColumns(ctx, transaction, "catalog_entities")
			if err != nil {
				return err
			}
			if !entityColumns["match_key"] {
				if _, err := transaction.ExecContext(ctx, `ALTER TABLE catalog_entities ADD COLUMN match_key TEXT`); err != nil {
					return fmt.Errorf("add entity match key: %w", err)
				}
			}
			for _, statement := range []string{
				`CREATE INDEX IF NOT EXISTS catalog_entities_match_key_idx ON catalog_entities (library_id, kind, match_key)`,
				`CREATE TABLE IF NOT EXISTS metadata_claim_match_keys (
					claim_id VARCHAR(36) NOT NULL,
					match_key TEXT NOT NULL,
					PRIMARY KEY (claim_id, match_key),
					FOREIGN KEY (claim_id) REFERENCES relational_metadata_claims(id) ON DELETE CASCADE
				)`,
				`CREATE INDEX IF NOT EXISTS metadata_claim_match_keys_key_idx ON metadata_claim_match_keys (match_key, claim_id)`,
				`CREATE TABLE IF NOT EXISTS metadata_override_match_keys (
					override_id VARCHAR(36) NOT NULL,
					match_key TEXT NOT NULL,
					PRIMARY KEY (override_id, match_key),
					FOREIGN KEY (override_id) REFERENCES metadata_overrides(id) ON DELETE CASCADE
				)`,
				`CREATE INDEX IF NOT EXISTS metadata_override_match_keys_key_idx ON metadata_override_match_keys (match_key, override_id)`,
			} {
				if _, err := transaction.ExecContext(ctx, statement); err != nil {
					return fmt.Errorf("create scene-data linking index: %w", err)
				}
			}
			return nil
		},
	},
	{
		version: migrationSceneLinkProvenance,
		name:    "scene link provenance",
		// A scene's performer, studio and tag links record their source in
		// the relationship authority tables images and galleries already use,
		// with target kind 'scene': the provider that added a link
		// (metadata_provider_relationship_ownership; active is false once that
		// provider no longer returns it), a link added by hand
		// (catalog_manual_relationship_authority), and a link removed by hand
		// (catalog_manual_relationship_rejections, extension '*'). A link with
		// no source row is manual. Nothing is rewritten here: the sources of
		// existing links are inferred afterwards in committed batches
		// (RunSceneLinkSourceInference), resumable from the stored cursor, and
		// until then they read as manual. The entity indexes serve entity
		// merges and upstream re-pointing, which look links up by entity; the
		// tables hold only image and gallery rows now, so building them is
		// cheap.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS scene_link_source_inference (
				id VARCHAR(32) PRIMARY KEY,
				after_scene_id VARCHAR(36) NOT NULL DEFAULT '',
				completed_at VARCHAR(35) NOT NULL DEFAULT '',
				updated_at VARCHAR(35) NOT NULL
			)`,
			`INSERT INTO scene_link_source_inference (id, after_scene_id, completed_at, updated_at)
				VALUES ('scene_links', '', '', '1970-01-01T00:00:00Z') ON CONFLICT (id) DO NOTHING`,
			`CREATE INDEX IF NOT EXISTS metadata_provider_relationship_entity_idx
				ON metadata_provider_relationship_ownership (entity_id, target_kind)`,
			`CREATE INDEX IF NOT EXISTS catalog_manual_relationship_authority_entity_idx
				ON catalog_manual_relationship_authority (entity_id, target_kind)`,
			`CREATE INDEX IF NOT EXISTS catalog_manual_relationship_rejections_entity_idx
				ON catalog_manual_relationship_rejections (entity_id, target_kind)`,
		},
	},
	{
		version: migrationOfflinePlaybackGrants,
		name:    "offline playback grants",
		// One row per issued offline playback grant, so an account or an
		// administrator can revoke grants and a device can check them when
		// online. Times are second-precision RFC 3339 in UTC, so
		// they compare as text. Rows go once they expire.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS offline_grants (
				id VARCHAR(36) PRIMARY KEY,
				environment VARCHAR(24) NOT NULL,
				account_id VARCHAR(64) NOT NULL,
				installation_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(64) NOT NULL,
				rendition_id VARCHAR(64) NOT NULL,
				content_sha256 VARCHAR(64) NOT NULL,
				issued_at VARCHAR(35) NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				revoked_at VARCHAR(35) NOT NULL DEFAULT '',
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS offline_grants_installation_idx
				ON offline_grants (environment, account_id, installation_id, rendition_id)`,
			`CREATE INDEX IF NOT EXISTS offline_grants_expiry_idx
				ON offline_grants (environment, account_id, expires_at)`,
		},
	},
	{
		version: migrationOfflineGrantRevocations,
		name:    "offline grant revocation records and audit targets",
		// One revocation record per account, installation and rendition
		// replaces revoked grant rows: every grant for that pair issued at or
		// before revoked_through (milliseconds, carried in the grant id) is
		// revoked, so repeated issue and revoke keeps the rows bounded.
		// Audit events gain an opaque target description.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS offline_grant_revocations (
				environment VARCHAR(24) NOT NULL,
				account_id VARCHAR(64) NOT NULL,
				installation_id VARCHAR(36) NOT NULL,
				rendition_key VARCHAR(10) NOT NULL,
				revoked_through BIGINT NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (environment, account_id, installation_id, rendition_key)
			)`,
			`CREATE INDEX IF NOT EXISTS offline_grant_revocations_expiry_idx
				ON offline_grant_revocations (environment, account_id, expires_at)`,
		},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			columns, err := database.tableColumns(ctx, transaction, "authorization_audit_events")
			if err != nil {
				return fmt.Errorf("inspect authorization audit columns: %w", err)
			}
			if columns["target"] {
				return nil
			}
			if _, err := transaction.ExecContext(ctx, `ALTER TABLE authorization_audit_events ADD COLUMN target VARCHAR(255) NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("add authorization audit target: %w", err)
			}
			return nil
		},
	},
	{
		version: migrationOfflineGrantSeries,
		name:    "offline grant series",
		// One series per account, installation and rendition replaces the
		// revocation records: it counts every grant it minted (replaced ones
		// included), the count up to which they are revoked, and the latest
		// expiry of any of them, so a revocation covers every earlier grant
		// until the last one expires, whatever the server clock does.
		// Grant ids now carry the series counter;
		// the earlier time-based records cannot be mapped and are cleared
		// (nothing released used them). Their table stays, empty and unused,
		// because installation snapshots cover every table a migration created.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS offline_grant_series (
				environment VARCHAR(24) NOT NULL,
				account_id VARCHAR(64) NOT NULL,
				installation_id VARCHAR(36) NOT NULL,
				rendition_id VARCHAR(64) NOT NULL,
				rendition_key BIGINT NOT NULL,
				minted_through BIGINT NOT NULL,
				revoked_through BIGINT NOT NULL DEFAULT 0,
				expires_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (environment, account_id, installation_id, rendition_id)
			)`,
			`CREATE INDEX IF NOT EXISTS offline_grant_series_key_idx
				ON offline_grant_series (environment, account_id, installation_id, rendition_key)`,
			`CREATE INDEX IF NOT EXISTS offline_grant_series_expiry_idx
				ON offline_grant_series (environment, account_id, expires_at)`,
			`DELETE FROM offline_grant_revocations`,
		},
	},
	{
		version: migrationOfflineGrantSeriesNumbers,
		name:    "offline grant series numbers",
		// Grant ids carry a series number unique within the account and
		// installation instead of a rendition hash, which could collide.
		// Ids minted before cannot be mapped, so the
		// unreleased grants and series are cleared; devices get new grants at
		// their next refresh. rendition_key is no longer used.
		statements: []string{
			`DELETE FROM offline_grant_series`,
			`DELETE FROM offline_grants`,
		},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			columns, err := database.tableColumns(ctx, transaction, "offline_grant_series")
			if err != nil {
				return fmt.Errorf("inspect offline grant series columns: %w", err)
			}
			if !columns["series_number"] {
				if _, err := transaction.ExecContext(ctx, `ALTER TABLE offline_grant_series ADD COLUMN series_number BIGINT NOT NULL DEFAULT 0`); err != nil {
					return fmt.Errorf("add offline grant series number: %w", err)
				}
			}
			if _, err := transaction.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS offline_grant_series_number_idx
				ON offline_grant_series (environment, account_id, installation_id, series_number)`); err != nil {
				return fmt.Errorf("index offline grant series numbers: %w", err)
			}
			return nil
		},
	},
	{
		version: migrationContentCategoryFlags,
		name:    "content category tag flags",
		// The categories a tag's name hides under the content category rule,
		// as a contentcategory.Mask; 0 for every other
		// kind. A constant default is a catalog-only change, so adding the
		// column rewrites no row. Existing tags then
		// get their flags here, read per library through the name index and
		// written only when nonzero; tags are a small table, and no claim or
		// relationship row is read. The partial index holds only those
		// nonzero rows. The column is added only when missing, so the
		// migration replays over a rebuilt schema.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			// Rule v2 renamed the column to content_category_tags; a replay over its schema adds
			// nothing.
			var renamed bool
			if err := transaction.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
				WHERE table_schema=current_schema() AND table_name='catalog_entities'
				AND column_name='content_category_tags')`).Scan(&renamed); err != nil {
				return fmt.Errorf("inspect content category tags: %w", err)
			}
			if renamed {
				return nil
			}
			if err := database.addColumnIfMissing(ctx, transaction, "catalog_entities", "content_category_excludes",
				"INTEGER NOT NULL DEFAULT 0"); err != nil {
				return err
			}
			// Rule v2's migration (migrationContentCategoryV2) computes every
			// tag's categories, so the rule v1 flags this computed once are
			// not computed here any more.
			if _, err := transaction.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS catalog_entities_content_category_idx
				ON catalog_entities (library_id, kind, content_category_excludes) WHERE content_category_excludes <> 0`); err != nil {
				return fmt.Errorf("index content category flags: %w", err)
			}
			return nil
		},
	},
	{
		version: migrationUserDeviceCredentials,
		name:    "user device credentials",
		// Account-bound media player credentials: the
		// username-plus-code a Jellyfin or DeoVR player presents through the
		// Web gateway. Only a keyed digest of the username and code is stored
		// (code_digest, unique, the lookup key); the owner's identity is
		// sealed under a key derived from the code (owner_seal), so neither
		// the code nor the owner's subject can be read from the database.
		// account_id is the owner's principal identity digest, as for
		// offline grants. owner_seen_at is the owner's latest OIDC request;
		// a credential stops working once it is older than the revalidation
		// window. Times are second-precision RFC 3339 in UTC, so they compare
		// as text. Revoked and expired rows are purged on the account's next
		// create.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS user_device_credentials (
				id VARCHAR(36) PRIMARY KEY,
				environment VARCHAR(24) NOT NULL,
				account_id VARCHAR(64) NOT NULL,
				code_digest VARCHAR(64) NOT NULL,
				owner_seal TEXT NOT NULL,
				device_name VARCHAR(400) NOT NULL,
				purpose VARCHAR(16) NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				last_used_at VARCHAR(35) NOT NULL DEFAULT '',
				expires_at VARCHAR(35) NOT NULL,
				owner_seen_at VARCHAR(35) NOT NULL,
				revoked_at VARCHAR(35) NOT NULL DEFAULT '',
				revoked_reason VARCHAR(32) NOT NULL DEFAULT ''
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS user_device_credentials_digest_idx
				ON user_device_credentials (code_digest)`,
			`CREATE INDEX IF NOT EXISTS user_device_credentials_account_idx
				ON user_device_credentials (environment, account_id, purpose)`,
		},
	},
	{
		version: migrationDeviceCredentialRetirements,
		name:    "device credential retirements and logout token ids",
		// A revoked or expired credential's digest outlives its purged row
		// as a retirement, so a retired player that keeps retrying is still
		// "known but unusable" and never spends a guessing budget; it
		// expires with the credential's own expiry plus a margin.
		// Digest only: no account, device or owner.
		// oidc_logout_token_ids remembers accepted back-channel logout token
		// ids (a digest of issuer and jti) until the replay window ends.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS user_device_credential_retirements (
				environment VARCHAR(24) NOT NULL,
				code_digest VARCHAR(64) NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (environment, code_digest)
			)`,
			`CREATE INDEX IF NOT EXISTS user_device_credential_retirements_expiry_idx
				ON user_device_credential_retirements (environment, expires_at)`,
			`CREATE TABLE IF NOT EXISTS oidc_logout_token_ids (
				environment VARCHAR(24) NOT NULL,
				token_digest VARCHAR(64) NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (environment, token_digest)
			)`,
			`CREATE INDEX IF NOT EXISTS oidc_logout_token_ids_expiry_idx
				ON oidc_logout_token_ids (environment, expires_at)`,
		},
	},
	{
		version: migrationAuthorizationAuditOrder,
		name:    "authorization audit time order",
		// created_at is RFC 3339 text whose fraction drops trailing zeros,
		// so its text order is not time order. The audit list
		// and the retention prune order and compare by auditCreatedOrderSQL,
		// a fixed-width key computed from created_at, and read it through
		// this expression index on (key, id). An index on the expression
		// needs no new column and no backfill, and keys every row, including
		// rows that a server not yet upgraded inserts during a rolling
		// upgrade. The old created_at index is kept: a server not yet upgraded
		// still lists by created_at and prunes by created_at, and dropping it
		// would also take an ACCESS EXCLUSIVE lock on PostgreSQL. A later
		// migration can drop it once no older server remains.
		//
		// Migrations run in one transaction under the migration lock, so the
		// index cannot be built CONCURRENTLY on PostgreSQL: the build holds
		// a SHARE lock (reads continue, audit inserts wait) until the
		// migration commits. Retention
		// pruning bounds the table, and the build is one sort of it:
		// TestAuthorizationAuditOrderIndexBuildEvidence measures it.
		statements: []string{
			authorizationAuditOrderIndexSQL,
		},
	},
	{
		version: migrationFeaturedCategorySnapshots,
		name:    "featured category snapshots",
		// The Categories page's calculated featured families.
		// featured_category_snapshots holds one row per library
		// and content type, written by the background recalculation and only
		// read by the featured read and the scene list's featuredCategory
		// filter; input_stamp (the catalog change generation the run started
		// from) keeps an older run from replacing a newer result.
		// featured_category_runs is the durable lease and last outcome per
		// library, and featured_category_changes counts scene link writes per
		// library for the large-change rule, kept by triggers on
		// scene_entity_relationships, in shards so concurrent writers do not
		// queue on one row (the sum is the count). All three are derived:
		// installation snapshots leave them out and a restore clears them.
		//
		// Unreleased, so it was edited in place: a
		// development database that applied an earlier form must be
		// recreated. 20261113001000 merges after it.
		//
		// They are new tables, so no existing row is rewritten. Their
		// FOREIGN KEY to libraries takes a brief SHARE ROW EXCLUSIVE lock on
		// libraries on PostgreSQL while each CREATE TABLE commits, which only
		// waits for, and briefly blocks, writes to libraries.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS featured_category_snapshots (
				library_id VARCHAR(36) NOT NULL,
				content_category VARCHAR(16) NOT NULL,
				computed_at VARCHAR(35) NOT NULL,
				input_stamp BIGINT NOT NULL,
				scene_count BIGINT NOT NULL,
				tag_link_count BIGINT NOT NULL,
				link_changes BIGINT NOT NULL,
				overlap_threshold DOUBLE PRECISION NOT NULL,
				curation_digest VARCHAR(64) NOT NULL,
				curation_revision BIGINT NOT NULL,
				picks_json TEXT NOT NULL,
				PRIMARY KEY (library_id, content_category),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE IF NOT EXISTS featured_category_runs (
				library_id VARCHAR(36) PRIMARY KEY,
				lease_owner VARCHAR(191) NOT NULL,
				lease_epoch BIGINT NOT NULL,
				lease_expires_unix BIGINT NOT NULL,
				started_at VARCHAR(35) NOT NULL,
				last_finished_at VARCHAR(35) NOT NULL,
				last_outcome VARCHAR(16) NOT NULL,
				last_error TEXT NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE IF NOT EXISTS featured_category_changes (
				library_id VARCHAR(36) NOT NULL,
				shard BIGINT NOT NULL DEFAULT 0,
				changes BIGINT NOT NULL,
				PRIMARY KEY (library_id, shard),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
		},
		// Every scene link insert, update or delete, cascades included,
		// counts on its library through a trigger, the one choke point that
		// no write path can bypass (see createFeaturedLinkTriggersTx).
		repair: func(ctx context.Context, database *Database, tx *sql.Tx) error {
			return database.createFeaturedLinkTriggersTx(ctx, tx)
		},
	},
	{
		version: migrationPHashSlowSeekDeferral,
		name:    "pHash slow-seek deferral state",
		// slow_seek_deferred marks a fingerprint asset whose accurate-seek
		// fallback was deferred for running past its budget. Unlike its
		// error code, which a claim, a cancellation or an abandoned run
		// replaces, it stays until a run completes or fails for another
		// reason, so the asset stays on the long deferral ladder.
		// fallback_starvations counts consecutive attempts whose fallback
		// started with too little of the job's time left, so a starvation
		// that keeps repeating is deferred too. Columns are added only when
		// missing, so the migration replays over a schema rebuilt from older
		// history.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			for _, column := range []struct{ name, definition string }{
				{"slow_seek_deferred", "BOOLEAN NOT NULL DEFAULT FALSE"},
				{"fallback_starvations", "INTEGER NOT NULL DEFAULT 0"},
			} {
				if err := database.addColumnIfMissing(ctx, transaction, "generated_assets", column.name,
					column.definition); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		version: migrationDirectoryVideoIndex,
		name:    "Video presentation lookup for catalog directories",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS presentations_video_edition_idx ON presentations
			((CASE WHEN LOWER(projection) NOT IN ('','flat','rectilinear','2d')
			OR LOWER(stereo_layout) NOT IN ('','mono','none','2d') THEN 1 ELSE 0 END), edition_id)`,
			`ANALYZE presentations`,
		},
	},
	{
		version: migrationVRDetection,
		name:    "vr library sources and vr reclassification proposals",
		// Library_sources.vr_library is the administrator's "VR
		// library" setting: with a VR-shaped frame it is VR evidence for every
		// file in the source. A constant default is a catalog-only change on
		// PostgreSQL, so adding the column rewrites no row, and it is added
		// only when missing so the migration replays over a rebuilt schema.
		// vr_reclassification_proposals holds every change a VR
		// reclassification dry run proposes (paths included, read by
		// administrators only), which is all its apply may change;
		// vr_reclassification_checkpoints holds a run's cursor and counts,
		// written with each batch. Both go with their job. A proposal keeps the
		// blob, frame, and tag or VR library evidence it was made from, so an
		// apply skips it when any of them changed. vr_reevaluation_queue
		// (created in repair, where it was once created per driver) holds
		// re-evaluation requests, one row per scene and request numbered in
		// queue order, queued by every change that can move a scene's VR
		// decision and removed by the drain pass that decides the scene, so
		// queuing never waits on a lock and a drain never drops a request it
		// did not see. (Unreleased: edited in place during review.)
		// The scanner
		// rendition index lets a run walk a library's managed presentations in
		// presentation order without sorting the whole library per batch.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS vr_reclassification_proposals (
				job_id VARCHAR(36) NOT NULL,
				presentation_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				relative_path TEXT NOT NULL,
				rule VARCHAR(64) NOT NULL,
				from_kind VARCHAR(24) NOT NULL,
				from_projection VARCHAR(80) NOT NULL,
				from_stereo_layout VARCHAR(64) NOT NULL,
				from_lens_profile VARCHAR(80) NOT NULL,
				from_origin VARCHAR(64) NOT NULL,
				to_kind VARCHAR(24) NOT NULL,
				to_projection VARCHAR(80) NOT NULL,
				to_stereo_layout VARCHAR(64) NOT NULL,
				to_eye_order VARCHAR(32) NOT NULL,
				to_flat_view_mode VARCHAR(32) NOT NULL,
				to_lens_profile VARCHAR(80) NOT NULL,
				to_horizontal_fov DOUBLE PRECISION NOT NULL,
				to_vertical_fov DOUBLE PRECISION NOT NULL,
				to_origin VARCHAR(64) NOT NULL,
				to_value VARCHAR(80) NOT NULL,
				confidence DOUBLE PRECISION NOT NULL,
				width BIGINT NOT NULL,
				height BIGINT NOT NULL,
				blob_id VARCHAR(36) NOT NULL,
				evidence_tag VARCHAR(240) NOT NULL,
				evidence_library BOOLEAN NOT NULL,
				PRIMARY KEY (job_id, presentation_id),
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS vr_reclassification_proposals_rule_idx
				ON vr_reclassification_proposals (job_id, rule, presentation_id)`,
			`CREATE TABLE IF NOT EXISTS vr_reclassification_checkpoints (
				job_id VARCHAR(36) PRIMARY KEY,
				cursor_id VARCHAR(36) NOT NULL,
				done BOOLEAN NOT NULL,
				examined BIGINT NOT NULL,
				changed BIGINT NOT NULL,
				counts_json TEXT NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scanner_renditions_library_presentation_idx
				ON scanner_renditions (library_id, managed, presentation_id)`,
		},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			if err := database.addColumnIfMissing(ctx, transaction, "library_sources", "vr_library",
				"BOOLEAN NOT NULL DEFAULT FALSE"); err != nil {
				return err
			}
			for _, statement := range []string{
				`CREATE TABLE IF NOT EXISTS vr_reevaluation_queue (
					seq BIGSERIAL PRIMARY KEY,
					scene_id VARCHAR(36) NOT NULL,
					library_id VARCHAR(36) NOT NULL,
					queued_at VARCHAR(35) NOT NULL,
					FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
				)`,
				`CREATE INDEX IF NOT EXISTS vr_reevaluation_queue_order_idx ON vr_reevaluation_queue (queued_at, seq)`,
				`CREATE INDEX IF NOT EXISTS vr_reevaluation_queue_scene_idx ON vr_reevaluation_queue (scene_id, seq)`,
			} {
				if _, err := transaction.ExecContext(ctx, statement); err != nil {
					return fmt.Errorf("create vr re-evaluation queue: %w", err)
				}
			}
			// Projection evidence records the decision source it was decided
			// from (vrDecisionSource). Existing evidence of a presentation with
			// one scanner-managed rendition was decided from that rendition (one
			// statement); one with several gets the rendition the rules read,
			// chosen whether or not its file is available (vrCorrectionSource).
			// Evidence left unknown is adopted by the drain's next decision.
			if err := database.addColumnIfMissing(ctx, transaction, "projection_evidence", "evidence_source",
				"VARCHAR(80) NOT NULL DEFAULT ''"); err != nil {
				return err
			}
			if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE projection_evidence
				SET evidence_source = single.source
				FROM (SELECT presentation_id, MIN(rendition_id || ':' || blob_id) AS source FROM scanner_renditions
					WHERE managed = ? GROUP BY presentation_id HAVING COUNT(*) = 1) single
				WHERE single.presentation_id = projection_evidence.presentation_id
					AND projection_evidence.evidence_source = ''`), true); err != nil {
				return fmt.Errorf("record existing projection evidence sources: %w", err)
			}
			return database.backfillMultiRenditionEvidenceSourcesTx(ctx, transaction)
		},
	},
	{
		version: migrationDirectPlayFirst,
		name:    "Direct play first: source profile and level, device fallbacks, delivery share",
		// video_profile and video_level are FFprobe's values for the
		// first video stream, so clients can probe the exact codec string;
		// files inspected before this stay empty until reinspected. A device's
		// direct-play failures are keyed by a digest of the account and its
		// installation and never name a scene. Plan records keep only the
		// delivery class and reasons for the admin share; times are Unix
		// milliseconds so expiry compares numerically.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS playback_direct_play_failures (
				device_key VARCHAR(64) NOT NULL,
				owner_digest VARCHAR(64) NOT NULL,
				video_codec VARCHAR(80) NOT NULL,
				profile_level VARCHAR(120) NOT NULL,
				size_bucket VARCHAR(24) NOT NULL,
				reason VARCHAR(40) NOT NULL,
				failure_count BIGINT NOT NULL,
				first_failed_at_ms BIGINT NOT NULL,
				last_failed_at_ms BIGINT NOT NULL,
				expires_at_ms BIGINT NOT NULL,
				PRIMARY KEY (device_key, video_codec, profile_level, size_bucket)
			)`,
			`CREATE INDEX IF NOT EXISTS playback_direct_play_failures_expiry_idx
				ON playback_direct_play_failures (expires_at_ms)`,
			`CREATE INDEX IF NOT EXISTS playback_direct_play_failures_owner_idx
				ON playback_direct_play_failures (owner_digest, device_key)`,
			`CREATE TABLE IF NOT EXISTS playback_plan_records (
				id VARCHAR(36) PRIMARY KEY,
				created_at_ms BIGINT NOT NULL,
				delivery_class VARCHAR(24) NOT NULL,
				immersive BOOLEAN NOT NULL,
				direct_play_fallback BOOLEAN NOT NULL,
				reason_codes_json TEXT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS playback_plan_records_created_idx ON playback_plan_records (created_at_ms)`,
		},
		repair: repairDirectPlayFirstSchema,
	},
	{
		version: migrationDirectPlayFirstConverge,
		name:    "Direct play first: converge schemas from earlier builds",
		// A database that applied an earlier build of 20261113080000 never
		// replays it, so this adds what later builds of it create: the failure
		// owner and its index, and the Dolby Vision and chroma inspection
		// columns. Every step is idempotent; on a fresh database it changes
		// nothing.
		statements: []string{`SELECT 1`},
		repair:     repairDirectPlayFirstSchema,
	},
	{
		version: migrationDirectPlayFirstColour,
		name:    "Direct play first: inspected colour properties",
		// Color primaries, transfer, matrix and range let a client probe an
		// exact VP9 or AV1 codec string. The shared repair is idempotent, so
		// this also converges a database that applied an earlier direct-play build.
		statements: []string{`SELECT 1`},
		repair:     repairDirectPlayFirstSchema,
	},
	{
		version: migrationRefreshTargetEntityIndex,
		name:    "Metadata refresh targets by entity and by provider due time, for lookup on open and the backlog",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS metadata_provider_refresh_entity_idx
			ON metadata_provider_refresh_targets (entity_id, next_refresh_at)`,
			`CREATE INDEX IF NOT EXISTS metadata_provider_refresh_provider_due_idx
			ON metadata_provider_refresh_targets (provider_id, next_refresh_at)`,
		},
		// The Provider Hold's reason and when it was set, so the backlog can
		// say why a provider is held. Added only when missing, so the
		// migration replays over a schema rebuilt from older history.
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			for _, column := range []struct{ name, definition string }{
				{"hold_reason", "VARCHAR(80)"},
				{"hold_set_at", "VARCHAR(35)"},
			} {
				if err := database.addColumnIfMissing(ctx, transaction, "metadata_providers", column.name,
					column.definition); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// A session that must be replaced after its GPU stalled tells
		// the client so (playback_restart_required). A constant default is a
		// catalog-only change, and the column is added only when missing, so
		// the migration replays over a schema rebuilt from older history.
		version:    migrationPlaybackFailureCode,
		name:       "Playback session failure code",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "playback_sessions", "failure_code",
				"VARCHAR(40) NOT NULL DEFAULT ''")
		},
	},
	{
		// A transcoded session can start at a resume or restart position
		// (milliseconds of scene time) instead of re-encoding from 0. Added
		// only when missing, so the migration replays over a rebuilt schema.
		version:    migrationPlaybackStartPosition,
		name:       "Playback session start position",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "playback_sessions", "start_position_ms",
				"BIGINT NOT NULL DEFAULT 0")
		},
	},
	{
		// Provider ID details read claim evidence as JSON in SQL.
		// Evidence Core accepted as valid JSON can still fail Postgres's
		// jsonb cast (a \u0000 escape, SQLSTATE 22P05), which would fail the
		// whole read; velvet_try_jsonb answers NULL instead. The exception
		// block runs in a subtransaction, which parallel workers cannot
		// start, so the function is PARALLEL UNSAFE. Replay-safe.
		version:    migrationEvidenceJSONHelper,
		name:       "evidence JSON helper",
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			_, err := transaction.ExecContext(ctx, velvetTryJSONBFunction)
			return err
		},
	},
	{
		version: migrationSceneNumericIDs,
		name:    "Stable numeric scene IDs for players that need numbers",
		// DeoVR keys saved per-video settings by a numeric id. A scene
		// gets the next number on first use; numbers are never reused, so rows
		// outlive their scenes.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS scene_numeric_ids (
				numeric_id BIGINT PRIMARY KEY,
				scene_id VARCHAR(36) NOT NULL UNIQUE,
				created_at VARCHAR(35) NOT NULL
			)`,
		},
	},
	{
		version: migrationInspectionNominalFrameRate,
		name:    "Nominal frame rate of inspected video",
		// frame_rate is the average rate (avg_frame_rate); a variable frame rate
		// file plays frames faster than its average. nominal_frame_rate is
		// r_frame_rate, so a player sized for H.264 levels can use the higher of
		// the two. Rows inspected before have none.
		// The column is added only when missing, so the migration replays over a
		// schema rebuilt from older history.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "media_inspections", "nominal_frame_rate",
				"VARCHAR(40)")
		},
	},
	{
		version: migrationNominalFrameRateBackfillIndex,
		name:    "Partial index of inspections without a nominal frame rate",
		// The nominal frame rate backfill reads its pages from the completed
		// inspections still without a nominal rate, in blob order; the index
		// empties as the backfill proceeds. Its own version, so a database that
		// already ran the column migration gets it too.
		statements: []string{nominalFrameRateBackfillIndexSQL},
	},
	{
		version: migrationInspectionRetryAfter,
		name:    "Deferred media inspections",
		// An inspection whose file's mount is not answering returns to pending
		// with retry_after set, without using an attempt, so the inspector claims
		// other files meanwhile. Added only when
		// missing, so the migration replays over a schema rebuilt from older history.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "media_inspections", "retry_after", "VARCHAR(35)")
		},
	},
	{
		version: migrationInspectionDeferralCount,
		name:    "Media inspection deferral count",
		// Consecutive deferrals because a file's mount was not answering, so
		// they back off and are bounded. Nullable,
		// NULL meaning none; added only when missing, so the migration replays.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "media_inspections", "deferral_count", "INTEGER")
		},
	},
	{
		version: migrationSourceDisabledReason,
		name:    "Library source disabled reason",
		// Why Velvet disabled a library source itself: unresolved_locator for a
		// filesystem source whose locator is not an absolute local path, which
		// startup disables until it has one.
		// Nullable, NULL for an enabled source or one an administrator disabled.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "library_sources", "disabled_reason", "VARCHAR(64)")
		},
	},
	{
		version: migrationSourceDisabledReasonRepair,
		name:    "Library source disabled reason repair",
		// 20261113110400 was published once, in a development build, with other
		// contents: library_sources.locator_resolved, media_inspections.
		// source_unresolved and the media_inspections_runnable index. A database
		// that ran that one skipped the disabled reason. This adds the column if
		// it is missing and drops those leftovers if they are there, so every
		// database ends with the same schema.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			if err := database.addColumnIfMissing(ctx, transaction, "library_sources", "disabled_reason",
				"VARCHAR(64)"); err != nil {
				return err
			}
			if _, err := transaction.ExecContext(ctx, `DROP INDEX IF EXISTS media_inspections_runnable`); err != nil {
				return fmt.Errorf("drop media_inspections_runnable: %w", err)
			}
			if err := database.dropColumnIfPresent(ctx, transaction, "media_inspections", "source_unresolved"); err != nil {
				return err
			}
			return database.dropColumnIfPresent(ctx, transaction, "library_sources", "locator_resolved")
		},
	},
	{
		version: migrationGeneratedAssetReopenCount,
		name:    "Generated asset reopen count",
		// How many times reopening its source reset an asset's attempts, so
		// repair keys derived from attempts stay new after a reopen.
		// Nullable, NULL meaning never; added only when
		// missing, so the migration replays.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "generated_assets", "reopen_count", "INTEGER")
		},
	},
	{
		version: migrationGeneratedAssetSourceWaitIndex,
		name:    "Generated asset source wait index",
		// The source wait sweep reads only the assets waiting for a source;
		// this partial index holds just those,
		// so the sweep costs one empty index scan when nothing waits.
		statements: []string{`CREATE INDEX IF NOT EXISTS generated_assets_source_waits ON generated_assets (id)
			WHERE status = 'failed' AND error_code = 'source_disabled'`},
	},
	{
		version: migrationGeneratedAssetCopyWaitIndex,
		name:    "Generated asset copy wait index",
		// The sweep also resumes assets that waited for any readable copy
		// (no_readable_copy); this index holds both kinds of wait, with the
		// sweep's exact predicate, and replaces the one before. Replays.
		statements: []string{`DROP INDEX IF EXISTS generated_assets_source_waits`,
			`CREATE INDEX IF NOT EXISTS generated_assets_waits ON generated_assets (id)
			WHERE status = 'failed' AND error_code IN ('source_disabled', 'no_readable_copy')`},
	},
	{
		version: migrationSceneMetadataDiscoveryRuns,
		name:    "Scene metadata discovery runs",
		// Each scene discovery run's job, from its creation, once its
		// discovery target is gone, until it ends: while one is
		// queued, running or canceling, the scene's frame-grab cover waits
		// for the agent's. A finished, failed or pruned job releases it by
		// itself. One row per job, so a later run never hides an earlier one.
		// The runs the scheduler dispatched before this migration, their
		// targets already gone, are recorded from their jobs; an older job
		// names its purpose only in its actor.
		statements: []string{`CREATE TABLE IF NOT EXISTS scene_metadata_discovery_runs (
				job_id VARCHAR(36) PRIMARY KEY,
				provider_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				dispatched_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE,
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`CREATE INDEX IF NOT EXISTS scene_metadata_discovery_runs_scene_idx
				ON scene_metadata_discovery_runs (provider_id, scene_id)`,
			// A lost agent cover's re-pull: an intent on the
			// provider's target for the scene, whatever its purpose, that the
			// scheduler dispatches now and the frame-cover gate waits for.
			`ALTER TABLE metadata_provider_refresh_targets
				ADD COLUMN IF NOT EXISTS cover_repull BOOLEAN NOT NULL DEFAULT FALSE`,
		},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			_, _, err := reconcileSceneDiscoveryRuns(ctx, database, transaction)
			return err
		},
	},
	{
		version: migrationSceneDiscoveryRunsByJob,
		name:    "Scene discovery runs by job",
		// 20261117090000 changed shape before release: a
		// database that applied its earlier shape, one run per provider and
		// scene and no cover_repull, is rebuilt here, its runs kept. On the
		// current shape it changes nothing.
		statements: []string{`SELECT 1`},
		repair:     repairSceneDiscoveryRunsByJob,
	},
	{
		version: migrationJobClaimBackoff,
		name:    "Job claim backoff",
		// A queued job whose claim was deferred: how many
		// claims in a row were, and the time before which it is not listed
		// again. Zero for every other job; both columns take a constant
		// default, so adding them rewrites nothing.
		statements: []string{`ALTER TABLE operational_jobs
				ADD COLUMN IF NOT EXISTS claim_deferrals BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE operational_jobs
				ADD COLUMN IF NOT EXISTS claim_not_before_unix_nano BIGINT NOT NULL DEFAULT 0`},
	},
	{
		version: migrationSpriteBackupStills,
		name:    "Sprite backup stills",
		// The backup still picked from a ready sprite, shown
		// while the frame-cover gate holds the scene's cover. A row is for one
		// revision of the sprite (its checksum): a regenerated sprite gets a
		// new pick. An empty storage_key records that every tile was dropped.
		// It is derived, display-only data: never a cover binding.
		statements: []string{`CREATE TABLE IF NOT EXISTS sprite_backup_stills (
				sprite_asset_id VARCHAR(36) PRIMARY KEY,
				sprite_checksum VARCHAR(128) NOT NULL,
				storage_key TEXT NOT NULL,
				checksum VARCHAR(128) NOT NULL,
				timestamp_ms BIGINT NOT NULL,
				created_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (sprite_asset_id) REFERENCES generated_assets(id) ON DELETE CASCADE
			)`},
	},
	{
		version: migrationContentCategoryV2,
		name:    "Content category rule v2",
		// Rule v2 selects scenes by their performers' genders, so
		// it stores what it derives: a tag's categories (the rule v1 flags'
		// column, renamed), each performer's resolved gender, each scene's
		// categories and video formats, and each performer's membership,
		// with the triggers that queue every change. The rows are computed
		// after the migration, in batches, by RefreshContentCategories: this
		// migration only adds columns with constant defaults (no row is
		// rewritten) and queues every scene and performer. The statements are
		// rule v2's schema, all idempotent, so the migration digest (and every
		// test database template) follows them; the repair runs them again
		// with the triggers.
		statements: contentCategoryV2Statements,
		repair:     repairContentCategoryV2,
	},
	{
		version: migrationContentCategoryV2Repairs,
		name:    "Content category rule v2 repairs",
		// Rule v2 fixes: the presentation and
		// edition triggers queue the scene instead of writing its formats
		// (the scene refresh is their one writer), every trigger queues with a
		// lock on an already queued row, rows the refresh cannot write are
		// parked, a reconciliation records its sweeps, a library's content
		// category revision tells featured categories they are due, and the
		// video formats are filled here, so VR and flat lists never lose a
		// scene while the backfill runs. All idempotent.
		statements: contentCategoryV2RepairStatements,
	},
	{
		version: migrationContentCategoryV3,
		name:    "Content category rule v3",
		// Rule v3: a solo woman or man is
		// Straight only. Every scene is queued, as rule v2's backfill was, so
		// the refresh computes its categories again within the drain (about
		// fifteen seconds at 163k scenes); a scene whose categories change
		// queues its performers' memberships and advances its library's
		// content category revision, so featured categories follow, and lists
		// read under a choice say contentCategoriesPending until it is done.
		// Genders and tags are unchanged by the rule, so they are not queued.
		statements: []string{`INSERT INTO content_category_dirty_scenes (scene_id) SELECT id FROM scenes
			ON CONFLICT DO NOTHING`},
	},
	{
		version: migrationStudioProviderGalleries,
		name:    "Studio provider logos are not galleries",
		// A provider's studio image set is the studio's logo, its artwork,
		// never a gallery. Earlier versions recorded it as one,
		// which the studio's Galleries tab listed. This removes those
		// galleries and what describes them; the images, blobs and locations
		// the logo artwork is made from stay. Code, not statements, so the
		// same removal serves an import that finds one left; it removes
		// nothing when run again.
		repair: repairStudioProviderGalleries,
	},
	{
		version: migrationGeneratedAssetImageTone,
		name:    "Generated asset image tone",
		// The tone of a transparent PNG still's visible pixels:
		// light, dark or mixed, or empty for an opaque image or none
		// measured. Added only when missing, so the migration replays.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "generated_assets", "image_tone",
				"VARCHAR(8) NOT NULL DEFAULT ''")
		},
	},
	{
		version: migrationProcessingSummaryRetries,
		name:    "processing summary retries and failure reasons",
		// The processing monitor counts failures by error code and counts a
		// rate-limited lookup whose retry is scheduled apart,
		// every five seconds per open panel. retry_scheduled records that
		// retry on the job; a constant default adds it without a table
		// rewrite. Jobs that ended with the deferral before this column
		// existed are recognized by the message that path always wrote.
		//
		// operational_jobs_recent_failures_idx covers the failure count: a
		// range of completed_at over failed jobs only, with the reason and
		// the retry included, so the count reads the past day's failures
		// index-only. Queued and running jobs stay on
		// operational_jobs_processing_summary_idx, whose repeated keys
		// deduplicate (an index with included columns cannot). Migrations
		// run in one transaction under the migration lock, so the index
		// cannot be built CONCURRENTLY. The ADD COLUMN takes ACCESS
		// EXCLUSIVE on operational_jobs and the transaction keeps it, so
		// every read and write of the table waits through the backfill and
		// the index build (one pass over the table) until the migration
		// commits. Core migrates before it starts its job workers, and an
		// upgrade replaces the running Core, so no writer is live then; a
		// deployment that keeps an older Core running against the same
		// database must stop it first, or its rate-limited completions miss
		// retry_scheduled and count as "not retried" until they age out.
		statements: []string{`SELECT 1`},
		repair:     repairProcessingSummaryRetries,
	},
	{
		version: migrationPerformerPortraitGalleries,
		name:    "Performer provider portraits are not galleries",
		// A stash-box performer's provider image set is the performer's
		// portraits, artwork and never a gallery, as a studio's
		// logos are. Earlier versions recorded it as one, which
		// the performer's Galleries tab listed. Removing tens of thousands of
		// them is data work, not a schema change, so this only records it as
		// a pending catalog data repair (and creates the repairs' table): the
		// cleanup runs after startup in committed batches
		// (CleanUpPerformerPortraitGalleriesBatch), so startup never waits
		// for it. A replay keeps a repair already under way.
		statements: []string{catalogDataRepairsTableSQL,
			pendingCatalogDataRepairSQL(performerPortraitGalleryRepair)},
	},
	{
		version: migrationMainImageRanking,
		name:    "Main image ranking",
		// A target's automatic artwork was the first candidate by priority
		// key, "<provider key>/<image ID>": alphabetical by provider key, then
		// a random image ID. Candidates now carry the provider's
		// own order of its images (source_position), the schema change made
		// here. Ranking every target again is data work, recorded as a
		// pending catalog data repair (RankMainImagesBatch): it runs after
		// startup in committed batches, locking each target, after the
		// portrait gallery cleanup has recorded the order those galleries
		// hold. Added only when missing, so it replays.
		statements: []string{pendingCatalogDataRepairSQL(mainImageRankingRepair)},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			return database.addColumnIfMissing(ctx, transaction, "catalog_artwork_candidates", "source_position",
				"INTEGER")
		},
	},
	{
		version: migrationStudioMarks,
		name:    "Studio square marks",
		// A studio's square mark is artwork in a second role,
		// so it needs no column. Two tables back the emblem a mark may be cut
		// from: an administrator's rejection of a studio's cut, kept until it
		// is undone, and the logo each studio's emblem was last looked for in,
		// so the background pass measures each logo once. Marks for existing
		// studios are made by that pass, in batches, not here. Created only
		// when missing, so the migration replays.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS studio_mark_crop_rejections (
				library_id VARCHAR(36) NOT NULL,
				studio_id VARCHAR(36) NOT NULL,
				rejected_by VARCHAR(191) NOT NULL,
				rejected_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (library_id, studio_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (studio_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
			`CREATE TABLE IF NOT EXISTS studio_mark_crop_checks (
				library_id VARCHAR(36) NOT NULL,
				studio_id VARCHAR(36) NOT NULL,
				logo_asset_id VARCHAR(36) NOT NULL,
				crop_json TEXT NOT NULL DEFAULT '',
				checked_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (library_id, studio_id),
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE,
				FOREIGN KEY (studio_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
			)`,
		},
	},
	{
		version: migrationProblemReports,
		name:    "Problem reports",
		// Opt-in problem reports a person sends to their own server:
		// a support artifact, not an account collection. A row
		// names its owner only by a keyed pseudonym of the sender (never the
		// principal digest other tables hold); its parts are stored here,
		// redacted, so deleting the row deletes every byte of it. An upload
		// arrives as fixed-size chunk rows (no value is rewritten as it
		// grows) and must be finished by receive_by; finishing claims the
		// report first, under a short fenced lease (claim_token until
		// claim_until) that a crashed finish cannot hold. Times are Unix
		// nanoseconds so deadlines and retention compare numbers, not text.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS problem_reports (
				id VARCHAR(36) PRIMARY KEY,
				reference_code VARCHAR(16) NOT NULL UNIQUE,
				owner_digest VARCHAR(64) NOT NULL,
				state VARCHAR(16) NOT NULL CHECK (state IN ('receiving','finishing','ready','failed')),
				description TEXT NOT NULL DEFAULT '',
				platform VARCHAR(24) NOT NULL DEFAULT '',
				app_version VARCHAR(64) NOT NULL DEFAULT '',
				declared_bytes BIGINT NOT NULL DEFAULT 0,
				total_bytes BIGINT NOT NULL DEFAULT 0,
				server_redactions INTEGER NOT NULL DEFAULT 0,
				snapshot_json TEXT NOT NULL DEFAULT '',
				failure_code VARCHAR(64) NOT NULL DEFAULT '',
				created_unix_nano BIGINT NOT NULL,
				receive_by_unix_nano BIGINT NOT NULL,
				completed_unix_nano BIGINT NOT NULL DEFAULT 0,
				expires_unix_nano BIGINT NOT NULL,
				claim_token VARCHAR(36) NOT NULL DEFAULT '',
				claim_until_unix_nano BIGINT NOT NULL DEFAULT 0
			)`,
			`CREATE INDEX IF NOT EXISTS problem_reports_owner_idx ON problem_reports (owner_digest, created_unix_nano)`,
			`CREATE INDEX IF NOT EXISTS problem_reports_state_idx ON problem_reports (state, created_unix_nano)`,
			`CREATE INDEX IF NOT EXISTS problem_reports_expires_idx ON problem_reports (expires_unix_nano)`,
			`CREATE INDEX IF NOT EXISTS problem_reports_receive_by_idx ON problem_reports (receive_by_unix_nano)
				WHERE state IN ('receiving','finishing')`,
			`CREATE TABLE IF NOT EXISTS problem_report_parts (
				report_id VARCHAR(36) NOT NULL REFERENCES problem_reports(id) ON DELETE CASCADE,
				part VARCHAR(16) NOT NULL CHECK (part IN ('device','logs','errors','playback','screenshot')),
				declared_bytes BIGINT NOT NULL CHECK (declared_bytes > 0),
				received_bytes BIGINT NOT NULL DEFAULT 0,
				content BYTEA NOT NULL DEFAULT ''::bytea,
				content_type VARCHAR(40) NOT NULL DEFAULT '',
				server_redactions INTEGER NOT NULL DEFAULT 0,
				PRIMARY KEY (report_id, part)
			)`,
			`CREATE TABLE IF NOT EXISTS problem_report_chunks (
				report_id VARCHAR(36) NOT NULL REFERENCES problem_reports(id) ON DELETE CASCADE,
				part VARCHAR(16) NOT NULL,
				offset_bytes BIGINT NOT NULL CHECK (offset_bytes >= 0),
				content BYTEA NOT NULL,
				PRIMARY KEY (report_id, part, offset_bytes)
			)`,
		},
	},
	{
		// The finish lease was added to the problem reports migration before
		// it shipped; a development database migrated at an earlier state of
		// it gains the columns here (a no-op everywhere else).
		version: migrationProblemReportClaimLease,
		name:    "problem report claim lease",
		statements: []string{
			`ALTER TABLE problem_reports ADD COLUMN IF NOT EXISTS claim_token VARCHAR(36) NOT NULL DEFAULT ''`,
			`ALTER TABLE problem_reports ADD COLUMN IF NOT EXISTS claim_until_unix_nano BIGINT NOT NULL DEFAULT 0`,
		},
	},
	{
		version: migrationGPUFileQuarantine,
		name:    "GPU file quarantine",
		// One heavy file stalling a healthy GPU is marked into a list for
		// manual approval: the file runs in
		// software, the GPU keeps serving everything else. The system adds
		// rows; administrators decide (allow_gpu, keep_cpu), each decision
		// audited. A new, empty table, so the migration takes no lock on any
		// existing one and replays.
		statements: []string{gpuQuarantineTableSQL, gpuQuarantineListIndexSQL},
	},
	{
		version: migrationGPUFileQuarantineRepair,
		name:    "GPU file quarantine repair",
		// The migration above changed before it was ever
		// released. A development database that applied the earlier version
		// skips it, so this adds what changed:
		// the revision and auto-retry columns, the gpu_failing decision and
		// the paging index. Every step checks first: on a database the
		// migration above created it changes nothing, and it replays.
		statements: []string{`SELECT 1`},
		repair:     repairGPUFileQuarantine,
	},
	{
		version: migrationStudioContentMemberships,
		name:    "Studio content memberships",
		// Studios list under a content category as performers do: a studio with at
		// least one scene in the category, counting those scenes, together with a video choice
		// when one is given. This adds the studio membership table, its choice index and the
		// studio queue, replaces the links and merges trigger functions with ones that also
		// queue studios, and records the membership count of existing studios as a pending
		// catalog data repair (RefreshStudioContentMembershipsBatch), which runs after startup in
		// committed batches, so startup never waits. Schema only, all idempotent, so it replays.
		statements: studioContentMembershipStatements,
	},
	{
		version: migrationPerformerIdentity,
		name:    "Cross-provider performer identity",
		// An automatic merge records the evidence it was decided on; an operator's
		// merge leaves it empty. The pair index finds a pair's merge events, reversed ones
		// included, in either direction.
		statements: []string{`ALTER TABLE catalog_entity_merge_events ADD COLUMN IF NOT EXISTS evidence_json TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX IF NOT EXISTS catalog_entity_merge_events_pair_idx
			ON catalog_entity_merge_events (destination_id, source_id)`},
	},
	{
		version: migrationPerformerIdentityChecks,
		name:    "Performer identity check queue",
		// An apply queues its performers for the cross-provider identity check, which runs after it
		// commits. Append-only, like the VR queue: queuing never waits on the drain. A
		// merged-away or deleted performer drops its requests.
		statements: []string{`CREATE TABLE IF NOT EXISTS performer_identity_checks (
				seq BIGSERIAL PRIMARY KEY,
				entity_id VARCHAR(36) NOT NULL REFERENCES catalog_entities(id) ON DELETE CASCADE,
				queued_at VARCHAR(40) NOT NULL)`,
			`CREATE INDEX IF NOT EXISTS performer_identity_checks_entity_idx ON performer_identity_checks (entity_id, seq)`},
	},
	{
		version: migrationPerformerIdentityBackfill,
		name:    "Performer identity backfill checkpoints",
		// A backfill run's walk position and counts, recorded after every batch, so a retried
		// attempt resumes.
		statements: []string{`CREATE TABLE IF NOT EXISTS performer_identity_backfill_checkpoints (
				job_id VARCHAR(36) PRIMARY KEY,
				cursor_id VARCHAR(36) NOT NULL,
				done BOOLEAN NOT NULL,
				examined BIGINT NOT NULL,
				counts_json TEXT NOT NULL,
				updated_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE)`},
	},
	{
		version: migrationPerformerSplits,
		name:    "Performer splits",
		// A performer split into the people its provider IDs belong to: what moved to
		// the new performer, and why, so the split is audited and can be undone.
		statements: []string{`CREATE TABLE IF NOT EXISTS catalog_entity_split_events (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL,
				kind VARCHAR(32) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				new_entity_id VARCHAR(36) NOT NULL,
				reason VARCHAR(120) NOT NULL,
				snapshot_json TEXT NOT NULL,
				evidence_json TEXT NOT NULL,
				occurred_at VARCHAR(35) NOT NULL,
				reversed_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE)`,
			`CREATE INDEX IF NOT EXISTS catalog_entity_split_events_pair_idx
				ON catalog_entity_split_events (entity_id, new_entity_id)`},
	},
	{
		version: migrationRetiredProviderIDs,
		name:    "Retired provider IDs",
		// A provider ID the provider merged into another stays on its entity for
		// matching old references, marked with the current ID it was merged into, so the entity
		// shows one identity. The marks are backfilled from the provider evidence each entity
		// holding two IDs from one provider already has; a later apply keeps them current.
		statements: []string{`SELECT 1`},
		repair: func(ctx context.Context, database *Database, transaction *sql.Tx) error {
			if err := database.addColumnIfMissing(ctx, transaction, "catalog_entity_aliases", "retired_into",
				"VARCHAR(191) NOT NULL DEFAULT ''"); err != nil {
				return err
			}
			return database.backfillRetiredProviderIDs(ctx, transaction)
		},
	},
	{
		version: migrationPerformerIdentityActions,
		name:    "Performer identity backfill actions",
		// What a performer identity backfill did, or a dry run would do:
		// its splits, merges, redirects followed and proposals, in order, so an administrator reads a
		// dry run's actions before an apply, and the two compare action for action.
		// The performers an apply remembers between the performers it walks are
		// one row each, written in the transaction that walked them.
		statements: []string{`CREATE TABLE IF NOT EXISTS performer_identity_backfill_actions (
				job_id VARCHAR(36) NOT NULL,
				seq BIGINT NOT NULL,
				action TEXT NOT NULL,
				PRIMARY KEY (job_id, seq),
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE)`,
			`CREATE TABLE IF NOT EXISTS performer_identity_backfill_members (
				job_id VARCHAR(36) NOT NULL,
				entity_id VARCHAR(36) NOT NULL,
				created_ref TEXT NOT NULL,
				PRIMARY KEY (job_id, entity_id),
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE)`},
	},
	{
		version: migrationPerformerProposalList,
		name:    "Performer proposal list index",
		statements: []string{`CREATE INDEX IF NOT EXISTS metadata_provider_match_candidates_proposal_list_idx
			ON metadata_provider_match_candidates (library_id, match_kind, review_status, id)`},
	},
	{
		version: migrationPerformerIdentityRetries,
		name:    "Performer identity check retries",
		statements: []string{`ALTER TABLE performer_identity_checks ADD COLUMN IF NOT EXISTS attempts INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE performer_identity_checks ADD COLUMN IF NOT EXISTS retry_at VARCHAR(40) NOT NULL DEFAULT ''`},
	},
	{
		version:         migrationContentGenderExpiryIndex,
		name:            "Content gender expiry observation index",
		concurrentIndex: &contentGenderExpiryIndex,
	},
	{
		version: migrationMetadataRefreshPriority,
		name:    "Metadata refresh dispatch order index",
		statements: []string{`CREATE INDEX IF NOT EXISTS metadata_provider_refresh_priority_idx
			ON metadata_provider_refresh_targets
			(provider_id, (CASE WHEN purpose='discovery' OR cover_repull THEN 0 WHEN purpose='interest' THEN 1 ELSE 2 END),
				next_refresh_at, entity_id)`},
	},
	{
		version: migrationSceneLinkSourceInferenceV2,
		name:    "Scene link source inference v2",
		statements: []string{`INSERT INTO scene_link_source_inference (id, updated_at)
			VALUES ('scene_links_v2', '1970-01-01T00:00:00Z') ON CONFLICT (id) DO NOTHING`},
	},
	{
		version:         migrationVerifyContentGenderIndex,
		name:            "Verify content gender expiry observation index",
		concurrentIndex: &contentGenderExpiryIndex,
	},
	{
		version: migrationPerformerProposalPageOrder,
		name:    "Performer proposal page order",
		concurrentIndex: &concurrentMigrationIndex{
			name:       "metadata_provider_match_candidates_proposal_page_idx",
			table:      "metadata_provider_match_candidates",
			definition: `USING btree (library_id, review_status, id) WHERE ((match_kind)::text = ANY (ARRAY['performer_identity'::text, 'performer_tie'::text]))`,
		},
	},
	{
		version:         migrationPerformerProposalPriority,
		name:            "Performer proposal priority",
		concurrentIndex: &performerProposalPriorityIndex,
	},
	{
		version: migrationPreviewRefreshBacklog,
		name:    "Higher priority preview refresh backlog",
		concurrentIndex: &concurrentMigrationIndex{
			name:       "generated_assets_preview_refresh_backlog_idx",
			table:      "generated_assets",
			definition: `USING btree (id) WHERE (((asset_type)::text = ANY (ARRAY['sprite'::text, 'seek_video'::text])) AND ((status)::text = ANY (ARRAY['pending'::text, 'running'::text])))`,
		},
	},
	{
		version: migrationPreviewRefreshActive,
		name:    "Active preview refresh jobs",
		concurrentIndex: &concurrentMigrationIndex{
			name:       "operational_jobs_preview_refresh_active_idx",
			table:      "operational_jobs",
			definition: `USING btree (status, id) WHERE (((job_type)::text = 'generated_asset'::text) AND ((status)::text = ANY (ARRAY['queued'::text, 'running'::text])) AND (request_json ~~ '%` + previewRefreshRequestFragment + `%'::text))`,
		},
	},
	{
		version: migrationPerformerRehomes,
		name:    "Performer provider-ID movements and repair checkpoints",
		statements: []string{
			`CREATE TABLE IF NOT EXISTS performer_identity_corrections (
				id VARCHAR(36) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
				source_id VARCHAR(36) NOT NULL,
				destination_id VARCHAR(36) NOT NULL,
				merge_event_id VARCHAR(36) NOT NULL DEFAULT '',
				evidence_json TEXT NOT NULL,
				occurred_at VARCHAR(35) NOT NULL,
				reversed_at VARCHAR(35) NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX IF NOT EXISTS performer_identity_corrections_source_idx
				ON performer_identity_corrections (library_id, source_id, destination_id)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS performer_identity_corrections_merge_idx
				ON performer_identity_corrections (merge_event_id) WHERE merge_event_id <> ''`,
			`CREATE TABLE IF NOT EXISTS performer_identity_repairs (
				id VARCHAR(64) PRIMARY KEY,
				library_id VARCHAR(36) NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
				next_action INTEGER NOT NULL,
				inputs TEXT NOT NULL,
				events_json TEXT NOT NULL
			)`,
		},
	},
	{
		version: migrationPerformerCastLookup,
		name:    "Performer cast provider-ID lookup",
		concurrentIndex: &concurrentMigrationIndex{
			name:       "scene_provider_cast_ids_idx",
			table:      "scene_provider_metadata_claims",
			definition: `USING gin ((` + performerCastJSONSQL("value_json") + `) jsonb_path_ops) WHERE ((field_name)::text = 'performers'::text)`,
		},
	},
	{
		version:         migrationPerformerRehomePriority,
		name:            "Provider-ID movement proposal order",
		concurrentIndex: &performerProposalPriorityIndex,
	},
	{
		version: migrationDropPerformerProposalPageIndex,
		name:    "Drop superseded performer proposal page index",
		concurrentIndex: &concurrentMigrationIndex{
			name: "metadata_provider_match_candidates_proposal_page_idx",
			drop: true,
		},
	},
	{
		version: migrationPerformerSceneSuppressions,
		name:    "Durable performer scene credit corrections",
		statements: []string{
			`ALTER TABLE performer_identity_corrections ADD COLUMN IF NOT EXISTS scene_reversals_json TEXT NOT NULL DEFAULT '[]'`,
			`CREATE TABLE IF NOT EXISTS performer_scene_credit_suppressions (
				library_id VARCHAR(36) NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
				scene_id VARCHAR(36) NOT NULL REFERENCES scenes (id) ON DELETE CASCADE,
				provider_id VARCHAR(36) NOT NULL REFERENCES metadata_providers (id) ON DELETE CASCADE,
				entity_id VARCHAR(36) NOT NULL,
				retained_entity_id VARCHAR(36) NOT NULL,
				correction_id VARCHAR(36) NOT NULL REFERENCES performer_identity_corrections (id) ON DELETE CASCADE,
				PRIMARY KEY (library_id, scene_id, provider_id, entity_id)
			)`,
			`CREATE INDEX IF NOT EXISTS performer_scene_credit_suppressions_correction_idx
				ON performer_scene_credit_suppressions (correction_id)`,
			`CREATE INDEX IF NOT EXISTS performer_scene_credit_suppressions_entity_idx
				ON performer_scene_credit_suppressions (library_id, entity_id)`,
			`CREATE INDEX IF NOT EXISTS performer_scene_credit_suppressions_retained_idx
				ON performer_scene_credit_suppressions (library_id, retained_entity_id)`,
			`CREATE OR REPLACE VIEW current_performer_scene_credit_suppressions AS
				SELECT fold.library_id, COALESCE(merge.canonical_scene_id, fold.scene_id) AS scene_id,
					fold.scene_id AS origin_scene_id, fold.provider_id, fold.entity_id, fold.retained_entity_id, fold.correction_id
				FROM performer_scene_credit_suppressions fold
				LEFT JOIN scene_identity_merges merge ON merge.source_scene_id = fold.scene_id`,
		},
	},
	{
		version: migrationLibraryDeleteIndexes,
		name:    "Index cascading library references",
		// Lead with the referencing column so each deleted parent can seek
		// straight to its foreign key references. Builds permit writes.
		indexes: []concurrentMigrationIndex{
			{name: "archive_image_locations_image_id_fk_idx", table: "archive_image_locations", definition: "USING btree (image_id)"},
			{name: "archive_image_locations_source_id_fk_idx", table: "archive_image_locations", definition: "USING btree (source_id)"},
			{name: "assisted_curation_proposals_scene_id_fk_idx", table: "assisted_curation_proposals", definition: "USING btree (scene_id)"},
			{name: "assisted_curation_proposals_target_entity_id_fk_idx", table: "assisted_curation_proposals", definition: "USING btree (target_entity_id)"},
			{name: "catalog_entity_split_events_library_id_fk_idx", table: "catalog_entity_split_events", definition: "USING btree (library_id)"},
			{name: "catalog_galleries_cover_image_id_fk_idx", table: "catalog_galleries", definition: "USING btree (cover_image_id)"},
			{name: "catalog_relationship_evidence_library_id_fk_idx", table: "catalog_relationship_evidence", definition: "USING btree (library_id)"},
			{name: "catalog_relationship_evidence_resolved_entity_id_fk_idx", table: "catalog_relationship_evidence", definition: "USING btree (resolved_entity_id)"},
			{name: "client_policy_download_items_library_id_fk_idx", table: "client_policy_download_items", definition: "USING btree (library_id)"},
			{name: "dedupe_candidates_left_scene_id_fk_idx", table: "dedupe_candidates", definition: "USING btree (left_scene_id)"},
			{name: "dedupe_candidates_right_scene_id_fk_idx", table: "dedupe_candidates", definition: "USING btree (right_scene_id)"},
			{name: "extension_relationship_proposals_entity_id_fk_idx", table: "extension_relationship_proposals", definition: "USING btree (entity_id)"},
			{name: "file_lifecycle_operations_library_id_fk_idx", table: "file_lifecycle_operations", definition: "USING btree (library_id)"},
			{name: "file_lifecycle_operations_source_id_fk_idx", table: "file_lifecycle_operations", definition: "USING btree (source_id)"},
			{name: "group_scene_memberships_scene_id_fk_idx", table: "group_scene_memberships", definition: "USING btree (scene_id)"},
			// home_rail_resume and home_rail_favorites are left out: the user-data
			// handoff drops both tables once the user-data plugin holds their rows, so
			// an installation that already handed off has neither table.
			{name: "image_catalog_entities_entity_id_fk_idx", table: "image_catalog_entities", definition: "USING btree (entity_id)"},
			{name: "installation_restore_runs_library_id_fk_idx", table: "installation_restore_runs", definition: "USING btree (library_id)"},
			{name: "marker_tags_tag_id_fk_idx", table: "marker_tags", definition: "USING btree (tag_id)"},
			{name: "metadata_provider_discovery_backfills_library_id_fk_idx", table: "metadata_provider_discovery_backfills", definition: "USING btree (library_id)"},
			{name: "metadata_provider_gallery_backfills_library_id_fk_idx", table: "metadata_provider_gallery_backfills", definition: "USING btree (library_id)"},
			{name: "metadata_provider_marker_items_claim_id_fk_idx", table: "metadata_provider_marker_items", definition: "USING btree (claim_id)"},
			{name: "metadata_provider_marker_items_marker_id_fk_idx", table: "metadata_provider_marker_items", definition: "USING btree (marker_id)"},
			{name: "metadata_provider_marker_items_scene_id_fk_idx", table: "metadata_provider_marker_items", definition: "USING btree (scene_id)"},
			{name: "metadata_provider_refresh_backfills_library_id_fk_idx", table: "metadata_provider_refresh_backfills", definition: "USING btree (library_id)"},
			{name: "metadata_provider_refresh_targets_library_id_fk_idx", table: "metadata_provider_refresh_targets", definition: "USING btree (library_id)"},
			{name: "offline_grants_library_id_fk_idx", table: "offline_grants", definition: "USING btree (library_id)"},
			{name: "performer_identity_repairs_library_id_fk_idx", table: "performer_identity_repairs", definition: "USING btree (library_id)"},
			{name: "performer_scene_credit_suppressions_provider_id_fk_idx", table: "performer_scene_credit_suppressions", definition: "USING btree (provider_id)"},
			{name: "performer_scene_credit_suppressions_scene_id_fk_idx", table: "performer_scene_credit_suppressions", definition: "USING btree (scene_id)"},
			{name: "playback_sessions_edition_id_fk_idx", table: "playback_sessions", definition: "USING btree (edition_id)"},
			{name: "playback_sessions_library_id_fk_idx", table: "playback_sessions", definition: "USING btree (library_id)"},
			{name: "playback_sessions_presentation_id_fk_idx", table: "playback_sessions", definition: "USING btree (presentation_id)"},
			{name: "playback_sessions_rendition_id_fk_idx", table: "playback_sessions", definition: "USING btree (rendition_id)"},
			{name: "playback_sessions_scene_id_fk_idx", table: "playback_sessions", definition: "USING btree (scene_id)"},
			{name: "scan_presence_batches_library_id_fk_idx", table: "scan_presence_batches", definition: "USING btree (library_id)"},
			{name: "scan_presence_batches_source_id_fk_idx", table: "scan_presence_batches", definition: "USING btree (source_id)"},
			{name: "scanner_renditions_presentation_id_fk_idx", table: "scanner_renditions", definition: "USING btree (presentation_id)"},
			{name: "scanner_renditions_rendition_id_fk_idx", table: "scanner_renditions", definition: "USING btree (rendition_id)"},
			{name: "scene_catalog_entity_claims_entity_id_fk_idx", table: "scene_catalog_entity_claims", definition: "USING btree (entity_id)"},
			{name: "scene_catalog_entity_claims_preview_id_fk_idx", table: "scene_catalog_entity_claims", definition: "USING btree (preview_id)"},
			{name: "scene_metadata_claims_preview_id_fk_idx", table: "scene_metadata_claims", definition: "USING btree (preview_id)"},
			{name: "scene_metadata_discovery_runs_scene_id_fk_idx", table: "scene_metadata_discovery_runs", definition: "USING btree (scene_id)"},
			{name: "scene_metadata_override_history_scene_id_fk_idx", table: "scene_metadata_override_history", definition: "USING btree (scene_id)"},
			{name: "scene_provider_metadata_claims_provider_id_fk_idx", table: "scene_provider_metadata_claims", definition: "USING btree (provider_id)"},
			{name: "studio_mark_crop_checks_studio_id_fk_idx", table: "studio_mark_crop_checks", definition: "USING btree (studio_id)"},
			{name: "studio_mark_crop_rejections_studio_id_fk_idx", table: "studio_mark_crop_rejections", definition: "USING btree (studio_id)"},
		},
	},
	{
		version: migrationSceneMatchTransfers,
		name:    "Library-scoped scene aliases and reversible match transfers",
		statements: []string{
			`ALTER TABLE scene_external_aliases ADD COLUMN IF NOT EXISTS library_id VARCHAR(36)`,
			`ALTER TABLE scene_external_aliases DROP CONSTRAINT IF EXISTS scene_external_aliases_pkey`,
			`UPDATE scene_external_aliases a SET library_id=s.library_id FROM scenes s WHERE s.id=a.scene_id AND a.library_id IS NULL`,
			`ALTER TABLE scene_external_aliases ALTER COLUMN library_id SET NOT NULL`,
			`DO $$
			BEGIN
				IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='scene_external_aliases'::regclass
					AND conname='scene_external_aliases_library_pkey') THEN
					ALTER TABLE scene_external_aliases ADD CONSTRAINT scene_external_aliases_library_pkey PRIMARY KEY (library_id, namespace, external_id);
				END IF;
			END $$`,
			`CREATE TABLE IF NOT EXISTS scene_match_transfer_events (
				id VARCHAR(36) PRIMARY KEY,
				source_library_id VARCHAR(36) NOT NULL,
				target_library_id VARCHAR(36) NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
				fingerprint VARCHAR(64) NOT NULL,
				changes_json TEXT NOT NULL,
				applied_at VARCHAR(35) NOT NULL,
				undone_at VARCHAR(35)
			)`,
			`CREATE INDEX IF NOT EXISTS scene_match_transfer_events_target_idx ON scene_match_transfer_events (target_library_id)`,
		},
	},
	{
		version: migrationSceneTransferUndo,
		name:    "Track operator scene identity changes",
		concurrentIndex: &concurrentMigrationIndex{
			name: "scene_external_aliases_lookup_idx", table: "scene_external_aliases",
			definition: "USING btree (namespace, external_id)",
		},
		statements: []string{
			`ALTER TABLE scenes ADD COLUMN IF NOT EXISTS manual_identity_revision BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE metadata_provider_refresh_targets ADD COLUMN IF NOT EXISTS scene_match_transfer_id VARCHAR(36) NOT NULL DEFAULT ''`,
		},
	},
	{
		version: migrationScrubberPriority,
		name:    "Scrubber priority marks",
		// The queued sprite and seek manifest jobs a viewer's scene cards asked
		// to go first: the job and when it was last asked for,
		// never who asked. A small table of its own, bounded and pruned as it
		// is written, so operational_jobs is not altered.
		statements: []string{scrubberPriorityTableSQL, scrubberPriorityOrderIndexSQL},
	},
	{
		version: migrationDevicePairings,
		name:    "device pairings and paired device credentials",
		// Pairing codes and QuickConnect (Jellyfin plan piece 2).
		// A paired credential is a random token, not a username and
		// code: secret_kind tells them apart, and its code_digest is a keyed
		// digest of the token (the token is never stored). The client fields
		// are what the player named itself when it paired.
		//
		// device_pairings holds a pairing until it is redeemed or lapses:
		// kind is code (made by the signed-in owner, owner known at
		// creation) or quick_connect (started by a player, owner set when the
		// owner approves its code). code_digest and secret_digest are keyed
		// digests; the owner is sealed (owner_seal) and only account_id, the
		// principal identity digest, is in the clear. Only one live pairing
		// may hold a code, so a short QuickConnect code names one pairing.
		// Rows are purged a day after they expire.
		statements: []string{
			`ALTER TABLE user_device_credentials
				ADD COLUMN IF NOT EXISTS secret_kind VARCHAR(16) NOT NULL DEFAULT 'username_code'
					CHECK (secret_kind IN ('username_code','token'))`,
			`ALTER TABLE user_device_credentials
				ADD COLUMN IF NOT EXISTS client_name VARCHAR(400) NOT NULL DEFAULT ''`,
			`ALTER TABLE user_device_credentials
				ADD COLUMN IF NOT EXISTS client_version VARCHAR(100) NOT NULL DEFAULT ''`,
			`ALTER TABLE user_device_credentials
				ADD COLUMN IF NOT EXISTS device_id VARCHAR(400) NOT NULL DEFAULT ''`,
			`CREATE TABLE IF NOT EXISTS device_pairings (
				id VARCHAR(36) PRIMARY KEY,
				environment VARCHAR(24) NOT NULL,
				kind VARCHAR(16) NOT NULL CHECK (kind IN ('code','quick_connect')),
				code_digest VARCHAR(64) NOT NULL,
				secret_digest VARCHAR(64) NOT NULL DEFAULT '',
				account_id VARCHAR(64) NOT NULL DEFAULT '',
				owner_seal TEXT NOT NULL DEFAULT '',
				state VARCHAR(16) NOT NULL CHECK (state IN ('pending','approved','redeemed','expired')),
				client_name VARCHAR(400) NOT NULL DEFAULT '',
				client_version VARCHAR(100) NOT NULL DEFAULT '',
				device_name VARCHAR(400) NOT NULL DEFAULT '',
				device_id VARCHAR(400) NOT NULL DEFAULT '',
				credential_id VARCHAR(36) NOT NULL DEFAULT '',
				created_at VARCHAR(35) NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				approved_at VARCHAR(35) NOT NULL DEFAULT '',
				redeemed_at VARCHAR(35) NOT NULL DEFAULT ''
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS device_pairings_live_code_idx
				ON device_pairings (environment, kind, code_digest) WHERE state IN ('pending', 'approved')`,
			`CREATE UNIQUE INDEX IF NOT EXISTS device_pairings_secret_idx
				ON device_pairings (secret_digest) WHERE secret_digest <> ''`,
			`CREATE INDEX IF NOT EXISTS device_pairings_expiry_idx
				ON device_pairings (environment, expires_at)`,
			`CREATE INDEX IF NOT EXISTS device_pairings_account_idx
				ON device_pairings (environment, account_id, kind)`,
		},
	},
	{
		version: migrationPerformerStaysSeen,
		name:    "Match Review stays cards marked seen",
		// "Seen" on a provider ID move card whose every ID stays:
		// one row per pair the card showed (the provider ID, its current record
		// and the proposed one), with a fingerprint of the evidence it showed,
		// who and when. A review acknowledgment only, never identity evidence:
		// the identity check and every decision ignore it. The card leaves the
		// pending list while the fingerprint matches its evidence.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS performer_stays_seen (
				library_id VARCHAR(36) NOT NULL REFERENCES libraries (id) ON DELETE CASCADE,
				namespace VARCHAR(120) NOT NULL,
				external_id VARCHAR(191) NOT NULL,
				source_id VARCHAR(36) NOT NULL,
				destination_id VARCHAR(36) NOT NULL,
				evidence_fingerprint VARCHAR(64) NOT NULL,
				seen_by VARCHAR(191) NOT NULL,
				seen_at VARCHAR(35) NOT NULL,
				PRIMARY KEY (library_id, namespace, external_id, source_id, destination_id)
			)`,
		},
	},
	{
		version: migrationMetadataConnectionSettings,
		name:    "metadata provider connection settings",
		// A plugin connection's local-network confirmation and enabled options.
		statements: []string{`ALTER TABLE metadata_providers ADD COLUMN IF NOT EXISTS connection_settings_json TEXT`},
	},
	{
		version: migrationMetadataSceneCredits,
		name:    "metadata scene credits",
		// TMDB and plugin connections with the default fields also accept credits.
		statements: []string{
			`UPDATE metadata_providers SET allowed_fields_json='["credits","external_alias","name","overview","performers","poster_path","release_date","studio"]'
				WHERE provider_key='tmdb' AND allowed_fields_json IN ('["external_alias","name","overview","performers","poster_path","release_date","studio"]','["external_alias","name","overview","poster_path","release_date","studio","performers"]')`,
			`UPDATE metadata_providers SET allowed_fields_json='["aliases","band_size","birth_date","breast_type","career_end_year","career_start_year","cast_names","code","country","credits","cup_size","death_date","details","director","disambiguation","ethnicity","external_alias","eye_color","gender","hair_color","height_cm","hip_size","marker_set","name","overview","performers","piercings","release_date","studio","tags","tattoos","title","urls","waist_size"]'
				WHERE provider_key LIKE 'plugin-%' AND allowed_fields_json='["aliases","band_size","birth_date","breast_type","career_end_year","career_start_year","cast_names","code","country","cup_size","death_date","details","director","disambiguation","ethnicity","external_alias","eye_color","gender","hair_color","height_cm","hip_size","marker_set","name","overview","performers","piercings","release_date","studio","tags","tattoos","title","urls","waist_size"]'`,
		},
	},
	{
		version: migrationTimedActionVariants,
		name:    "timed action variants",
		statements: []string{
			`ALTER TABLE media_timed_action_bindings ADD COLUMN IF NOT EXISTS variant VARCHAR(40) NOT NULL DEFAULT ''`,
			`ALTER TABLE media_timed_action_bindings ADD COLUMN IF NOT EXISTS label VARCHAR(64) NOT NULL DEFAULT ''`,
			`ALTER TABLE media_timed_action_bindings ADD COLUMN IF NOT EXISTS is_default BOOLEAN NOT NULL DEFAULT TRUE`,
			`ALTER TABLE media_timed_action_bindings DROP CONSTRAINT IF EXISTS media_timed_action_bindings_pkey`,
			`ALTER TABLE media_timed_action_bindings ADD PRIMARY KEY (rendition_id, axis, variant)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS media_timed_action_bindings_default_idx
				ON media_timed_action_bindings (rendition_id, axis) WHERE is_default`,
		},
	},
	{
		version: migrationDeviceDownloads,
		name:    "device downloads",
		// A device download is a converted copy packaged for one device. Its
		// row outlives the package (expires_at) until retain_until, so its
		// offline playback grant can be refreshed. Times are second-precision
		// RFC 3339 in UTC, so they compare as text.
		statements: []string{
			`ALTER TABLE playback_sessions ADD COLUMN IF NOT EXISTS purpose VARCHAR(16) NOT NULL DEFAULT 'stream'`,
			`ALTER TABLE offline_grants ADD COLUMN IF NOT EXISTS converted BOOLEAN NOT NULL DEFAULT FALSE`,
			`CREATE TABLE IF NOT EXISTS device_downloads (
				id VARCHAR(36) PRIMARY KEY,
				environment VARCHAR(24) NOT NULL,
				account_id VARCHAR(64) NOT NULL,
				installation_id VARCHAR(36) NOT NULL,
				library_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(64) NOT NULL,
				rendition_id VARCHAR(64) NOT NULL,
				request_key VARCHAR(64) NOT NULL,
				session_id VARCHAR(36) NOT NULL DEFAULT '',
				token_digest VARCHAR(64) NOT NULL,
				policy_subject VARCHAR(64) NOT NULL,
				policy_roles TEXT NOT NULL,
				device_class VARCHAR(16) NOT NULL,
				content_sha256 VARCHAR(64) NOT NULL DEFAULT '',
				size_bytes BIGINT NOT NULL DEFAULT 0,
				created_at VARCHAR(35) NOT NULL,
				expires_at VARCHAR(35) NOT NULL,
				retain_until VARCHAR(35) NOT NULL,
				revoked_at VARCHAR(35) NOT NULL DEFAULT '',
				FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS device_downloads_token_idx ON device_downloads (token_digest)`,
			`CREATE INDEX IF NOT EXISTS device_downloads_account_idx
				ON device_downloads (environment, account_id, installation_id)`,
			`CREATE INDEX IF NOT EXISTS device_downloads_library_id_fk_idx ON device_downloads (library_id)`,
		},
	},
	{
		version: migrationMarkerTitleLanguages,
		name:    "marker title languages",
		// BCP 47 title languages; NULL is undetermined. Existing rows are filled
		// from their provider plugin's manifest by BackfillMarkerTitleLanguages.
		statements: []string{
			`ALTER TABLE scene_markers ADD COLUMN IF NOT EXISTS title_language VARCHAR(16)`,
			`ALTER TABLE metadata_provider_marker_items ADD COLUMN IF NOT EXISTS title_language VARCHAR(16)`,
		},
	},
	{
		version: migrationGPUQuarantineTimeoutRelease,
		name:    "GPU quarantine timeout release",
		// Only a strong decode error keeps a file off the GPU now; a run that
		// only timed out goes to software once. Files the system listed for a
		// single timeout, and no administrator decided, are released. Files
		// with more than one stall keep their row for review, as do every
		// administrator decision. Replays.
		statements: []string{`DELETE FROM gpu_file_quarantine
			WHERE decision IN ('pending', 'gpu_failing') AND stall_count = 1
			AND stall_trigger IN ('stall_timeout', 'job_deadline', 'playback_first_output', 'playback_mid_stream')`},
	},
	{
		version: migrationPlaybackNetworkCaps,
		name:    "playback network caps",
		// Each row uses the direct-play device digest and Unix millisecond timestamps.
		statements: []string{
			`CREATE TABLE IF NOT EXISTS playback_network_caps (
				device_key VARCHAR(64) PRIMARY KEY,
				owner_digest VARCHAR(64) NOT NULL,
				bitrate BIGINT NOT NULL,
				downshifted_at_ms BIGINT NOT NULL,
				updated_at_ms BIGINT NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS playback_network_caps_downshift_idx
				ON playback_network_caps (downshifted_at_ms)`,
			`CREATE INDEX IF NOT EXISTS playback_network_caps_owner_idx
				ON playback_network_caps (owner_digest, updated_at_ms DESC, device_key)`,
		},
	},
	{
		version: migrationSceneSearchDocuments,
		name:    "scene search documents",
		// Folded search text per scene and entity, filled here and kept current by triggers
		// (search_documents.go). Trigram indexes are built at startup when pg_trgm is available.
		statements: sceneSearchStatements(),
	},
	{
		version: migrationSearchDocumentQueues,
		name:    "search document queues",
		// Writes queue the scenes and entities they change; RefreshSearchDocuments and searches
		// refresh them (search_documents.go), so a bulk write no longer refreshes in its statement.
		statements: searchQueueStatements(),
	},
	{
		version: migrationSceneSearchDescriptions,
		name:    "scene search descriptions",
		// Each scene's resolved description joins its search document at the lowest weight
		// (search_documents.go).
		statements: searchDescriptionStatements(),
	},
	{
		version: migrationLocationContentTypes,
		name:    "location content types and manual video classification",
		statements: []string{
			`ALTER TABLE library_sources ADD COLUMN IF NOT EXISTS content_type TEXT NOT NULL DEFAULT 'mixed'
				CHECK (content_type IN ('mixed','scene','film','gallery'))`,
			`ALTER TABLE scenes ADD COLUMN IF NOT EXISTS content_type_override TEXT
				CHECK (content_type_override IN ('scene','film'))`,
		},
	},
	{
		version: migrationSourceOrganization,
		name:    "source organization preferences and nested folder rules",
		statements: []string{
			`ALTER TABLE library_sources ADD COLUMN IF NOT EXISTS organization_json TEXT NOT NULL DEFAULT '{}'
			  CHECK (jsonb_typeof(organization_json::jsonb) = 'object')`,
		},
	},
	{
		version: migrationProviderArtworkQueue,
		name:    "provider artwork thumbnail queue",
		statements: []string{
			`CREATE INDEX IF NOT EXISTS generated_assets_provider_artwork_queue_idx ON generated_assets (job_id)
 WHERE status IN ('pending','running') AND job_id IS NOT NULL AND asset_type = 'thumbnail'
 AND parameters_json LIKE '%"recipeVersion":"provider-%'`,
		},
	},
	{
		version: migrationNonSpriteQueue,
		name:    "Active non-sprite generation queue",
		concurrentIndex: &concurrentMigrationIndex{
			name:       "generated_assets_non_sprite_queue_idx",
			table:      "generated_assets",
			definition: `USING btree (asset_type, job_id) WHERE (((status)::text = ANY (ARRAY['pending'::text, 'running'::text])) AND ((asset_type)::text <> 'sprite'::text) AND (job_id IS NOT NULL))`,
		},
	},
	{
		version: migrationRetryAssetQueue,
		name:    "Recover queued attempts after generation failure or invalidation",
		concurrentIndex: &concurrentMigrationIndex{
			name:       "generated_assets_retry_queue_idx",
			table:      "generated_assets",
			definition: `USING btree (asset_type, job_id) WHERE (((status)::text = ANY (ARRAY['failed'::text, 'stale'::text])) AND ((asset_type)::text <> 'sprite'::text) AND (job_id IS NOT NULL))`,
		},
	},
	{version: migrationCompletedLookupWindow, name: "Cover provider throughput windows without loading event details",
		concurrentIndex: &concurrentMigrationIndex{name: "metadata_completed_window_idx", table: "metadata_provider_events",
			definition: `USING btree (provider_id, occurred_at) INCLUDE (entity_id) WHERE ((action)::text = 'run_completed'::text)`}},
	{version: migrationBrowseIndexes, name: "Index browsable albums, artwork targets and portrait candidates", indexes: []concurrentMigrationIndex{
		{name: "catalog_album_page_idx", table: "catalog_galleries", definition: `USING btree (library_id, created_at, id) WHERE ((provider_content_role)::text <> 'artwork'::text)`},
		{name: "catalog_artwork_target_role_idx", table: "catalog_artwork_bindings", definition: `USING btree (target_kind, role, target_id)`},
		{name: "renditions_portrait_idx", table: "renditions", definition: `USING btree (presentation_id) WHERE ((width > 0) AND (height > width))`},
	}},
	{version: migrationBrowsePages, name: "Track image and scene browse membership changes", statements: browsePageMigration()},
	// Preserve the image index on upgrade. Scene membership now includes
	// films, so invalidate only that shared readiness marker.
	{version: migrationDurableBrowsePages, name: "Persist browse membership and track films alongside scenes", statements: []string{
		"ALTER TABLE browse_page_members SET LOGGED",
		"ALTER TABLE browse_page_changes SET LOGGED",
		"ALTER TABLE browse_page_ready SET LOGGED",
		"DELETE FROM browse_page_ready WHERE kind='scene'",
	}},
	{version: migrationImageSortKey, name: "Track visible image ordering by name", statements: []string{
		`ALTER TABLE browse_page_members ADD COLUMN IF NOT EXISTS image_name text`,
		`CREATE OR REPLACE FUNCTION browse_image_rename() RETURNS trigger AS $$
 BEGIN
 INSERT INTO browse_page_changes VALUES ('image','id',NEW.id);
 RETURN NULL; END; $$ LANGUAGE plpgsql`,
		`CREATE OR REPLACE TRIGGER browse_image_rename AFTER UPDATE ON catalog_images FOR EACH ROW
 WHEN (OLD.title IS DISTINCT FROM NEW.title) EXECUTE FUNCTION browse_image_rename()`,
		`UPDATE browse_page_members m SET image_name=lower(ci.title) FROM catalog_images ci
 WHERE m.kind='image' AND m.id=ci.id AND m.image_name IS NULL`,
	}},
	{version: migrationDiscoveryNameIndexes, name: "Index catalog discovery by name", indexes: []concurrentMigrationIndex{
		{name: "discovery_visible_image_idx", table: "browse_page_members", definition: `USING btree (library_id, image_name, id) WHERE (kind = 'image'::text)`},
		{name: "discovery_marker_title_idx", table: "scene_markers", definition: `USING btree (lower((title)::text), id)`},
		// A path can exceed the B-tree tuple limit. Keep those IDs separately so
		// even an exceptionally long filename can be imported and sorted in full.
		{name: "discovery_file_name_idx", table: "file_locations", definition: `USING btree (library_id, lower(relative_path), id) WHERE (octet_length(lower(relative_path)) <= 2048)`},
		{name: "discovery_long_path_idx", table: "file_locations", definition: `USING btree (library_id, id) WHERE (octet_length(lower(relative_path)) > 2048)`},
	}},
	{version: migrationVisibleImageDate, name: "Track update dates of visible images", statements: []string{
		`ALTER TABLE browse_page_members ADD COLUMN IF NOT EXISTS image_updated_at varchar(35)`,
		`CREATE OR REPLACE FUNCTION browse_image_timestamp() RETURNS trigger AS $$
 BEGIN
 INSERT INTO browse_page_changes VALUES ('image','timestamp',NEW.id);
 RETURN NULL; END; $$ LANGUAGE plpgsql`,
		`CREATE OR REPLACE TRIGGER browse_image_timestamp AFTER UPDATE ON catalog_images FOR EACH ROW
 WHEN (OLD.updated_at IS DISTINCT FROM NEW.updated_at AND OLD.title IS NOT DISTINCT FROM NEW.title)
 EXECUTE FUNCTION browse_image_timestamp()`,
		`UPDATE browse_page_members m SET image_updated_at=ci.updated_at FROM catalog_images ci
 WHERE m.kind='image' AND m.id=ci.id AND m.image_updated_at IS NULL`,
	}},
	{version: migrationDiscoveryBrowseIndexes, name: "Index gallery names, library counts and discovery dates", indexes: []concurrentMigrationIndex{
		{name: "discovery_gallery_name_idx", table: "catalog_galleries", definition: `USING btree (library_id, lower((name)::text), id) WHERE (((gallery_kind)::text <> 'folder'::text) AND ((provider_content_role)::text <> 'artwork'::text))`},
		{name: "discovery_file_count_idx", table: "file_locations", definition: `USING btree (library_id)`},
		{name: "discovery_scene_count_idx", table: "scenes", definition: `USING btree (library_id)`},
		{name: "discovery_visible_image_updated_idx", table: "browse_page_members", definition: `USING btree (library_id, image_updated_at, id) WHERE (kind = 'image'::text)`},
		{name: "discovery_file_updated_idx", table: "file_locations", definition: `USING btree (library_id, updated_at, id)`},
		{name: "discovery_file_created_idx", table: "file_locations", definition: `USING btree (library_id, created_at, id)`},
		{name: "discovery_marker_created_idx", table: "scene_markers", definition: `USING btree (created_at, id)`},
		{name: "discovery_marker_updated_idx", table: "scene_markers", definition: `USING btree (updated_at, id)`},
	}},
	// Keep the name index off the artwork-heavy gallery table. File time ties
	// use incremental sort on id so repeated timestamps can share index entries.
	{version: migrationBrowseWriteCost, name: "Reduce discovery index churn during imports", indexes: []concurrentMigrationIndex{
		{name: "discovery_file_time_idx", table: "file_locations", definition: `USING btree (library_id, updated_at)`},
		{name: "discovery_file_updated_idx", drop: true},
		{name: "discovery_gallery_name_idx", drop: true},
	}, statements: []string{
		`CREATE TABLE IF NOT EXISTS discovery_gallery_names (
 id varchar(36) PRIMARY KEY REFERENCES catalog_galleries(id) ON DELETE CASCADE ON UPDATE CASCADE,
 library_id varchar(36) NOT NULL, sort_name text NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS discovery_gallery_order_idx ON discovery_gallery_names(library_id,sort_name,id)`,
		`CREATE OR REPLACE FUNCTION sync_gallery_name() RETURNS trigger AS $$
 BEGIN
 IF NEW.gallery_kind<>'folder' AND NEW.provider_content_role<>'artwork' THEN
   INSERT INTO discovery_gallery_names VALUES (NEW.id,NEW.library_id,lower(NEW.name))
   ON CONFLICT (id) DO UPDATE SET library_id=excluded.library_id,sort_name=excluded.sort_name;
 ELSIF TG_OP='UPDATE' THEN
   DELETE FROM discovery_gallery_names WHERE id=NEW.id;
 END IF;
 RETURN NULL; END; $$ LANGUAGE plpgsql`,
		`CREATE OR REPLACE TRIGGER gallery_name_insert AFTER INSERT ON catalog_galleries FOR EACH ROW
 WHEN (NEW.gallery_kind<>'folder' AND NEW.provider_content_role<>'artwork') EXECUTE FUNCTION sync_gallery_name()`,
		`CREATE OR REPLACE TRIGGER gallery_name_update AFTER UPDATE ON catalog_galleries FOR EACH ROW
 WHEN ((OLD.library_id,OLD.name,OLD.gallery_kind,OLD.provider_content_role) IS DISTINCT FROM
       (NEW.library_id,NEW.name,NEW.gallery_kind,NEW.provider_content_role)
   AND ((OLD.gallery_kind<>'folder' AND OLD.provider_content_role<>'artwork')
     OR (NEW.gallery_kind<>'folder' AND NEW.provider_content_role<>'artwork')))
 EXECUTE FUNCTION sync_gallery_name()`,
		`INSERT INTO discovery_gallery_names SELECT id,library_id,lower(name) FROM catalog_galleries
 WHERE gallery_kind<>'folder' AND provider_content_role<>'artwork' ON CONFLICT (id) DO NOTHING`,
		`CREATE OR REPLACE TRIGGER browse_image_timestamp AFTER UPDATE ON catalog_images FOR EACH ROW
 WHEN (OLD.updated_at IS DISTINCT FROM NEW.updated_at AND
 (OLD.id,OLD.library_id,OLD.blob_id,OLD.created_at,OLD.title) IS NOT DISTINCT FROM
 (NEW.id,NEW.library_id,NEW.blob_id,NEW.created_at,NEW.title))
 EXECUTE FUNCTION browse_image_timestamp()`,
	}},
	// Lengths are stored in the background (MaintainBrowsePages). Pages compute
	// them from the renditions until none is missing.
	{version: migrationSceneLength, name: "Store scene lengths with browse membership", statements: []string{
		`ALTER TABLE browse_page_members ADD COLUMN IF NOT EXISTS duration_ms bigint`,
	}},
	{version: migrationSceneLengthIndexes, name: "Index scenes by length and track its changes", statements: sceneLengthMigration(), indexes: []concurrentMigrationIndex{
		{name: "browse_page_length_idx", table: "browse_page_members", definition: `USING btree (kind, library_id, duration_ms, id) WHERE (kind = ANY (ARRAY['scene'::text, 'film'::text]))`},
		{name: "browse_page_length_missing_idx", table: "browse_page_members", definition: `USING btree (kind, id) WHERE ((kind = ANY (ARRAY['scene'::text, 'film'::text])) AND (duration_ms IS NULL))`},
	}},
}

// contentCategoryRuleMigrations names the migration that computes the stored values again for
// each content category rule version (contentcategory.Version): a new version needs one.
var contentCategoryRuleMigrations = map[string]int64{
	"2": migrationContentCategoryV2,
	"3": migrationContentCategoryV3,
}

// repairSceneDiscoveryRunsByJob rebuilds scene_metadata_discovery_runs keyed
// by job when an earlier shape keyed it by provider and scene, adds
// cover_repull when missing, and records the runs of active discovery jobs.
func repairSceneDiscoveryRunsByJob(ctx context.Context, database *Database, transaction *sql.Tx) error {
	var keyedByJob bool
	if err := transaction.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu ON kcu.constraint_name=tc.constraint_name
			AND kcu.table_schema=tc.table_schema AND kcu.table_name=tc.table_name
		WHERE tc.table_schema=current_schema() AND tc.table_name='scene_metadata_discovery_runs'
		AND tc.constraint_type='PRIMARY KEY' AND kcu.column_name='job_id')`).Scan(&keyedByJob); err != nil {
		return fmt.Errorf("inspect scene discovery runs: %w", err)
	}
	statements := []string{}
	if !keyedByJob {
		statements = append(statements,
			`CREATE TABLE scene_metadata_discovery_runs_by_job (
				job_id VARCHAR(36) PRIMARY KEY,
				provider_id VARCHAR(36) NOT NULL,
				scene_id VARCHAR(36) NOT NULL,
				dispatched_at VARCHAR(35) NOT NULL,
				FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE,
				FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
				FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
			)`,
			`INSERT INTO scene_metadata_discovery_runs_by_job (job_id, provider_id, scene_id, dispatched_at)
				SELECT job_id, provider_id, scene_id, dispatched_at FROM scene_metadata_discovery_runs
				ON CONFLICT (job_id) DO NOTHING`,
			`DROP TABLE scene_metadata_discovery_runs`,
			`ALTER TABLE scene_metadata_discovery_runs_by_job RENAME TO scene_metadata_discovery_runs`,
			`ALTER TABLE scene_metadata_discovery_runs RENAME CONSTRAINT scene_metadata_discovery_runs_by_job_pkey
				TO scene_metadata_discovery_runs_pkey`)
	}
	statements = append(statements,
		`CREATE INDEX IF NOT EXISTS scene_metadata_discovery_runs_scene_idx
			ON scene_metadata_discovery_runs (provider_id, scene_id)`,
		`ALTER TABLE metadata_provider_refresh_targets
			ADD COLUMN IF NOT EXISTS cover_repull BOOLEAN NOT NULL DEFAULT FALSE`)
	for _, statement := range statements {
		if _, err := transaction.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild scene discovery runs: %w", err)
		}
	}
	_, _, err := reconcileSceneDiscoveryRuns(ctx, database, transaction)
	return err
}

// repairContentCategoryV2 installs rule v2's stored values, renaming the
// rule v1 tag flags' column when it is still there, and queues the backfill.
func repairContentCategoryV2(ctx context.Context, database *Database, transaction *sql.Tx) error {
	var excludes, tags bool
	if err := transaction.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
			AND table_name='catalog_entities' AND column_name='content_category_excludes'),
		EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
			AND table_name='catalog_entities' AND column_name='content_category_tags')`).
		Scan(&excludes, &tags); err != nil {
		return fmt.Errorf("inspect content category tags: %w", err)
	}
	if excludes {
		// The rule v1 column is renamed; when a replay left it beside the rule v2 column, it is
		// dropped (every tag's categories are computed again below).
		rename := `ALTER TABLE catalog_entities RENAME COLUMN content_category_excludes TO content_category_tags`
		if tags {
			rename = `ALTER TABLE catalog_entities DROP COLUMN content_category_excludes`
		}
		for _, statement := range []string{
			`DROP INDEX IF EXISTS catalog_entities_content_category_idx`,
			rename,
		} {
			if _, err := transaction.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("rename content category tags: %w", err)
			}
		}
	}
	if err := database.addColumnIfMissing(ctx, transaction, "catalog_entities", "content_category_tags",
		"INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := transaction.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS catalog_entities_content_category_tags_idx
		ON catalog_entities (library_id, kind, content_category_tags) WHERE content_category_tags <> 0`); err != nil {
		return fmt.Errorf("index content category tags: %w", err)
	}
	if err := database.installContentCategoryV2Tx(ctx, transaction); err != nil {
		return err
	}
	if err := database.recomputeContentCategoryTagsTx(ctx, transaction); err != nil {
		return err
	}
	return database.enqueueContentCategoryBackfillTx(ctx, transaction)
}

// repairDirectPlayFirstSchema adds the direct-play columns and index when missing,
// so 20261113080000 and its converging follow-up leave one schema.
func repairDirectPlayFirstSchema(ctx context.Context, database *Database, transaction *sql.Tx) error {
	for _, column := range []struct{ table, name, definition string }{
		{"media_inspections", "video_profile", "VARCHAR(80) NOT NULL DEFAULT ''"},
		{"media_inspections", "video_level", "VARCHAR(40) NOT NULL DEFAULT ''"},
		{"media_inspections", "dv_profile", "INTEGER NOT NULL DEFAULT -1"},
		{"media_inspections", "dv_level", "INTEGER NOT NULL DEFAULT -1"},
		{"media_inspections", "dv_compatibility", "INTEGER NOT NULL DEFAULT -1"},
		{"media_inspections", "chroma_subsampling", "VARCHAR(8) NOT NULL DEFAULT ''"},
		{"media_inspections", "color_primaries", "VARCHAR(24) NOT NULL DEFAULT ''"},
		{"media_inspections", "color_transfer", "VARCHAR(24) NOT NULL DEFAULT ''"},
		{"media_inspections", "color_matrix", "VARCHAR(24) NOT NULL DEFAULT ''"},
		{"media_inspections", "color_range", "VARCHAR(24) NOT NULL DEFAULT ''"},
		{"playback_direct_play_failures", "owner_digest", "VARCHAR(64) NOT NULL DEFAULT ''"},
	} {
		if err := database.addColumnIfMissing(ctx, transaction, column.table, column.name,
			column.definition); err != nil {
			return err
		}
	}
	if _, err := transaction.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS playback_direct_play_failures_owner_idx
		ON playback_direct_play_failures (owner_digest, device_key)`); err != nil {
		return fmt.Errorf("create direct-play failure owner index: %w", err)
	}
	return nil
}

// velvetTryJSONBFunction creates velvet_try_jsonb(text): the jsonb value of
// the text, or NULL when the cast fails on the data or its size. STABLE, not
// IMMUTABLE: a deeply nested document parses or fails depending on
// max_stack_depth, so the result can differ between sessions and must never
// back an index.
const velvetTryJSONBFunction = `CREATE OR REPLACE FUNCTION velvet_try_jsonb(value text) RETURNS jsonb
LANGUAGE plpgsql STABLE PARALLEL UNSAFE AS $$
BEGIN
	RETURN value::jsonb;
EXCEPTION WHEN data_exception OR program_limit_exceeded THEN
	RETURN NULL;
END
$$`

// repairProcessingSummaryRetries adds operational_jobs.retry_scheduled, marks
// the rate-limited jobs that already ended with their retry deferred, and
// adds the index that covers the failure count by reason
// (migrationProcessingSummaryRetries). Every step replays.
func repairProcessingSummaryRetries(ctx context.Context, database *Database, transaction *sql.Tx) error {
	if err := database.addColumnIfMissing(ctx, transaction, "operational_jobs", "retry_scheduled",
		"BOOLEAN NOT NULL DEFAULT FALSE"); err != nil {
		return err
	}
	for _, step := range []struct{ what, statement string }{
		{"mark deferred rate-limited jobs", `UPDATE operational_jobs SET retry_scheduled=TRUE
			WHERE status='failed' AND error_code='rate_limited' AND retry_scheduled=FALSE
			AND error_message='The provider rate limit was reached. An automatic retry is scheduled.'`},
		{"create the recent failures index", `CREATE INDEX IF NOT EXISTS operational_jobs_recent_failures_idx
			ON operational_jobs (completed_at) INCLUDE (error_code,retry_scheduled) WHERE status='failed'`},
	} {
		if _, err := transaction.ExecContext(ctx, step.statement); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return nil
}
