package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

const metadataProviderRefreshInterval = 24 * time.Hour

const maxStudioMetadataRefreshScenes = 5000

var ErrStudioMetadataRefreshTooLarge = errors.New("studio metadata refresh is too large")

type MetadataRefreshScope string

const (
	MetadataRefreshAll                MetadataRefreshScope = "metadata"
	MetadataRefreshPerformerGalleries MetadataRefreshScope = "performer_galleries"
)

type MetadataRefreshQueueResult struct {
	Scope         MetadataRefreshScope
	ProviderCount int
}

type MetadataProviderRefreshTarget struct {
	ProviderID, LibraryID, EntityID, Purpose string
	// EntityKind is "scene", "performer", or "studio" when listed as due,
	// and empty when the entity no longer exists.
	EntityKind               string
	DueAt, ProviderUpdatedAt time.Time
	RefreshIntervalHours     int
	// Paced marks a discovery a pHash backfill enrolled; dispatch spaces
	// them per provider (see ClaimPacedDiscoveryDispatch).
	Paced bool
	// CoverRepull marks a lost agent cover's re-pull:
	// dispatched now whatever the refresh policy, its run recorded for the
	// frame-cover gate, and cleared when its run is scheduled.
	CoverRepull bool
	// SceneMatchTransferID ties scheduled work to the enrollment it came from.
	SceneMatchTransferID string
}

func (database *Database) queueMetadataRefreshBackfillTx(ctx context.Context, tx *sql.Tx,
	providerID, libraryID string, now time.Time) error {
	statement := `INSERT INTO metadata_provider_refresh_backfills
		(provider_id,library_id,after_entity_id,updated_at) VALUES (?,?,?,?)
		ON CONFLICT (provider_id) DO UPDATE SET library_id=excluded.library_id,
		after_entity_id='',updated_at=excluded.updated_at`
	if _, err := tx.ExecContext(ctx, database.bind(statement), providerID, libraryID, "", formatTime(now)); err != nil {
		return fmt.Errorf("queue metadata refresh enrollment: %w", err)
	}
	return nil
}

func (database *Database) queueGalleryRefreshBackfillTx(ctx context.Context, tx *sql.Tx,
	providerID, libraryID string, now time.Time) error {
	statement := `INSERT INTO metadata_provider_gallery_backfills
		(provider_id,library_id,after_entity_id,updated_at) VALUES (?,?,?,?)
		ON CONFLICT (provider_id) DO UPDATE SET library_id=excluded.library_id,
		after_entity_id='',updated_at=excluded.updated_at`
	if _, err := tx.ExecContext(ctx, database.bind(statement), providerID, libraryID, "", formatTime(now)); err != nil {
		return fmt.Errorf("queue performer gallery refresh enrollment: %w", err)
	}
	return nil
}

func (database *Database) ListStudioRefreshEntityIDs(ctx context.Context, libraryID, studioID string) ([]string, error) {
	return database.ListEntityRefreshEntityIDs(ctx, libraryID, studioID, CatalogEntityStudio)
}

// ListEntityRefreshEntityIDs lists what a forced refresh of a studio or a
// performer covers: the entity, then each of its scenes once.
// More scenes than one forced refresh takes is ErrStudioMetadataRefreshTooLarge.
func (database *Database) ListEntityRefreshEntityIDs(ctx context.Context, libraryID, entityID string,
	kind CatalogEntityKind) ([]string, error) {
	entityID = strings.TrimSpace(entityID)
	if libraryID == "" || entityID == "" || (kind != CatalogEntityStudio && kind != CatalogEntityPerformer) {
		return nil, ErrMetadataProviderInvalid
	}
	var found string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT kind FROM catalog_entities
		WHERE id=? AND library_id=?`), entityID, libraryID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && found != string(kind)) {
		return nil, ErrCatalogEntityNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find %s metadata refresh target: %w", kind, err)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT DISTINCT r.scene_id FROM scene_entity_relationships r
		JOIN scenes s ON s.id=r.scene_id
		WHERE r.entity_id=? AND s.library_id=?
		ORDER BY r.scene_id LIMIT ?`), entityID, libraryID, maxStudioMetadataRefreshScenes+1)
	if err != nil {
		return nil, fmt.Errorf("list %s metadata refresh scenes: %w", kind, err)
	}
	defer rows.Close()
	ids := []string{entityID}
	for rows.Next() {
		var sceneID string
		if err := rows.Scan(&sceneID); err != nil {
			return nil, fmt.Errorf("scan %s metadata refresh scene: %w", kind, err)
		}
		ids = append(ids, sceneID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s metadata refresh scenes: %w", kind, err)
	}
	if len(ids) > maxStudioMetadataRefreshScenes+1 {
		return nil, ErrStudioMetadataRefreshTooLarge
	}
	return ids, nil
}

// LibraryMetadataRefresh asks to queue a library refresh for providers the
// metadata module chose.
type LibraryMetadataRefresh struct {
	LibraryID, Actor string
	Scope            MetadataRefreshScope
	ProviderIDs      []string
}

// ValidMetadataRefreshScope reports whether scope names a library refresh.
func ValidMetadataRefreshScope(scope MetadataRefreshScope) bool {
	return scope == MetadataRefreshAll || scope == MetadataRefreshPerformerGalleries
}

