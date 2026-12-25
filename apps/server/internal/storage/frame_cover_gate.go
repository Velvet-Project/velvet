package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A frame-grab scene cover is a last resort: the
// background presentation walk makes one only once the scene has been
// through metadata matching and no metadata agent supplied a cover. The
// precedence is a chosen cover, then an agent's, then a frame grab;
// BindArtwork keeps it, and an agent cover still replaces an automatic frame
// cover when it arrives. A person's explicit cover request never waits.
//
// coverAwaitedSQL is true while an agent cover may still come for the scene
// of the presentation target row (scenes, renditions in scope):
//
//   - an agent cover is on its way: a provider cover candidate whose asset is
//     pending or running (a local-NFO poster too), or a provider image pull
//     queued for the scene;
//   - or a provider that can supply a scene cover has not tried the scene. Such
//     a provider is enabled, outbound, matches scenes (SceneDiscovery) and
//     imports images (GalleryImport) with automatic pulls on; one that can
//     never supply a cover (TMDB, or a stash-box without automatic pulls) is
//     not waited for. It has not tried while its discovery target for the
//     scene exists, while its discovery backfill has not passed the scene,
//     while any discovery run it dispatched is queued or running
//     (scene_metadata_discovery_runs, one row per job), or, when it matches
//     fingerprints, while a first pHash is still coming for any of the
//     scene's renditions (scenePHashComingSQL; it enrolls one more discovery).
//
// Nothing here waits forever: a provider disabled, made inbound-only or
// removed stops counting at once (its targets, backfill and runs go too); a
// run that fails for good ends its job; and a provider that never enrolled
// the scene (enabled after it was scanned) is not waited for. Every lookup is
// by a primary key or index: the library's few providers, then (provider,
// scene) or (library, scene) keys.
func coverAwaitedSQL() (string, []any) {
	capable, capableArguments := metadataCapabilitySQL("cover_provider", func(capabilities MetadataProviderCapabilities) bool {
		return capabilities.SceneDiscovery && capabilities.GalleryImport
	})
	phashComing, phashArguments := scenePHashComingSQL()
	query := `(EXISTS (SELECT 1 FROM catalog_artwork_candidates candidate
			WHERE candidate.library_id=scenes.library_id AND candidate.target_kind='scene'
			AND candidate.target_id=scenes.id AND candidate.role='cover'
			AND candidate.recipe_version='provider-scene-cover-v1' AND (SELECT candidate_asset.status FROM generated_assets candidate_asset
				WHERE candidate_asset.id=candidate.asset_id) IN ('pending','running') OFFSET 0)
		OR EXISTS (SELECT 1 FROM metadata_providers pull_provider
			JOIN provider_image_pulls pull ON pull.provider_id=pull_provider.id AND pull.entity_id=scenes.id
			WHERE pull_provider.library_id=scenes.library_id AND pull.entity_kind='scene')
		OR EXISTS (SELECT 1 FROM metadata_providers cover_provider
			WHERE cover_provider.library_id=scenes.library_id AND cover_provider.enabled=TRUE
			AND cover_provider.outbound_enabled=TRUE AND cover_provider.auto_gallery_pull=TRUE AND ` + capable + `
			AND (EXISTS (SELECT 1 FROM metadata_provider_refresh_targets discovery
					WHERE discovery.provider_id=cover_provider.id AND discovery.entity_id=scenes.id
					AND (discovery.purpose='discovery' OR discovery.cover_repull=TRUE))
				OR EXISTS (SELECT 1 FROM metadata_provider_discovery_backfills backfill
					WHERE backfill.provider_id=cover_provider.id AND backfill.after_scene_id<scenes.id)
				OR EXISTS (SELECT 1 FROM scene_metadata_discovery_runs run
					JOIN operational_jobs run_job ON run_job.id=run.job_id
					WHERE run.provider_id=cover_provider.id AND run.scene_id=scenes.id
					AND run_job.status IN ('queued','running','cancelling'))
				OR (cover_provider.include_fingerprints=TRUE AND NOT EXISTS (SELECT 1 FROM scene_external_aliases
					phash_alias WHERE phash_alias.scene_id=scenes.id AND ` + aliasNamespacesSQL("phash_alias.namespace",
		"cover_provider.provider_key") + `) AND ` + phashComing + `))))`
	arguments := append(append([]any{}, capableArguments...), phashArguments...)
	return query, arguments
}