// ListLiveMetadataProviders lists a library's enabled, outbound providers in
// ID order, without the page limit of ListMetadataProviders.
func (database *Database) ListLiveMetadataProviders(ctx context.Context, libraryID string) ([]MetadataProvider, error) {
	if strings.TrimSpace(libraryID) == "" {
		return nil, ErrMetadataProviderInvalid
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, library_id, provider_key, name,
		provider_version, endpoint, secret_reference, allowed_fields_json, enabled, outbound_enabled,
		include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes, created_at, updated_at,
		adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours, terms_accepted_at,
		image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json
		FROM metadata_providers WHERE library_id=? AND enabled=? AND outbound_enabled=? ORDER BY id`),
		libraryID, true, true)
	if err != nil {
		return nil, fmt.Errorf("list live metadata providers: %w", err)
	}
	defer rows.Close()
	providers := []MetadataProvider{}
	for rows.Next() {
		provider, err := database.scanMetadataProvider(rows)
		if err != nil {
			return nil, err
		}
		providers = append(providers, provider)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate live metadata providers: %w", err)
	}
	return providers, nil
}

// QueueLibraryMetadataRefresh queues the backfills of a library refresh for
// the requested providers, by their declared capabilities: a metadata
// refresh restarts the refresh backfill (RefreshBackfill) and the discovery
// backfill (SceneDiscovery), and a performer gallery refresh restarts the
// gallery backfill (GalleryBackfill). Each provider is checked again inside
// the transaction: one that has left the library's enabled, outbound
// providers, for performer galleries no longer pulls galleries, or has no
// backfill for the scope, is skipped and not counted.
func (database *Database) QueueLibraryMetadataRefresh(ctx context.Context,
	request LibraryMetadataRefresh) (MetadataRefreshQueueResult, error) {
	libraryID, scope := request.LibraryID, request.Scope
	if libraryID == "" || strings.TrimSpace(request.Actor) == "" || !ValidMetadataRefreshScope(scope) {
		return MetadataRefreshQueueResult{}, ErrMetadataProviderInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataRefreshQueueResult{}, fmt.Errorf("begin metadata refresh queue: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	type queuedProvider struct {
		tmdb         bool
		id           string
		capabilities MetadataProviderCapabilities
	}
	providers := []queuedProvider{}
	if ids := sortedUniqueStrings(request.ProviderIDs); len(ids) > 0 {
		query := `SELECT id,adapter_kind,plugin_id FROM metadata_providers
			WHERE library_id=? AND enabled=? AND outbound_enabled=?`
		arguments := []any{libraryID, true, true}
		if scope == MetadataRefreshPerformerGalleries {
			query += ` AND auto_gallery_pull=?`
			arguments = append(arguments, true)
		}
		query += ` AND id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `) ORDER BY id`
		for _, id := range ids {
			arguments = append(arguments, id)
		}
		rows, err := tx.QueryContext(ctx, database.bind(query), arguments...)
		if err != nil {
			return MetadataRefreshQueueResult{}, fmt.Errorf("list refresh providers: %w", err)
		}
		for rows.Next() {
			var provider queuedProvider
			var adapter, pluginID string
			if err := rows.Scan(&provider.id, &adapter, &pluginID); err != nil {
				_ = rows.Close()
				return MetadataRefreshQueueResult{}, fmt.Errorf("scan refresh provider: %w", err)
			}
			provider.tmdb = adapter == MetadataProviderAdapterPlugin && pluginID == MetadataTMDBPluginID
			provider.capabilities = metadataProviderCapabilities(adapter, pluginID)
			if LibraryRefreshCovers(scope, provider.capabilities) {
				providers = append(providers, provider)
			}
		}
		if err := rows.Close(); err != nil {
			return MetadataRefreshQueueResult{}, fmt.Errorf("close refresh providers: %w", err)
		}
	}
	now := time.Now().UTC()
	for _, provider := range providers {
		if scope == MetadataRefreshPerformerGalleries {
			if err := database.queueGalleryRefreshBackfillTx(ctx, tx, provider.id, libraryID, now); err != nil {
				return MetadataRefreshQueueResult{}, err
			}
			continue
		}
		// Enroll TMDB people on a requested library refresh. Reconnecting
		// credentials alone must not disclose the library's performer names.
		if provider.capabilities.RefreshBackfill || provider.tmdb {
			if err := database.queueMetadataRefreshBackfillTx(ctx, tx, provider.id, libraryID, now); err != nil {
				return MetadataRefreshQueueResult{}, err
			}
		}
		if provider.capabilities.SceneDiscovery {
			if _, err := database.queueMetadataDiscoveryBackfillTx(ctx, tx, provider.id, libraryID, now); err != nil {
				return MetadataRefreshQueueResult{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return MetadataRefreshQueueResult{}, fmt.Errorf("commit metadata refresh queue: %w", err)
	}
	return MetadataRefreshQueueResult{Scope: scope, ProviderCount: len(providers)}, nil
}

// LibraryRefreshCovers reports whether a library refresh of scope has a
// backfill to queue for a provider with capabilities: RefreshBackfill or
// SceneDiscovery for a metadata refresh, GalleryBackfill for a performer
// gallery refresh. The metadata module selects by it and storage checks it
// again when it queues.
func LibraryRefreshCovers(scope MetadataRefreshScope, capabilities MetadataProviderCapabilities) bool {
	switch scope {
	case MetadataRefreshAll:
		return capabilities.RefreshBackfill || capabilities.SceneDiscovery
	case MetadataRefreshPerformerGalleries:
		return capabilities.GalleryBackfill
	default:
		return false
	}
}

func sortedUniqueStrings(values []string) []string {
	unique := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, duplicate := seen[value]; duplicate || value == "" {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	sort.Strings(unique)
	return unique
}

func (database *Database) ListDueMetadataProviderRefreshTargets(ctx context.Context, now time.Time,
	limit int) ([]MetadataProviderRefreshTarget, error) {
	return database.listDueMetadataProviderRefreshTargets(ctx, now, limit, "")
}

// ListDueMetadataProviderRefreshTargetsFor lists due performer and studio
// targets when people is true, and every other target otherwise, so each
// worker lane is scheduled from its own targets.
func (database *Database) ListDueMetadataProviderRefreshTargetsFor(ctx context.Context, now time.Time,
	limit int, people bool) ([]MetadataProviderRefreshTarget, error) {
	filter := ` AND NOT ` + peopleTargetPredicate
	if people {
		filter = ` AND ` + peopleTargetPredicate
	}
	return database.listDueMetadataProviderRefreshTargets(ctx, now, limit, filter)
}

const peopleTargetPredicate = `EXISTS (SELECT 1 FROM catalog_entities pe WHERE pe.id=t.entity_id
	AND pe.kind IN ('performer','studio'))`

func (database *Database) listDueMetadataProviderRefreshTargets(ctx context.Context, now time.Time,
	limit int, kindFilter string) ([]MetadataProviderRefreshTarget, error) {
	if now.IsZero() || limit < 1 || limit > 100 {
		return nil, ErrMetadataProviderInvalid
	}
	if err := database.enrollSceneMetadataDiscoveryTargets(ctx, now, limit); err != nil {
		return nil, err
	}
	if err := database.enrollResolvedMetadataRefreshTargets(ctx, now, limit); err != nil {
		return nil, err
	}
	providers, err := database.metadataRefreshProviderReadiness(ctx, now)
	if err != nil {
		return nil, err
	}
	// Each provider is listed on its own and the providers take turns, so a
	// bulk reschedule that leaves thousands of targets due at one instant
	// cannot hand every slot to the provider whose id sorts first.
	perProvider := make([][]MetadataProviderRefreshTarget, len(providers))
	for index, provider := range providers {
		if !provider.due {
			continue
		}
		targets, err := database.listDueProviderRefreshTargets(ctx, now, limit, kindFilter, provider.id)
		if err != nil {
			return nil, err
		}
		perProvider[index] = targets
	}
	// The scheduler often has room for a single job, so the provider that
	// goes first moves on with every listing; otherwise the provider whose id
	// sorts first would take that one slot on every pass. Each lane keeps its
	// own turn so lanes listed alternately do not lock each other's parity.
	turn, _ := database.metadataRefreshTurns.LoadOrStore(kindFilter, new(atomic.Uint64))
	start := turn.(*atomic.Uint64).Add(1) - 1
	return interleaveDueRefreshTargets(perProvider, limit, start), nil
}

// interleaveDueRefreshTargets takes one target from each provider in turn,
// starting at provider start modulo the provider count, discovery before
// recurring, keeping each provider's own order.
func interleaveDueRefreshTargets(perProvider [][]MetadataProviderRefreshTarget, limit int,
	start uint64) []MetadataProviderRefreshTarget {
	result := make([]MetadataProviderRefreshTarget, 0, limit)
	for _, discovery := range []bool{true, false} {
		queues := make([][]MetadataProviderRefreshTarget, len(perProvider))
		for index, targets := range perProvider {
			for _, target := range targets {
				if (target.Purpose == "discovery") == discovery {
					queues[index] = append(queues[index], target)
				}
			}
		}
		for taken := true; taken && len(result) < limit; {
			taken = false
			for offset := range queues {
				index := int((start + uint64(offset)) % uint64(len(queues)))
				if len(queues[index]) == 0 || len(result) >= limit {
					continue
				}
				result = append(result, queues[index][0])
				queues[index], taken = queues[index][1:], true
			}
		}
	}
	return result
}

type metadataRefreshProvider struct {
	id  string
	due bool
}

func (database *Database) metadataRefreshProviderReadiness(ctx context.Context, now time.Time) ([]metadataRefreshProvider, error) {
	// The provider/due-time index answers this before the scheduler plans any
	// rendition or fingerprint joins. Keep idle providers in the round-robin.
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT p.id, EXISTS (
		SELECT 1 FROM metadata_provider_refresh_targets target
		WHERE target.provider_id=p.id AND target.next_refresh_at<=?
	) FROM metadata_providers p WHERE p.enabled AND p.outbound_enabled ORDER BY p.id`), formatTime(now))
	if err != nil {
		return nil, fmt.Errorf("list metadata refresh provider readiness: %w", err)
	}
	defer rows.Close()
	providers := []metadataRefreshProvider{}
	for rows.Next() {
		var provider metadataRefreshProvider
		if err := rows.Scan(&provider.id, &provider.due); err != nil {
			return nil, fmt.Errorf("scan metadata refresh provider readiness: %w", err)
		}
		providers = append(providers, provider)
	}
	return providers, rows.Err()
}

const metadataRefreshTargetPrioritySQL = `CASE WHEN purpose='discovery' OR cover_repull THEN 0 WHEN purpose='interest' THEN 1 ELSE 2 END`

func (database *Database) listDueProviderRefreshTargets(ctx context.Context, now time.Time, limit int,
	kindFilter, providerID string) ([]MetadataProviderRefreshTarget, error) {
	// Discovery is listed first and does not wait for a pHash: its first run
	// matches by oshash and provider ID, and a pHash landing later enrolls an
	// unmatched scene again. Recurring scene refreshes still wait for their
	// fingerprint outcome.
	// An on-interest provider skips recurring refreshes but still runs
	// interest refreshes and discovery searches: discovery is a one-shot
	// search an operator or the scanner asked for, not a recurring refresh.
	// A scene can be refreshed with fingerprints once any rendition has a
	// usable pHash; it need not wait for the preferred recipe. Keep the EXISTS
	// probes correlated so a short page can use indexed lookups instead of
	// hashing the entire scene and fingerprint graph before returning a row.
	usable, usableArgs := usablePHashRowFilter("f")
	args := []any{formatTime(now), true, true, providerID, MetadataRefreshPolicyOnInterest, false}
	args = append(append(args, usableArgs...), usableArgs...)
	args = append(args, SeekAssetFingerprint, preferredPHashGenerator(), AutomaticFingerprintAssetAttemptLimit,
		"software_generation_failed", "source_unavailable", "executor_resource_exhausted", "generation_timeout", limit)
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT t.provider_id,t.library_id,t.entity_id,
		t.next_refresh_at,p.refresh_interval_hours,t.purpose,t.paced,p.updated_at,t.cover_repull,t.scene_match_transfer_id,
		CASE WHEN EXISTS (SELECT 1 FROM scenes ks WHERE ks.id=t.entity_id OFFSET 0) THEN 'scene'
			ELSE COALESCE((SELECT ce.kind FROM catalog_entities ce WHERE ce.id=t.entity_id),'') END
		FROM metadata_provider_refresh_targets t JOIN metadata_providers p ON p.id=t.provider_id
		WHERE t.next_refresh_at<=? AND p.enabled=? AND p.outbound_enabled=? AND t.provider_id=? AND
		((`+tmdbPluginSQL("p")+` AND EXISTS (SELECT 1 FROM catalog_entities person WHERE person.id=t.entity_id
			AND person.library_id=p.library_id AND person.kind='performer' OFFSET 0)
			AND (t.purpose='person_search' OR EXISTS (SELECT 1 FROM catalog_entity_aliases a
				WHERE a.entity_id=t.entity_id AND a.namespace=p.provider_key||':person' AND a.retired_into='' OFFSET 0))) OR `+metadataEligibleSQL("p", "t.entity_id")+`)
		AND (p.refresh_policy<>? OR t.purpose IN ('interest','discovery','person_search') OR t.cover_repull)`+kindFilter+` AND (
			t.purpose='discovery' OR t.cover_repull OR p.include_fingerprints=? OR NOT EXISTS (
				SELECT 1 FROM scenes s WHERE s.id=t.entity_id AND s.library_id=t.library_id OFFSET 0
			) OR EXISTS (
				SELECT 1 FROM editions e JOIN presentations pr ON pr.edition_id=e.id
				JOIN renditions r ON r.presentation_id=pr.id JOIN media_fingerprints f ON f.blob_id=r.blob_id
				WHERE e.scene_id=t.entity_id AND `+usable+` OFFSET 0
			) OR NOT EXISTS (
				SELECT 1 FROM editions e JOIN presentations pr ON pr.edition_id=e.id
				JOIN renditions r ON r.presentation_id=pr.id WHERE e.scene_id=t.entity_id
				AND NOT EXISTS (SELECT 1 FROM media_fingerprints f WHERE f.blob_id=r.blob_id
					AND `+usable+`)
				AND NOT EXISTS (SELECT 1 FROM generated_assets a WHERE a.blob_id=r.blob_id
					AND a.library_id=t.library_id
					AND a.asset_type=? AND a.generator_version=? AND a.status='failed'
					AND (a.attempt_count>=? OR COALESCE(a.error_code,'') NOT IN (?,?,?,?)))
			)
		) ORDER BY `+metadataRefreshTargetPrioritySQL+`,t.next_refresh_at,t.provider_id,t.entity_id
		LIMIT ?`), args...)
	if err != nil {
		return nil, fmt.Errorf("list due metadata refresh targets: %w", err)
	}
	defer rows.Close()
	result := make([]MetadataProviderRefreshTarget, 0, limit)
	for rows.Next() {
		var target MetadataProviderRefreshTarget
		var due, providerUpdated string
		if err := rows.Scan(&target.ProviderID, &target.LibraryID, &target.EntityID, &due, &target.RefreshIntervalHours,
			&target.Purpose, &target.Paced, &providerUpdated, &target.CoverRepull, &target.SceneMatchTransferID, &target.EntityKind); err != nil {
			return nil, fmt.Errorf("scan due metadata refresh target: %w", err)
		}
		target.DueAt, err = parseTime(due)
		if err != nil {
			return nil, err
		}
		target.ProviderUpdatedAt, err = parseTime(providerUpdated)
		if err != nil {
			return nil, err
		}
		result = append(result, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due metadata refresh targets: %w", err)
	}
	return result, nil
}

// metadataDiscoveryAliasNamespaces are the scene alias namespaces that mean
// a scene is already identified by the provider keyed providerKey, so a
// discovery search skips it. A provider's own key is always one; the
// stash-box and TMDB presets also accept their Stash-imported namespaces.
func metadataDiscoveryAliasNamespaces(providerKey string) []string {
	switch providerKey {
	case "stashdb":
		return []string{"stashdb", "stash-box:stashdb.org:scene"}
	case "theporndb":
		return []string{"theporndb", "stash-box:theporndb.net:scene", "stash-box:theporndb.com:scene"}
	case "tmdb":
		return []string{"tmdb", "stash-box:themoviedb.org:scene"}
	default:
		return []string{providerKey}
	}
}

func (database *Database) enrollSceneMetadataDiscoveryTargets(ctx context.Context, now time.Time, limit int) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin metadata discovery enrollment: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var providerID, libraryID, afterID, providerKey string
	var filmOnly bool
	err = tx.QueryRowContext(ctx, database.bind(`SELECT b.provider_id,b.library_id,b.after_scene_id,p.provider_key,`+filmProviderSQL("p")+`
		FROM metadata_provider_discovery_backfills b JOIN metadata_providers p ON p.id=b.provider_id
		WHERE p.enabled=? AND p.outbound_enabled=? ORDER BY b.updated_at,b.provider_id LIMIT 1`),
		true, true).Scan(&providerID, &libraryID, &afterID, &providerKey, &filmOnly)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find metadata discovery enrollment: %w", err)
	}
	namespaces := metadataDiscoveryAliasNamespaces(providerKey)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(namespaces)), ",")
	arguments := []any{libraryID, afterID}
	for _, namespace := range namespaces {
		arguments = append(arguments, namespace)
	}
	arguments = append(arguments, limit)
	// Advance by examined IDs even if every title in this page is a non-film.
	eligible := "TRUE"
	if filmOnly {
		eligible = "(" + sceneContentTypeSQL + "='film')"
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT scene.id,`+eligible+` FROM scenes scene
		WHERE scene.library_id=? AND scene.id>? AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m
			WHERE m.source_scene_id=scene.id) AND NOT EXISTS (
			SELECT 1 FROM scene_external_aliases a WHERE a.scene_id=scene.id AND a.namespace IN (`+
		placeholders+`))
		ORDER BY scene.id LIMIT ?`), arguments...)
	if err != nil {
		return fmt.Errorf("page metadata discovery scenes: %w", err)
	}
	ids := make([]string, 0, limit)
	examined := 0
	for rows.Next() {
		var include bool
		if err := rows.Scan(&afterID, &include); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan metadata discovery scene: %w", err)
		}
		examined++
		if include {
			ids = append(ids, afterID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate metadata discovery scenes: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close metadata discovery scenes: %w", err)
	}
	for _, sceneID := range ids {
		statement := `INSERT INTO metadata_provider_refresh_targets
			(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
			VALUES (?,?,?,?,?,'discovery') ON CONFLICT (provider_id,entity_id) DO NOTHING`
		_, err := tx.ExecContext(ctx, database.bind(statement), providerID, libraryID, sceneID, formatTime(now), formatTime(now))
		if err != nil {
			return fmt.Errorf("enroll metadata discovery target: %w", err)
		}
	}
	if examined < limit {
		_, err = tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_discovery_backfills
			WHERE provider_id=?`), providerID)
	} else {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_discovery_backfills
			SET after_scene_id=?,updated_at=? WHERE provider_id=?`), afterID, formatTime(now), providerID)
	}
	if err != nil {
		return fmt.Errorf("advance metadata discovery enrollment: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit metadata discovery enrollment: %w", err)
	}
	return nil
}

func (database *Database) enrollResolvedMetadataRefreshTargets(ctx context.Context, now time.Time, limit int) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin metadata refresh enrollment: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var providerID, libraryID, afterID, providerKey, refreshPolicy, adapter, pluginID string
	isGalleryBackfill := true
	err = tx.QueryRowContext(ctx, database.bind(`SELECT b.provider_id,b.library_id,b.after_entity_id,p.provider_key,p.refresh_policy,p.adapter_kind,p.plugin_id
		FROM metadata_provider_gallery_backfills b JOIN metadata_providers p ON p.id=b.provider_id
		WHERE p.enabled=? AND p.outbound_enabled=? AND p.auto_gallery_pull=?
		ORDER BY b.updated_at,b.provider_id LIMIT 1`), true, true, true).Scan(&providerID, &libraryID, &afterID, &providerKey, &refreshPolicy, &adapter, &pluginID)
	if errors.Is(err, sql.ErrNoRows) {
		isGalleryBackfill = false
		err = tx.QueryRowContext(ctx, database.bind(`SELECT b.provider_id,b.library_id,b.after_entity_id,p.provider_key,p.refresh_policy,p.adapter_kind,p.plugin_id
		FROM metadata_provider_refresh_backfills b JOIN metadata_providers p ON p.id=b.provider_id
		WHERE p.enabled=? AND p.outbound_enabled=? ORDER BY b.updated_at,b.provider_id LIMIT 1`),
			true, true).Scan(&providerID, &libraryID, &afterID, &providerKey, &refreshPolicy, &adapter, &pluginID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find metadata refresh enrollment: %w", err)
	}
	entityKinds := []any{libraryID, CatalogEntityPerformer}
	kindClause := `e.kind=?`
	tmdbPeople := !isGalleryBackfill && adapter == MetadataProviderAdapterPlugin && pluginID == MetadataTMDBPluginID
	if !isGalleryBackfill && !tmdbPeople {
		kindClause = `e.kind IN (?,?)`
		entityKinds = append(entityKinds, CatalogEntityStudio)
	} else if metadataProviderCapabilities(adapter, pluginID).WebsiteGalleries {
		// A gallery pull follows an established identity. It must not turn an
		// unknown performer's name into an automatic website match.
		kindClause += ` AND EXISTS (SELECT 1 FROM catalog_entity_aliases a
			WHERE a.entity_id=e.id AND a.namespace=?)`
		entityKinds = append(entityKinds, providerKey)
	}
	entityKinds = append(entityKinds, afterID, limit)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT e.id FROM catalog_entities e
		WHERE e.library_id=? AND `+kindClause+` AND e.id>? ORDER BY e.id LIMIT ?`), entityKinds...)
	if err != nil {
		return fmt.Errorf("page resolved metadata performers: %w", err)
	}
	ids := make([]string, 0, limit)
	for rows.Next() {
		var entityID string
		if err := rows.Scan(&entityID); err != nil {
			return fmt.Errorf("scan resolved metadata performer: %w", err)
		}
		ids = append(ids, entityID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate resolved metadata performers: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close resolved metadata performers: %w", err)
	}
	for _, entityID := range ids {
		if err := upsertMetadataRefreshTargetTx(ctx, tx, database, providerID, libraryID, entityID, now); err != nil {
			return err
		}
		if tmdbPeople || (isGalleryBackfill && refreshPolicy == MetadataRefreshPolicyOnInterest) {
			// An explicit sweep may search an unlinked performer once, under either policy.
			purpose := "interest"
			if tmdbPeople {
				purpose = "person_search"
			}
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_refresh_targets
				SET purpose=? WHERE provider_id=? AND entity_id=?`), purpose, providerID, entityID); err != nil {
				return fmt.Errorf("queue explicit metadata refresh: %w", err)
			}
		}
	}
	backfillTable := "metadata_provider_refresh_backfills"
	if isGalleryBackfill {
		backfillTable = "metadata_provider_gallery_backfills"
	}
	if len(ids) < limit {
		_, err = tx.ExecContext(ctx, database.bind(`DELETE FROM `+backfillTable+` WHERE provider_id=?`), providerID)
	} else {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE `+backfillTable+`
			SET after_entity_id=?,updated_at=? WHERE provider_id=?`), ids[len(ids)-1], formatTime(now), providerID)
	}
	if err != nil {
		return fmt.Errorf("advance metadata refresh enrollment: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit metadata refresh enrollment: %w", err)
	}
	return nil
}