// RecordSceneMetadataDiscoveryRun records that jobID is providerID's
// discovery run of sceneID, so the scene's frame-grab cover waits
// for it once its discovery target is gone. Each run is its own row, so the
// scene waits for every run still active.
func (database *Database) RecordSceneMetadataDiscoveryRun(ctx context.Context, providerID, sceneID,
	jobID string) error {
	if strings.TrimSpace(providerID) == "" || strings.TrimSpace(sceneID) == "" || strings.TrimSpace(jobID) == "" {
		return ErrMetadataProviderInvalid
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scene_metadata_discovery_runs
		(job_id, provider_id, scene_id, dispatched_at) SELECT ?, ?, scenes.id, ? FROM scenes WHERE scenes.id=?
		ON CONFLICT (job_id) DO NOTHING`), jobID, providerID, formatTime(time.Now().UTC()), sceneID); err != nil {
		return fmt.Errorf("record scene metadata discovery run: %w", err)
	}
	return nil
}

// DeferMetadataDiscoveryTarget moves a discovery target's due time to until,
// as a provider whose plugin is not ready keeps it: the search
// is still owed, so the scene's frame-grab cover keeps waiting for it.
func (database *Database) DeferMetadataDiscoveryTarget(ctx context.Context, target MetadataProviderRefreshTarget,
	until time.Time) error {
	if target.ProviderID == "" || target.EntityID == "" || target.DueAt.IsZero() || until.IsZero() {
		return ErrMetadataProviderInvalid
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE metadata_provider_refresh_targets
		SET next_refresh_at=?, updated_at=? WHERE provider_id=? AND entity_id=? AND next_refresh_at=?
		AND (purpose='discovery' OR cover_repull=TRUE)`), formatTime(until), formatTime(time.Now().UTC()), target.ProviderID,
		target.EntityID, formatTime(target.DueAt))
	if err != nil {
		return fmt.Errorf("defer metadata discovery target: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		if err != nil {
			return fmt.Errorf("inspect metadata discovery deferral: %w", err)
		}
		return ErrJobConflict
	}
	return nil
}

// scenePHashComingSQL is true while a first pHash is still coming for any
// rendition of the scene (scenes in scope 1, findings 5
// and 7): the rendition is one the pHash walk fingerprints (a video of a
// fingerprintable length with an available copy), its blob has no usable
// pHash (usablePHashFilter, the one discovery and refresh match with, an
// older recipe's too), and its fingerprint has not failed for
// good. A scene the provider already matched waits for none: its first pHash
// enrolls no search (enrollFingerprintMetadataRefreshTargetsTx).
// No fingerprint asset yet counts as coming, as on the backlog, since the
// walk will request it; pending, running and repairable failures count too.
// The policy is fingerprint recovery's own (FingerprintFailureRepairable):
// recovery repairs every other failure with a backoff
// and no attempt cap, so only a failure it never repairs ends the wait, as
// does a rendition that cannot be fingerprinted at all (no available copy,
// no video, or past the fingerprintable length).
func scenePHashComingSQL() (string, []any) {
	fingerprintable, fingerprintableArguments := fingerprintableRenditionFilter("")
	usable, usableArguments := usablePHashFilter("renditions.blob_id")
	missing, missingArguments := `NOT `+usable, usableArguments
	query := `EXISTS (SELECT 1 FROM editions phash_edition
		JOIN presentations phash_presentation ON phash_presentation.edition_id=phash_edition.id
		JOIN renditions ON renditions.presentation_id=phash_presentation.id
		WHERE phash_edition.scene_id=scenes.id AND ` + fingerprintable + ` AND ` + missing + `
		AND NOT EXISTS (SELECT 1 FROM generated_assets phash_asset
			WHERE phash_asset.blob_id=renditions.blob_id AND phash_asset.asset_type=?
			AND phash_asset.generator_version=? AND phash_asset.status='failed'
			AND COALESCE(phash_asset.error_code,'') IN (` + sqlPlaceholders(len(unrepairableFingerprintCodes)) + `)))`
	arguments := append(append([]any{}, fingerprintableArguments...), missingArguments...)
	return query, append(append(arguments, SeekAssetFingerprint, preferredPHashGenerator()), unrepairableFingerprintCodes...)
}

// sceneFrameCoverRecipe is the automatic frame-grab scene cover's recipe.
const sceneFrameCoverRecipe = "scene-cover-v1"

// HoldAwaitedSceneCover cancels jobID before it runs when it is a background
// job making a scene's automatic frame-grab cover while an agent cover may
// still come: queued before the gate, or by a
// path outside it. Its asset is left stale, so the walk asks for it again
// once the gate releases. It reports whether it held the job.
func (database *Database) HoldAwaitedSceneCover(ctx context.Context, jobID string) (bool, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin frame cover hold: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	held, err := database.holdAwaitedSceneCoverTx(ctx, tx, jobID)
	if err != nil || !held {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit frame cover hold: %w", err)
	}
	return true, nil
}

// ErrSceneCoverAwaited is a claim of an automatic frame-cover job the gate
// held (ClaimJob): the job was canceled.
var ErrSceneCoverAwaited = errors.New("scene cover awaits an agent's")

// holdAwaitedSceneCoverTx is HoldAwaitedSceneCover in tx.
// ErrClaimDeferred is a claim of a frame-cover job whose gate could not be
// read, or a claim whose write timed out (round 4): the
// job was left queued, to be tried again once its backoff passes
// (ClaimDeferredError).
var ErrClaimDeferred = errors.New("the job's claim waits for the frame-cover gate")

// sceneCoverGateFault, when set by a test, fails the gate's query.
var sceneCoverGateFault error

// sceneCoverGateTimeout bounds the frame-cover gate's statements in a claim.
const sceneCoverGateTimeout = 5 * time.Second