// DeferMetadataRefreshScheduling pushes back a target whose job was
// rejected. If another pass moved or replaced it, its new schedule wins.
func (database *Database) DeferMetadataRefreshScheduling(ctx context.Context,
	target MetadataProviderRefreshTarget, until time.Time) error {
	_, err := database.sql.ExecContext(ctx, database.bind(`UPDATE metadata_provider_refresh_targets
		SET next_refresh_at=?,updated_at=? WHERE provider_id=? AND entity_id=? AND next_refresh_at=?
		AND purpose=? AND cover_repull=? AND paced=? AND scene_match_transfer_id=?`),
		formatTime(until), formatTime(time.Now().UTC()), target.ProviderID, target.EntityID, formatTime(target.DueAt),
		target.Purpose, target.CoverRepull, target.Paced, target.SceneMatchTransferID)
	return err
}

func (database *Database) MarkMetadataProviderRefreshScheduled(ctx context.Context,
	target MetadataProviderRefreshTarget, scheduledAt time.Time) error {
	if target.ProviderID == "" || target.EntityID == "" || target.DueAt.IsZero() || scheduledAt.IsZero() {
		return ErrMetadataProviderInvalid
	}
	if target.Purpose == "discovery" || target.Purpose == "person_search" {
		// A cast import can supply a link after creating the performer. Only
		// linked IDs should continue on the ordinary refresh schedule.
		remove := `DELETE FROM metadata_provider_refresh_targets t
			WHERE provider_id=? AND entity_id=? AND next_refresh_at=? AND purpose=? AND scene_match_transfer_id=?`
		if target.Purpose == "person_search" {
			remove += ` AND NOT EXISTS (SELECT 1 FROM metadata_providers p JOIN catalog_entity_aliases a
				ON a.namespace=p.provider_key||':person' WHERE p.id=t.provider_id AND a.entity_id=t.entity_id AND a.retired_into='')`
		}
		result, err := database.sql.ExecContext(ctx, database.bind(remove),
			target.ProviderID, target.EntityID, formatTime(target.DueAt), target.Purpose, target.SceneMatchTransferID)
		if err != nil {
			return fmt.Errorf("complete one-shot metadata target: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect one-shot metadata completion: %w", err)
		}
		if changed == 1 {
			return nil
		}
		if target.Purpose == "discovery" {
			return ErrJobConflict
		}
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE metadata_provider_refresh_targets
		SET next_refresh_at=?,updated_at=?,purpose=CASE WHEN purpose IN ('interest','person_search') THEN 'recurring' ELSE purpose END,
		cover_repull=FALSE
		WHERE provider_id=? AND entity_id=? AND next_refresh_at=? AND scene_match_transfer_id=?
		AND (purpose='person_search')=?`),
		formatTime(scheduledAt.Add(time.Duration(target.RefreshIntervalHours)*time.Hour)), formatTime(scheduledAt), target.ProviderID,
		target.EntityID, formatTime(target.DueAt), target.SceneMatchTransferID, target.Purpose == "person_search")
	if err != nil {
		return fmt.Errorf("advance metadata refresh target: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("inspect metadata refresh advance: %w", err)
	}
	if changed != 1 {
		return ErrJobConflict
	}
	return nil
}

// Newly cataloged performers follow the configured refresh policy. Resolve
// the current aliases when the job runs, after any cast links have committed.
func (database *Database) enrollNewTMDBPerformerTx(ctx context.Context, tx *sql.Tx, libraryID, entityID string, now time.Time) error {
	_, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		SELECT p.id,p.library_id,?,?,?,'person_search' FROM metadata_providers p
		WHERE p.library_id=? AND p.enabled=? AND p.outbound_enabled=? AND p.refresh_policy=?
		AND `+tmdbPluginSQL("p")+` ON CONFLICT (provider_id,entity_id) DO NOTHING`),
		entityID, formatTime(now), formatTime(now), libraryID, true, true, MetadataRefreshPolicyFull)
	if err != nil {
		return fmt.Errorf("enroll TMDB performer: %w", err)
	}
	return nil
}