func (database *Database) holdAwaitedSceneCoverTx(ctx context.Context, tx *sql.Tx, jobID string) (bool, error) {
	// Only a frame, a scene-cover-v1 thumbnail, depends on the gate: any other
	// job is never held and never waits on the gate's query.
	var frame bool
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM generated_assets asset
		WHERE asset.job_id=? AND asset.asset_type='thumbnail' AND (asset.parameters_json LIKE ?
			OR EXISTS (SELECT 1 FROM catalog_artwork_bindings binding WHERE binding.asset_id=asset.id
				AND binding.recipe_version=?)))`), jobID, `%"recipeVersion":"`+sceneFrameCoverRecipe+`"%`,
		sceneFrameCoverRecipe).Scan(&frame); err != nil {
		return false, fmt.Errorf("classify frame cover job: %w", err)
	}
	if !frame {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d",
		sceneCoverGateTimeout.Milliseconds())); err != nil {
		return false, fmt.Errorf("bound the frame cover gate: %w", err)
	}
	if sceneCoverGateFault != nil {
		return false, sceneCoverGateFault
	}
	// The frame is the scene's automatic cover by its binding, or, before
	// the walk bound it, by its recipe and its blob's scenes.
	awaited, awaitedArguments := claimCoverAwaitedSQL()
	var assetID, request string
	arguments := append([]any{jobID, JobQueued, GeneratedAssetPending, sceneFrameCoverRecipe}, awaitedArguments...)
	arguments = append(append(arguments, `%"recipeVersion":"`+sceneFrameCoverRecipe+`"%`), awaitedArguments...)
	err := tx.QueryRowContext(ctx, database.bind(`SELECT asset.id, job.request_json FROM operational_jobs job
		JOIN generated_assets asset ON asset.job_id=job.id AND asset.asset_type='thumbnail'
		WHERE job.id=? AND job.status=? AND asset.status=? AND (
			EXISTS (SELECT 1 FROM catalog_artwork_bindings binding
				JOIN scenes ON scenes.id=binding.target_id AND scenes.library_id=binding.library_id
				WHERE binding.asset_id=asset.id AND binding.target_kind='scene' AND binding.role='cover'
				AND binding.selected_by='automatic' AND binding.recipe_version=? AND `+awaited+`)
			OR (NOT EXISTS (SELECT 1 FROM catalog_artwork_bindings any_binding WHERE any_binding.asset_id=asset.id)
				AND asset.parameters_json LIKE ?
				AND EXISTS (SELECT 1 FROM renditions
					JOIN presentations ON presentations.id=renditions.presentation_id
					JOIN editions ON editions.id=presentations.edition_id
					JOIN scenes ON scenes.id=editions.scene_id
					WHERE renditions.blob_id=asset.blob_id AND scenes.library_id=asset.library_id AND `+awaited+`)))`),
		arguments...).Scan(&assetID, &request)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		// The bound is the gate's alone: the claim's
		// write, its start event and the commit after it run unbounded, so a
		// slow or blocked writer delays the claim and never fails the job.
		if _, resetErr := tx.ExecContext(ctx, `SET LOCAL statement_timeout TO DEFAULT`); resetErr != nil {
			return false, fmt.Errorf("end the frame cover gate's bound: %w", resetErr)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check frame cover hold: %w", err)
	}
	if JobRequestInteractive(request) {
		return false, nil
	}
	cancelled, err := database.cancelQueuedAssetJobsTx(ctx, tx, []queuedAssetJob{{assetID: assetID, jobID: jobID}},
		"Waiting for a metadata agent's cover.", json.RawMessage(`{"reason":"agent_cover_awaited"}`),
		time.Now().UTC())
	return cancelled > 0, err
}

// LostSceneCover says how a scene cover whose file is lost is recovered:
// from where it came, never as a new frame
// grab on a view.
type LostSceneCover struct {
	// Kind is "chosen" for a frame a person picked, which is extracted again
	// as they chose it; "nfo" for a local NFO's poster, read again from the
	// NFO's source file; "automatic" for the automatic frame grab, which goes
	// back through the cover precedence (agents first, a frame only through
	// the gate); "agent" for a metadata agent's cover, re-pulled from that
	// agent; "frame" for a video's thumbnail that is no scene's cover now,
	// never extracted again by a view; or "" for anything else (an image's
	// thumbnail, say), repaired as before.
	Kind string
	// BlobIDs are the scene's rendition blobs, for the walk to look at again
	// (automatic).
	BlobIDs []string
}

// RecoverLostSceneCover starts the recovery of assetID, a scene cover whose
// file is lost. An automatic frame grab is left stale, so the walk asks for
// a cover again through the precedence and the gate. An agent's cover is
// failed and its agent asked again: a discovery target for that provider and
// the scene, due now, which also holds the frame fallback until the re-pull
// ends. A person's pick, or an asset that is no scene cover, is left to the
// caller to extract again.
func (database *Database) RecoverLostSceneCover(ctx context.Context, libraryID, assetID string) (LostSceneCover, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return LostSceneCover{}, fmt.Errorf("begin lost cover recovery: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var sceneID, version, selectedBy string
	err = tx.QueryRowContext(ctx, database.bind(`SELECT target_id, recipe_version, selected_by
		FROM catalog_artwork_bindings WHERE library_id=? AND asset_id=? AND target_kind='scene' AND role='cover'`),
		libraryID, assetID).Scan(&sceneID, &version, &selectedBy)
	if errors.Is(err, sql.ErrNoRows) {
		// No scene's cover now (reset or replaced, say). A thumbnail of a
		// video is still a frame: a view never extracts it again,
		// it is left stale. A thumbnail of an image is not a frame.
		var frame bool
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM generated_assets ga
			JOIN renditions ON renditions.blob_id=ga.blob_id WHERE ga.library_id=? AND ga.id=?
			AND ga.asset_type='thumbnail')`), libraryID, assetID).Scan(&frame); err != nil {
			return LostSceneCover{}, fmt.Errorf("read lost thumbnail provenance: %w", err)
		}
		if !frame {
			return LostSceneCover{}, nil
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?, stale_at=?,
			updated_at=? WHERE id=? AND status=?`), GeneratedAssetStale, formatTime(time.Now().UTC()),
			formatTime(time.Now().UTC()), assetID, GeneratedAssetReady); err != nil {
			return LostSceneCover{}, fmt.Errorf("leave lost frame stale: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return LostSceneCover{}, fmt.Errorf("commit lost frame: %w", err)
		}
		return LostSceneCover{Kind: "frame"}, nil
	}
	if err != nil {
		return LostSceneCover{}, fmt.Errorf("read lost cover binding: %w", err)
	}
	recipe := ArtworkRecipe{LibraryID: libraryID, TargetKind: ArtworkTargetScene, TargetID: sceneID,
		Role: string(ArtworkRoleCover), Version: version}
	now := formatTime(time.Now().UTC())
	var lost LostSceneCover
	switch {
	case isProtectedArtworkSelection(recipe, selectedBy):
		return LostSceneCover{Kind: "chosen"}, nil
	case isProviderArtworkRecipe(recipe):
		// A local NFO's poster is re-read from the NFO's source file, its
		// asset and binding kept, never failed in between, so no frame takes
		// its place. Only once that source is gone does
		// the cover fail and drop back through the precedence.
		var nfo, usable int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_artwork_candidates
			WHERE library_id=? AND asset_id=? AND target_kind='scene' AND role='cover'
			AND priority_key LIKE 'local-nfo/%'`), libraryID, assetID).Scan(&nfo); err != nil {
			return LostSceneCover{}, fmt.Errorf("read lost cover provenance: %w", err)
		}
		isNFO := nfo > 0 || selectedBy == "provider:local-nfo"
		if isNFO {
			if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM generated_assets ga
				WHERE ga.id=? AND `+enabledUsableCopySQL), assetID).Scan(&usable); err != nil {
				return LostSceneCover{}, fmt.Errorf("check the NFO poster: %w", err)
			}
			if usable > 0 {
				return LostSceneCover{Kind: "nfo"}, nil
			}
		}
		lost.Kind = "agent"
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?, error_code=?,
			error_message=?, updated_at=? WHERE id=? AND status=?`), GeneratedAssetFailed, "content_missing",
			"The agent's cover file was lost.", now, assetID, GeneratedAssetReady); err != nil {
			return LostSceneCover{}, fmt.Errorf("fail lost agent cover: %w", err)
		}
		if isNFO {
			break
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
			(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose,cover_repull)
			SELECT DISTINCT provider.id, ?, ?, ?, ?, 'discovery', TRUE FROM catalog_artwork_candidates candidate
			JOIN metadata_providers provider ON provider.library_id=candidate.library_id
				AND provider.provider_key=split_part(candidate.priority_key,'/',1)
			WHERE candidate.library_id=? AND candidate.asset_id=? AND candidate.target_kind='scene'
			AND candidate.role='cover' AND provider.enabled=TRUE AND provider.outbound_enabled=TRUE
			ON CONFLICT (provider_id,entity_id) DO UPDATE SET next_refresh_at=excluded.next_refresh_at,
				cover_repull=TRUE`),
			libraryID, sceneID, now, now, libraryID, assetID); err != nil {
			return LostSceneCover{}, fmt.Errorf("ask the agent for its lost cover: %w", err)
		}
	default:
		lost.Kind = "automatic"
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?, stale_at=?,
			updated_at=? WHERE id=? AND status=?`), GeneratedAssetStale, now, now, assetID,
			GeneratedAssetReady); err != nil {
			return LostSceneCover{}, fmt.Errorf("leave lost frame cover stale: %w", err)
		}
		rows, err := tx.QueryContext(ctx, database.bind(`SELECT DISTINCT renditions.blob_id FROM editions
			JOIN presentations ON presentations.edition_id=editions.id
			JOIN renditions ON renditions.presentation_id=presentations.id WHERE editions.scene_id=?`), sceneID)
		if err != nil {
			return LostSceneCover{}, fmt.Errorf("list lost cover scene blobs: %w", err)
		}
		for rows.Next() {
			var blobID string
			if err := rows.Scan(&blobID); err != nil {
				_ = rows.Close()
				return LostSceneCover{}, fmt.Errorf("scan lost cover scene blob: %w", err)
			}
			lost.BlobIDs = append(lost.BlobIDs, blobID)
		}
		if err := rows.Close(); err != nil {
			return LostSceneCover{}, fmt.Errorf("close lost cover scene blobs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return LostSceneCover{}, fmt.Errorf("commit lost cover recovery: %w", err)
	}
	return lost, nil
}

// SceneRenditionBlobIDs lists the blobs of sceneID's renditions, for the
// presentation walk to look at again.
func (database *Database) SceneRenditionBlobIDs(ctx context.Context, sceneID string) ([]string, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT DISTINCT renditions.blob_id FROM editions
		JOIN presentations ON presentations.edition_id=editions.id
		JOIN renditions ON renditions.presentation_id=presentations.id WHERE editions.scene_id=?`), sceneID)
	if err != nil {
		return nil, fmt.Errorf("list scene rendition blobs: %w", err)
	}
	defer rows.Close()
	var blobIDs []string
	for rows.Next() {
		var blobID string
		if err := rows.Scan(&blobID); err != nil {
			return nil, fmt.Errorf("scan scene rendition blob: %w", err)
		}
		blobIDs = append(blobIDs, blobID)
	}
	return blobIDs, rows.Err()
}

// discoveryRunQuerier is what reconcileSceneDiscoveryRuns runs on: the
// database, or a migration's transaction.
type discoveryRunQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// reconcileSceneDiscoveryRuns records a run for every scene discovery job
// queued, running or canceling without one: an older
// server's, whose scheduler cleared the target without recording it, and, in
// migration, those the old scheduler left. An older job names its purpose
// only in its actor. A request that is not a JSON document is skipped and
// counted, never fatal. It reads only active metadata jobs, by the
// (job_type, status) index.
func reconcileSceneDiscoveryRuns(ctx context.Context, database *Database, querier discoveryRunQuerier) (int64,
	int64, error) {
	rows, err := querier.QueryContext(ctx, database.bind(`SELECT id, request_json, created_at FROM operational_jobs
		WHERE job_type=? AND status IN (?,?,?) AND NOT EXISTS (SELECT 1 FROM scene_metadata_discovery_runs run
			WHERE run.job_id=operational_jobs.id)`), JobTypeMetadataProvider, JobQueued, JobRunning, JobCancelling)
	if err != nil {
		return 0, 0, fmt.Errorf("list unrecorded discovery jobs: %w", err)
	}
	type run struct{ jobID, providerID, sceneID, createdAt string }
	var runs []run
	var skipped int64
	for rows.Next() {
		var jobID, request, createdAt string
		if err := rows.Scan(&jobID, &request, &createdAt); err != nil {
			_ = rows.Close()
			return 0, 0, fmt.Errorf("scan unrecorded discovery job: %w", err)
		}
		var decoded struct {
			ProviderID string `json:"providerId"`
			EntityID   string `json:"entityId"`
			Actor      string `json:"actor"`
			Purpose    string `json:"purpose"`
		}
		if json.Unmarshal([]byte(request), &decoded) != nil {
			skipped++
			continue
		}
		if decoded.Purpose == "discovery" || (decoded.Purpose == "" && decoded.Actor == "system:stash-migration-discovery") {
			runs = append(runs, run{jobID, decoded.ProviderID, decoded.EntityID, createdAt})
		}
	}
	if err := rows.Close(); err != nil {
		return 0, 0, fmt.Errorf("close unrecorded discovery jobs: %w", err)
	}
	var recorded int64
	for _, item := range runs {
		result, err := querier.ExecContext(ctx, database.bind(`INSERT INTO scene_metadata_discovery_runs
			(job_id, provider_id, scene_id, dispatched_at) SELECT ?, providers.id, scenes.id, ?
			FROM metadata_providers providers JOIN scenes ON scenes.id=? WHERE providers.id=?
			ON CONFLICT (job_id) DO NOTHING`), item.jobID, item.createdAt, item.sceneID, item.providerID)
		if err != nil {
			return recorded, skipped, fmt.Errorf("record unrecorded discovery run: %w", err)
		}
		if changed, err := result.RowsAffected(); err == nil {
			recorded += changed
		}
	}
	return recorded, skipped, nil
}

// ReconcileSceneDiscoveryRuns records the runs of active scene discovery jobs
// that have none (reconcileSceneDiscoveryRuns), so a writer that does not
// record runs, an older server during a rolling deploy, never releases a
// frame-cover gate early. It reports how many it recorded and how many
// requests it skipped as no JSON document.
func (database *Database) ReconcileSceneDiscoveryRuns(ctx context.Context) (int64, int64, error) {
	return reconcileSceneDiscoveryRuns(ctx, database, database.sql)
}

// CountSceneCoversHeldByProvider counts the scenes of providerID's library
// whose frame-grab cover providerID holds: its discovery
// or re-pull targets, its unfinished search of existing scenes, and its active
// runs. A provider that cannot supply a cover holds none. With the provider's
// plugin not ready these wait until an administrator acts, which diagnostics
// show.
func (database *Database) CountSceneCoversHeldByProvider(ctx context.Context, providerID string) (int64, error) {
	capable, capableArguments := metadataCapabilitySQL("cover_provider", func(capabilities MetadataProviderCapabilities) bool {
		return capabilities.SceneDiscovery && capabilities.GalleryImport
	})
	var held int64
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM metadata_providers cover_provider
		JOIN scenes ON scenes.library_id=cover_provider.library_id
		WHERE cover_provider.id=? AND cover_provider.enabled=TRUE AND cover_provider.outbound_enabled=TRUE
		AND cover_provider.auto_gallery_pull=TRUE AND `+capable+`
		AND (EXISTS (SELECT 1 FROM metadata_provider_refresh_targets discovery
				WHERE discovery.provider_id=cover_provider.id AND discovery.entity_id=scenes.id
				AND (discovery.purpose='discovery' OR discovery.cover_repull=TRUE))
			OR EXISTS (SELECT 1 FROM metadata_provider_discovery_backfills backfill
				WHERE backfill.provider_id=cover_provider.id AND backfill.after_scene_id<scenes.id)
			OR EXISTS (SELECT 1 FROM scene_metadata_discovery_runs run
				JOIN operational_jobs run_job ON run_job.id=run.job_id
				WHERE run.provider_id=cover_provider.id AND run.scene_id=scenes.id
				AND run_job.status IN ('queued','running','cancelling')))`),
		append([]any{providerID}, capableArguments...)...).Scan(&held)
	if err != nil {
		return 0, fmt.Errorf("count scene covers held by provider: %w", err)
	}
	return held, nil
}