// A film can identify an existing performer after their one-shot search.
// Promote any pending search in the alias transaction so a stale scheduler
// completion cannot delete the linked refresh. Preserve existing deadlines.
func (database *Database) enrollLinkedTMDBPerformerTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider, entityID string, now time.Time) error {
	if !provider.Enabled || !provider.OutboundEnabled || provider.RefreshPolicy != MetadataRefreshPolicyFull {
		return nil
	}
	_, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose) VALUES (?,?,?,?,?,'recurring')
		ON CONFLICT (provider_id,entity_id) DO UPDATE SET purpose='recurring',updated_at=excluded.updated_at
		WHERE metadata_provider_refresh_targets.purpose='person_search'`),
		provider.ID, provider.LibraryID, entityID, formatTime(now), formatTime(now))
	if err != nil {
		return fmt.Errorf("enroll linked TMDB performer: %w", err)
	}
	return nil
}

// Enroll identities created after the initial backfill. Alias ownership establishes the
// provider identity; no name-only match is promoted here. Existing deadlines are untouched.
// This shares the claim transaction so a process restart cannot lose follow-through intent.
func (database *Database) enrollMatchedSceneEntitiesTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider, sceneID string, now time.Time) error {
	statement := `INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		SELECT ?,?,e.id,?,?,'recurring' FROM scene_entity_relationships r JOIN catalog_entities e ON e.id=r.entity_id
		WHERE r.scene_id=? AND e.library_id=? AND e.kind IN ('performer','studio')
		AND EXISTS (SELECT 1 FROM catalog_entity_aliases a WHERE a.entity_id=e.id AND a.library_id=e.library_id AND a.namespace=?)`
	statement += ` ON CONFLICT (provider_id,entity_id) DO NOTHING`
	_, err := tx.ExecContext(ctx, database.bind(statement), provider.ID, provider.LibraryID, formatTime(now), formatTime(now), sceneID, provider.LibraryID, provider.Key)
	if err != nil {
		return fmt.Errorf("enroll matched scene identities: %w", err)
	}
	return nil
}

// enrollTimestampTradeSceneTx queues a pull-only marker refresh, for each
// LinkedSceneEnrolment provider, once a scene has a stash-box id. Existing
// deadlines stay put.
func (database *Database) enrollTimestampTradeSceneTx(ctx context.Context, tx *sql.Tx, libraryID, sceneID string, now time.Time) error {
	linked, linkedArguments := metadataCapabilitySQL("p", func(capabilities MetadataProviderCapabilities) bool {
		return capabilities.LinkedSceneEnrolment
	})
	statement := `INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		SELECT p.id,p.library_id,?,?,?,'recurring' FROM metadata_providers p
		WHERE p.library_id=? AND ` + linked + ` AND p.enabled=? AND p.outbound_enabled=?
		AND EXISTS (SELECT 1 FROM scene_external_aliases a WHERE a.scene_id=? AND a.namespace IN ('stashdb','theporndb','fansdb'))`
	statement += ` ON CONFLICT (provider_id,entity_id) DO NOTHING`
	arguments := append([]any{sceneID, formatTime(now), formatTime(now), libraryID}, linkedArguments...)
	_, err := tx.ExecContext(ctx, database.bind(statement), append(arguments, true, true, sceneID)...)
	if err != nil {
		return fmt.Errorf("enroll timestamp trade scene: %w", err)
	}
	return nil
}

// enrollTimestampTradeLibraryTx queues a marker pull for every scene in the
// library that already has a stash-box id, so connecting timestamp.trade
// covers scenes matched before it. Existing deadlines stay put.
func (database *Database) enrollTimestampTradeLibraryTx(ctx context.Context, tx *sql.Tx, providerID, libraryID string, now time.Time) error {
	statement := `INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		SELECT ?,?,s.id,?,?,'recurring' FROM scenes s WHERE s.library_id=?
		AND EXISTS (SELECT 1 FROM scene_external_aliases a WHERE a.scene_id=s.id AND a.namespace IN ('stashdb','theporndb','fansdb'))
		ON CONFLICT (provider_id,entity_id) DO NOTHING`
	if _, err := tx.ExecContext(ctx, database.bind(statement), providerID, libraryID, formatTime(now), formatTime(now), libraryID); err != nil {
		return fmt.Errorf("enroll timestamp trade library: %w", err)
	}
	return nil
}

func upsertMetadataRefreshTargetTx(ctx context.Context, tx *sql.Tx, database *Database,
	providerID, libraryID, entityID string, dueAt time.Time) error {
	// A queued interest refresh (a gallery walk continuing) survives the
	// gallery import that resets the interval.
	statement := `INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose) VALUES (?,?,?,?,?,'recurring')
		ON CONFLICT (provider_id,entity_id) DO UPDATE SET library_id=excluded.library_id,
		next_refresh_at=CASE WHEN metadata_provider_refresh_targets.purpose='interest' THEN metadata_provider_refresh_targets.next_refresh_at ELSE excluded.next_refresh_at END,
		updated_at=excluded.updated_at,
		purpose=CASE WHEN metadata_provider_refresh_targets.purpose='interest' THEN 'interest' ELSE 'recurring' END`
	_, err := tx.ExecContext(ctx, database.bind(statement), providerID, libraryID, entityID, formatTime(dueAt), formatTime(dueAt))
	if err != nil {
		return fmt.Errorf("upsert metadata refresh target: %w", err)
	}
	return nil
}

// Restore one-shot discovery after a transient provider throttle. The retry target
// is per entity and durable; the Provider Hold it follows is per provider.
func (database *Database) DeferMetadataProviderRefresh(ctx context.Context, target MetadataProviderRefreshTarget) error {
	return database.deferMetadataProviderRefreshWith(ctx, database.sql, target)
}

func (database *Database) deferMetadataProviderRefreshWith(ctx context.Context, writer sqlWriter,
	target MetadataProviderRefreshTarget) error {
	if target.ProviderID == "" || target.LibraryID == "" || target.EntityID == "" || target.DueAt.IsZero() || (target.Purpose != "discovery" && target.Purpose != "recurring" && target.Purpose != "person_search") {
		return ErrMetadataProviderInvalid
	}
	purpose := target.Purpose
	if purpose == "recurring" {
		// An on-interest provider lists only interest targets, so its
		// throttled refresh is retried as interest or it would never run.
		var policy string
		err := writer.QueryRowContext(ctx, database.bind(`SELECT refresh_policy FROM metadata_providers WHERE id=?`),
			target.ProviderID).Scan(&policy)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read metadata provider refresh policy: %w", err)
		}
		if policy == MetadataRefreshPolicyOnInterest {
			purpose = "interest"
		}
	}
	if target.SceneMatchTransferID != "" {
		result, err := writer.ExecContext(ctx, database.bind(`UPDATE metadata_provider_refresh_targets
			SET next_refresh_at=?,updated_at=?,purpose=CASE WHEN ?='interest' THEN 'interest' ELSE purpose END
			WHERE provider_id=? AND entity_id=? AND scene_match_transfer_id=?`),
			formatTime(target.DueAt), formatTime(time.Now().UTC()), purpose, target.ProviderID, target.EntityID, target.SceneMatchTransferID)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err == nil && changed == 0 {
			return ErrJobConflict
		}
		return err
	}
	statement := `INSERT INTO metadata_provider_refresh_targets (provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		VALUES (?,?,?,?,?,?) ON CONFLICT (provider_id,entity_id) DO UPDATE SET next_refresh_at=excluded.next_refresh_at,updated_at=excluded.updated_at,
		purpose=CASE WHEN excluded.purpose IN ('interest','person_search') THEN excluded.purpose ELSE metadata_provider_refresh_targets.purpose END`
	_, err := writer.ExecContext(ctx, database.bind(statement), target.ProviderID, target.LibraryID, target.EntityID, formatTime(target.DueAt), formatTime(time.Now().UTC()), purpose)
	return err
}

func deleteMetadataRefreshTargetTx(ctx context.Context, tx *sql.Tx, database *Database,
	providerID, entityID string) error {
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_refresh_targets
		WHERE provider_id=? AND entity_id=?`), providerID, entityID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("delete metadata refresh target: %w", err)
	}
	return nil
}