// aliasNamespacesSQL is true when namespaceColumn is one of the alias
// namespaces of the provider whose key is keyColumn, the SQL form of
// metadataDiscoveryAliasNamespaces.
func aliasNamespacesSQL(namespaceColumn, keyColumn string) string {
	clauses := []string{namespaceColumn + `=` + keyColumn}
	for _, key := range []string{"stashdb", "theporndb", "tmdb"} {
		for _, namespace := range metadataDiscoveryAliasNamespaces(key) {
			if namespace != key {
				clauses = append(clauses, `(`+keyColumn+`='`+key+`' AND `+namespaceColumn+`='`+namespace+`')`)
			}
		}
	}
	return `(` + strings.Join(clauses, ` OR `) + `)`
}

// claimCoverAwaitedSQL is coverAwaitedSQL for a claim:
// it also reads active scene discovery and re-pull jobs from the jobs table
// itself, so a job an older server queued, its target cleared and no run
// recorded yet (the walk reconciles them only on its next pass), still holds
// the frame. It reads only active metadata jobs, by the (job_type, status)
// index, and only those of the scene's providers that can supply a cover.
func claimCoverAwaitedSQL() (string, []any) {
	awaited, awaitedArguments := coverAwaitedSQL()
	capable, capableArguments := metadataCapabilitySQL("pending_provider", func(capabilities MetadataProviderCapabilities) bool {
		return capabilities.SceneDiscovery && capabilities.GalleryImport
	})
	query := `(` + awaited + ` OR EXISTS (SELECT 1 FROM operational_jobs pending_job
		JOIN metadata_providers pending_provider ON pending_provider.library_id=scenes.library_id
		WHERE pending_job.job_type='metadata_provider' AND pending_job.status IN ('queued','running','cancelling')
		AND pending_provider.enabled=TRUE AND pending_provider.outbound_enabled=TRUE
		AND pending_provider.auto_gallery_pull=TRUE AND ` + capable + `
		AND pending_job.request_json LIKE '%"providerId":"' || pending_provider.id || '"%'
		AND pending_job.request_json LIKE '%"entityId":"' || scenes.id || '"%'
		AND (pending_job.request_json LIKE '%"purpose":"discovery"%'
			OR pending_job.request_json LIKE '%"coverRepull":true%'
			OR pending_job.request_json LIKE '%"actor":"system:stash-migration-discovery"%')))`
	return query, append(append([]any{}, awaitedArguments...), capableArguments...)
}

// RestoreSceneCoverIntent writes back a scene's cover-holding intent for
// providerID when its run ended without trying the
// scene: its plugin was not ready, or a re-pull was rate-limited. With no
// target it is a discovery (a re-pull too when repull), due at dueAt; on an
// existing target (a recurring or interest one the deferral wrote back, say)
// it keeps that target's purpose, sets its re-pull intent, and is due at the
// earlier of its own time and dueAt: a dispatch pushed a
// recurring target out by its refresh interval, which a plugin retry must
// not wait for, while a 429's later retry time stays as the deferral wrote it.
// The scene stays held, and counted, until the provider tries it.
func (database *Database) RestoreSceneCoverIntent(ctx context.Context, providerID, libraryID, sceneID string,
	repull bool, dueAt time.Time) error {
	return database.restoreSceneCoverIntentWith(ctx, database.sql, providerID, libraryID, sceneID, repull, dueAt)
}

// sqlWriter is a database or a transaction to write through.
type sqlWriter interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (database *Database) restoreSceneCoverIntentWith(ctx context.Context, writer sqlWriter, providerID, libraryID,
	sceneID string, repull bool, dueAt time.Time) error {
	if providerID == "" || libraryID == "" || sceneID == "" || dueAt.IsZero() {
		return ErrMetadataProviderInvalid
	}
	now := formatTime(time.Now().UTC())
	if _, err := writer.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose,cover_repull)
		SELECT ?, ?, scenes.id, ?, ?, 'discovery', ? FROM scenes WHERE scenes.id=?
		ON CONFLICT (provider_id,entity_id) DO UPDATE SET updated_at=excluded.updated_at,
		cover_repull=metadata_provider_refresh_targets.cover_repull OR excluded.cover_repull
			OR metadata_provider_refresh_targets.purpose<>'discovery',
		next_refresh_at=CASE WHEN excluded.next_refresh_at::timestamptz
				< metadata_provider_refresh_targets.next_refresh_at::timestamptz
			THEN excluded.next_refresh_at ELSE metadata_provider_refresh_targets.next_refresh_at END`),
		providerID, libraryID, formatTime(dueAt), now,
		repull, sceneID); err != nil {
		return fmt.Errorf("restore scene cover intent: %w", err)
	}
	return nil
}

// SceneOfCoverHoldingRun is the scene jobID's recorded discovery or re-pull
// run holds, or "".
func (database *Database) SceneOfCoverHoldingRun(ctx context.Context, jobID string) (string, error) {
	var sceneID string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT scene_id FROM scene_metadata_discovery_runs
		WHERE job_id=?`), jobID).Scan(&sceneID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read cover holding run: %w", err)
	}
	return sceneID, nil
}

// SceneCoverHold is the hold a cover-holding run (a scene discovery or a lost
// cover's re-pull) writes back as it ends without trying its scene:
// the run's intent, restored in the same transaction
// that ends the job, so the scene never goes unheld between the two. With
// Deferral, the provider's throttled target is written back first.
type SceneCoverHold struct {
	ProviderID, LibraryID, SceneID string
	Repull                         bool
	DueAt                          time.Time
	Deferral                       *MetadataProviderRefreshTarget
}

func (database *Database) writeSceneCoverHoldTx(ctx context.Context, tx *sql.Tx, hold SceneCoverHold) error {
	if hold.Deferral != nil {
		if err := database.deferMetadataProviderRefreshWith(ctx, tx, *hold.Deferral); err != nil {
			return fmt.Errorf("defer the run's refresh: %w", err)
		}
	}
	return database.restoreSceneCoverIntentWith(ctx, tx, hold.ProviderID, hold.LibraryID, hold.SceneID, hold.Repull,
		hold.DueAt)
}

// abandonedRunRequest is what recovery reads of a metadata job's request.
type abandonedRunRequest struct {
	ProviderID  string `json:"providerId"`
	EntityID    string `json:"entityId"`
	Actor       string `json:"actor"`
	Purpose     string `json:"purpose"`
	CoverRepull bool   `json:"coverRepull"`
}

// restoreAbandonedRunHoldTx restores the hold of job, a metadata job recovery
// fails because its last attempt's worker was lost,
// before its recorded run stops counting: a scene discovery or a re-pull
// (its request says so, or its run is recorded) keeps its scene held, due
// now, so the provider tries the scene again.
func (database *Database) restoreAbandonedRunHoldTx(ctx context.Context, tx *sql.Tx, job Job, now time.Time) error {
	var request abandonedRunRequest
	if json.Unmarshal(job.RequestJSON, &request) != nil || request.ProviderID == "" || request.EntityID == "" {
		return nil
	}
	discovery := request.Purpose == "discovery" || (request.Purpose == "" && request.Actor == "system:stash-migration-discovery")
	var recorded bool
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM scene_metadata_discovery_runs
		WHERE job_id=? AND scene_id=?)`), job.ID, request.EntityID).Scan(&recorded); err != nil {
		return fmt.Errorf("read the abandoned run's record: %w", err)
	}
	if !discovery && !request.CoverRepull && !recorded {
		return nil
	}
	return database.restoreSceneCoverIntentWith(ctx, tx, request.ProviderID, job.LibraryID, request.EntityID,
		request.CoverRepull || (recorded && !discovery), now)
}
