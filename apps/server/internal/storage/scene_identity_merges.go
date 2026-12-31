package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A provider scene ID identifies the scene, while editions retain each local
// file's presentation and rendition. The source scene is retained as a redirect
// so old URLs and provenance continue to resolve after its media is moved.
func (database *Database) attachSceneIdentityTx(ctx context.Context, tx *sql.Tx,
	namespace, externalID, sceneID string) (string, error) {
	return database.attachSceneIdentityWithTimeTx(ctx, tx, namespace, externalID, sceneID, time.Now().UTC(), sceneAliasDirect)
}

var ErrFilmCutReview = fmt.Errorf("possible different film cut: %w", ErrMetadataMatchOwned)

type sceneAliasMode int

const (
	sceneAliasDirect sceneAliasMode = iota
	sceneAliasTransfer
	sceneAliasTitleLookup
	sceneAliasKnownFilm
)

// A match transfer has independent video evidence to keep the same alias in
// two libraries. Other writers still require a new alias to have no owner
// anywhere, and all writers enforce one owner within the target library.
func (database *Database) attachSceneIdentityWithTimeTx(ctx context.Context, tx *sql.Tx,
	namespace, externalID, sceneID string, now time.Time, mode sceneAliasMode) (string, error) {
	namespace, externalID, sceneID = strings.TrimSpace(namespace), strings.TrimSpace(externalID), strings.TrimSpace(sceneID)
	if namespace == "" || externalID == "" || sceneID == "" {
		return "", ErrMetadataClaimInvalid
	}
	sceneID, err := database.canonicalSceneIDTx(ctx, tx, sceneID)
	if err != nil {
		return "", err
	}
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id=?`), sceneID).Scan(&libraryID); err != nil {
		return "", fmt.Errorf("find scene alias library: %w", err)
	}
	if err := database.lockSceneAliasTx(ctx, tx, namespace, externalID); err != nil {
		return "", err
	}
	var owner string
	err = tx.QueryRowContext(ctx, database.bind(`SELECT scene_id FROM scene_external_aliases
		WHERE library_id=? AND namespace=? AND external_id=?`), libraryID, namespace, externalID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		if mode != sceneAliasTransfer {
			if err := database.requireUnownedSceneAliasTx(ctx, tx, namespace, externalID); err != nil {
				return "", err
			}
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_external_aliases
			(library_id,namespace,external_id,scene_id,created_at) VALUES (?,?,?,?,?)`),
			libraryID, namespace, externalID, sceneID, formatTime(now)); err != nil {
			return "", fmt.Errorf("attach scene identity: %w", err)
		}
		return sceneID, nil
	}
	if err != nil {
		return "", fmt.Errorf("find scene identity: %w", err)
	}
	owner, err = database.canonicalSceneIDTx(ctx, tx, owner)
	if err != nil {
		return "", err
	}
	if owner == sceneID {
		return owner, nil
	}
	if mode != sceneAliasDirect && mode != sceneAliasKnownFilm {
		return "", ErrMetadataMatchOwned
	}
	if namespace != "stashdb" && namespace != "theporndb" {
		if err := database.checkFilmVersionsTx(ctx, tx, libraryID, namespace, externalID, sceneID, owner); err != nil {
			return "", err
		}
	}
	// A provider movie ID covers alternate cuts. Only an explicit review may
	// combine copies where measured runtimes disagree by over 30 seconds.
	if mode == sceneAliasKnownFilm {
		var different bool
		err := tx.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MAX(duration_ms)-MIN(duration_ms)>30000,FALSE)
 FROM editions e JOIN presentations p ON p.edition_id=e.id JOIN renditions r ON r.presentation_id=p.id
 WHERE e.scene_id IN (?,?) AND r.duration_ms>0`), sceneID, owner).Scan(&different)
		if err != nil {
			return "", fmt.Errorf("compare film runtimes: %w", err)
		}
		if different {
			return "", ErrFilmCutReview
		}
	}
	if err := database.mergeSceneIdentityTx(ctx, tx, sceneID, owner, namespace, externalID); err != nil {
		return "", err
	}
	return owner, nil
}

// A movie ID can identify several encodes. Never infer identity from a
// title, a shared collection, or the spelling of a plugin connection key.
func (database *Database) checkFilmVersionsTx(ctx context.Context, tx *sql.Tx, libraryID, namespace, externalID, source, owner string) error {
	id, err := strconv.ParseUint(externalID, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != externalID {
		return ErrMetadataMatchOwned
	}
	var eligible bool
	err = tx.QueryRowContext(ctx, database.bind(`SELECT
 EXISTS (SELECT 1 FROM metadata_providers WHERE library_id=? AND provider_key=? AND plugin_id=?)
 AND (SELECT count(*) FROM scenes scene WHERE scene.library_id=? AND scene.id IN (?,?) AND `+sceneContentTypeSQL+`='film')=2
 AND NOT EXISTS (SELECT 1 FROM scene_external_aliases a
 JOIN metadata_providers p ON p.library_id=a.library_id AND p.provider_key=a.namespace
 WHERE a.library_id=? AND a.scene_id IN (?,?) AND p.plugin_id=? AND a.external_id<>?)
 AND NOT EXISTS (SELECT 1 FROM dedupe_candidates WHERE library_id=? AND left_scene_id=? AND right_scene_id=?
 AND (review_status IN ('keep_separate','rejected') OR classification='unrelated'))
 AND NOT EXISTS (SELECT 1 FROM metadata_provider_match_candidates m
 JOIN metadata_providers p ON p.id=m.provider_id WHERE m.library_id=? AND p.plugin_id=? AND m.entity_kind='scene'
 AND m.entity_id IN (?,?) AND m.external_id=? AND m.review_status='keep_separate')`),
		libraryID, namespace, MetadataTMDBPluginID, libraryID, source, owner, libraryID, source, owner, MetadataTMDBPluginID, externalID,
		libraryID, min(source, owner), max(source, owner), libraryID, MetadataTMDBPluginID, source, owner, externalID).Scan(&eligible)
	if err != nil {
		return fmt.Errorf("check film version identities: %w", err)
	}
	if !eligible {
		return ErrMetadataMatchOwned
	}
	return nil
}

// The lock keeps the existing cross-library ownership rule atomic once
// library-scoped copies can coexist in the same table.
func (database *Database) lockSceneAliasTx(ctx context.Context, tx *sql.Tx, namespace, externalID string) error {
	if _, err := tx.ExecContext(ctx, database.bind(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`),
		"scene-alias:"+namespace+"\n"+externalID); err != nil {
		return fmt.Errorf("lock scene alias: %w", err)
	}
	return nil
}

func (database *Database) requireUnownedSceneAliasTx(ctx context.Context, tx *sql.Tx, namespace, externalID string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM scene_external_aliases
		WHERE namespace=? AND external_id=?)`), namespace, externalID).Scan(&exists); err != nil {
		return fmt.Errorf("check scene alias ownership: %w", err)
	}
	if exists {
		return ErrMetadataMatchOwned
	}
	return nil
}

func (database *Database) canonicalSceneIDTx(ctx context.Context, tx interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, sceneID string) (string, error) {
	for range 16 {
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT canonical_scene_id FROM scene_identity_merges WHERE source_scene_id=$1`, sceneID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return sceneID, nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve scene identity: %w", err)
		}
		if owner == sceneID {
			return "", ErrMetadataClaimInvalid
		}
		sceneID = owner
	}
	return "", ErrMetadataClaimInvalid
}

// CanonicalSceneIDs answers, in bulk, the scene each of sceneIDs now reads
// as: the canonical scene a merged-away scene redirects to, following chains
// as canonicalSceneID does, and the id itself otherwise (including an id that
// names no scene). Empty ids are absent. Person-scoped answers that keep a
// scene id across merges, such as saved clips, use it to answer each item
// under its current scene. A merge chain longer than canonicalSceneID follows,
// or one that loops, fails the lookup.
func (database *Database) CanonicalSceneIDs(ctx context.Context, sceneIDs []string) (map[string]string, error) {
	canonical := make(map[string]string, len(sceneIDs))
	// frontier maps each scene still being resolved to the requested ids
	// that currently resolve to it.
	frontier := map[string][]string{}
	for _, id := range sceneIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, seen := canonical[id]; seen {
			continue
		}
		canonical[id] = id
		frontier[id] = append(frontier[id], id)
	}
	for range 16 {
		if len(frontier) == 0 {
			return canonical, nil
		}
		current := make([]string, 0, len(frontier))
		for id := range frontier {
			current = append(current, id)
		}
		owners, err := database.libraryLookup(ctx, "scene identities", current,
			`SELECT source_scene_id, canonical_scene_id FROM scene_identity_merges WHERE source_scene_id=ANY($1::varchar[])`)
		if err != nil {
			return nil, err
		}
		next := map[string][]string{}
		for source, owner := range owners {
			if owner == source {
				return nil, ErrMetadataClaimInvalid
			}
			for _, requested := range frontier[source] {
				canonical[requested] = owner
				next[owner] = append(next[owner], requested)
			}
		}
		frontier = next
	}
	if len(frontier) == 0 {
		return canonical, nil
	}
	return nil, ErrMetadataClaimInvalid
}

func (database *Database) canonicalSceneID(ctx context.Context, sceneID string) (string, error) {
	return database.canonicalSceneIDTx(ctx, database.sql, sceneID)
}

func (database *Database) markSceneIdentityEditedTx(ctx context.Context, tx *sql.Tx, sceneID string) error {
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scenes SET manual_identity_revision=manual_identity_revision+1 WHERE id=?`),
		sceneID); err != nil {
		return fmt.Errorf("record scene identity change: %w", err)
	}
	return nil
}

func (database *Database) mergeSceneIdentityTx(ctx context.Context, tx *sql.Tx,
	source, canonical, namespace, externalID string) error {
	var sourceLibrary, canonicalLibrary string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id=?`), source).Scan(&sourceLibrary); err != nil {
		return fmt.Errorf("find source scene: %w", err)
	}
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id=?`), canonical).Scan(&canonicalLibrary); err != nil {
		return fmt.Errorf("find canonical scene: %w", err)
	}
	if sourceLibrary != canonicalLibrary || source == canonical {
		return ErrMetadataMatchOwned
	}
	// One shared result cannot overrule two different scene IDs from
	// the same provider. Check the canonical records under the library
	// lock for every entry point, including a reviewed match that would
	// also move editions and flatten earlier redirects.
	var conflict bool
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (
		SELECT 1 FROM scene_external_aliases a
		JOIN scene_external_aliases b ON b.library_id=a.library_id AND b.namespace=a.namespace
		WHERE a.library_id=? AND a.scene_id=? AND b.scene_id=?
		AND a.namespace IN ('stashdb','theporndb') AND a.external_id<>b.external_id
	)`), sourceLibrary, source, canonical).Scan(&conflict); err != nil {
		return fmt.Errorf("compare scene identities: %w", err)
	}
	if conflict {
		return ErrMetadataMatchOwned
	}
	if err := database.markSceneIdentityEditedTx(ctx, tx, canonical); err != nil {
		return err
	}
	// One source per link and both scenes' manual removals survive the
	// combine; the moves below then carry the rest.
	if err := database.combineSceneLinkProvenanceTx(ctx, tx, source, canonical); err != nil {
		return err
	}
	var lastPosition int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MAX(position),-1) FROM editions
		WHERE scene_id=?`), canonical).Scan(&lastPosition); err != nil {
		return fmt.Errorf("find final edition position: %w", err)
	}
	// Move the complete media subtree without changing rendition or blob IDs.
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`UPDATE editions SET scene_id=?,position=position+? WHERE scene_id=?`, []any{canonical, lastPosition + 1, source}},
		{`UPDATE scanner_renditions SET scene_id=? WHERE scene_id=?`, []any{canonical, source}},
		{`UPDATE catalog_transfer_events SET scene_id=? WHERE scene_id=?`, []any{canonical, source}},
		{`UPDATE playback_sessions SET scene_id=? WHERE scene_id=?`, []any{canonical, source}},
		{`UPDATE scene_markers SET scene_id=? WHERE scene_id=?`, []any{canonical, source}},
		{`UPDATE assisted_curation_proposals SET scene_id=? WHERE scene_id=?`, []any{canonical, source}},
		{`UPDATE scene_metadata_override_history SET scene_id=? WHERE scene_id=?`, []any{canonical, source}},
		{`UPDATE scene_external_aliases SET scene_id=? WHERE scene_id=?`, []any{canonical, source}},
		{`UPDATE extension_relationship_proposals SET target_id=? WHERE target_kind='scene' AND target_id=?`, []any{canonical, source}},
	} {
		if _, err := tx.ExecContext(ctx, database.bind(statement.query), statement.args...); err != nil {
			return fmt.Errorf("move scene identity references: %w", err)
		}
	}
	if err := database.combineSceneProviderClaimsTx(ctx, tx, source, canonical); err != nil {
		return err
	}
	// Check uniqueness before each move. PostgreSQL aborts a transaction after
	// a constraint error, so a failed UPDATE cannot be treated as a skip.
	for _, spec := range []struct {
		table, identityColumn, filter string
		keys                          []string
		deleteDuplicate               bool
	}{
		{"scene_subtitles", "scene_id", "", []string{"sha256", "language"}, true},
		{"scene_entity_relationships", "scene_id", "", []string{"entity_id"}, true},
		{"catalog_gallery_scenes", "scene_id", "", []string{"gallery_id"}, true},
		{"group_scene_memberships", "scene_id", "", []string{"group_id"}, true},
		{"scene_metadata_overrides", "scene_id", "", []string{"field_name"}, false},
		{"scene_metadata_claims", "scene_id", "", []string{"field_name", "provider", "provider_version", "evidence_digest"}, false},
		{"scene_catalog_entity_claims", "scene_id", "", []string{"entity_id", "provider", "provider_version", "evidence_digest"}, false},
		{"scene_provider_metadata_claims", "scene_id", "", []string{"provider_id", "field_name", "evidence_digest"}, false},
		{"metadata_provider_marker_items", "scene_id", "", []string{"provider_id", "external_id"}, false},
		{"catalog_artwork_bindings", "target_id", "target_kind='scene'", []string{"role"}, false},
		{"catalog_artwork_candidates", "target_id", "target_kind='scene'", []string{"role", "priority_key"}, false},
		{"catalog_relationship_evidence", "target_id", "target_kind='scene'", []string{"namespace", "external_id"}, false},
		{"metadata_provider_relationship_ownership", "target_id", "target_kind='scene'", []string{"provider_id", "entity_id"}, false},
		{"catalog_manual_relationship_authority", "target_id", "target_kind='scene'", []string{"entity_id"}, true},
		{"catalog_manual_relationship_rejections", "target_id", "target_kind='scene'", []string{"extension_id", "entity_id"}, true},
		{"metadata_provider_refresh_targets", "entity_id", "", []string{"provider_id"}, true},
		{"metadata_provider_sync_state", "entity_id", "", []string{"provider_id", "capability"}, true},
		{"metadata_provider_sync_seen", "entity_id", "", []string{"provider_id", "capability", "external_id"}, true},
	} {
		if err := database.moveSceneIdentityRowsTx(ctx, tx, spec.table, spec.identityColumn,
			spec.filter, spec.keys, spec.deleteDuplicate, source, canonical); err != nil {
			return err
		}
	}
	if err := database.moveSceneLinkReviewsTx(ctx, tx, source, canonical); err != nil {
		return err
	}
	// The combined scene carries both scenes' tags and presentations: it is
	// queued for the tag rule and re-evaluated after the combine
	// commits.
	if err := database.queueVRReevaluationTx(ctx, tx, []string{canonical}); err != nil {
		return err
	}
	// Active performer suppressions resolve their original scene through
	// these redirects. When both sides had a fold for the same credit,
	// application uses the canonical scene's row and preserves both origins.
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scene_identity_merges
		SET canonical_scene_id=? WHERE canonical_scene_id=?`), canonical, source); err != nil {
		return fmt.Errorf("retarget previously merged scene identities: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_identity_merges
		(source_scene_id,canonical_scene_id,namespace,external_id,merged_at) VALUES (?,?,?,?,?)`),
		source, canonical, namespace, externalID, formatTime(time.Now().UTC())); err != nil {
		return fmt.Errorf("record scene identity merge: %w", err)
	}
	// The source's title claims are now the canonical scene's. Publish its
	// title under the current rule while it is still untouched; the combine
	// then touches it, so neither later claims nor the background title pass
	// would publish it again. A canonical scene an operator edited keeps its
	// title. Every caller holds the library's identity lock.
	if _, err := database.reconcileSceneProviderTitleTx(ctx, tx, canonical); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scenes SET updated_at=? WHERE id=?`),
		formatTime(time.Now().UTC()), canonical); err != nil {
		return fmt.Errorf("update canonical scene: %w", err)
	}
	return nil
}

// combineSceneProviderClaimsTx folds the source scene's provider claims that
// the canonical scene already holds (same provider, field and evidence
// digest) into the canonical row, by the rule a claim write applies: a newer
// observation replaces its confidence, authority and observation time. The
// source row is then removed, after its marker items are re-pointed at the
// canonical claim; the remaining source claims move with the other rows.
// Without this, a fresher observation of the same claim, such as the one an
// apply that causes the combine has just written, would be left behind on
// the source scene while an older one decides the canonical scene's values.
func (database *Database) combineSceneProviderClaimsTx(ctx context.Context, tx *sql.Tx, source, canonical string) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT s.id,c.id,
		CASE WHEN `+newerObservationSQL("s.observed_at", "c.observed_at")+` THEN 1 ELSE 0 END
		FROM scene_provider_metadata_claims s JOIN scene_provider_metadata_claims c
		ON c.scene_id=? AND c.provider_id=s.provider_id AND c.field_name=s.field_name
		AND c.evidence_digest=s.evidence_digest WHERE s.scene_id=? ORDER BY s.id`), canonical, source)
	if err != nil {
		return fmt.Errorf("list combined scene claims: %w", err)
	}
	type pair struct {
		source, canonical string
		newer             bool
	}
	pairs := []pair{}
	for rows.Next() {
		var item pair
		var newer int
		if err := rows.Scan(&item.source, &item.canonical, &newer); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan combined scene claim: %w", err)
		}
		item.newer = newer == 1
		pairs = append(pairs, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate combined scene claims: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close combined scene claims: %w", err)
	}
	for _, item := range pairs {
		if item.newer {
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scene_provider_metadata_claims SET
				confidence=(SELECT confidence FROM scene_provider_metadata_claims WHERE id=?),
				authority=(SELECT authority FROM scene_provider_metadata_claims WHERE id=?),
				observed_at=(SELECT observed_at FROM scene_provider_metadata_claims WHERE id=?)
				WHERE id=?`), item.source, item.source, item.source, item.canonical); err != nil {
				return fmt.Errorf("refresh combined scene claim: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_marker_items SET claim_id=?
			WHERE claim_id=?`), item.canonical, item.source); err != nil {
			return fmt.Errorf("re-point combined marker claims: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_provider_metadata_claims WHERE id=?`),
			item.source); err != nil {
			return fmt.Errorf("remove combined scene claim: %w", err)
		}
	}
	return nil
}

func (database *Database) moveSceneIdentityRowsTx(ctx context.Context, tx *sql.Tx,
	table, identityColumn, filter string, keys []string, deleteDuplicate bool, source, canonical string) error {
	where := identityColumn + "=?"
	if filter != "" {
		where += " AND " + filter
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT `+strings.Join(keys, ",")+` FROM `+table+` WHERE `+where), source)
	if err != nil {
		return fmt.Errorf("list %s for scene identity: %w", table, err)
	}
	values := make([][]string, 0)
	for rows.Next() {
		item := make([]string, len(keys))
		destinations := make([]any, len(keys))
		for index := range item {
			destinations[index] = &item[index]
		}
		if err := rows.Scan(destinations...); err != nil {
			_ = rows.Close()
			return err
		}
		values = append(values, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, item := range values {
		keyWhere := ""
		arguments := []any{canonical}
		for index, key := range keys {
			keyWhere += " AND " + key + "=?"
			arguments = append(arguments, item[index])
		}
		var existing int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM `+table+` WHERE `+where+keyWhere),
			arguments...).Scan(&existing); err != nil {
			return fmt.Errorf("check canonical %s row: %w", table, err)
		}
		arguments[0] = source
		if existing > 0 {
			if deleteDuplicate {
				if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM `+table+` WHERE `+where+keyWhere),
					arguments...); err != nil {
					return fmt.Errorf("remove duplicate %s row: %w", table, err)
				}
			}
			continue
		}
		arguments = append([]any{canonical}, arguments...)
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE `+table+` SET `+identityColumn+`=? WHERE `+where+keyWhere),
			arguments...); err != nil {
			return fmt.Errorf("move %s to canonical scene: %w", table, err)
		}
	}
	return nil
}

// PersonalSceneIDs keeps the plugin's original keys addressable after a
// merge. Redirects are flattened in the merge transaction. Only keys in
// the caller's library can be included, even for an old bookmarked URL.
func (database *Database) PersonalSceneIDs(ctx context.Context, libraryID, id string) ([]string, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`WITH owner AS (
 SELECT COALESCE(m.canonical_scene_id,s.id) AS id FROM scenes s LEFT JOIN scene_identity_merges m ON m.source_scene_id=s.id
 WHERE s.id=? AND s.library_id=?)
 SELECT owner.id, redirects.source_scene_id FROM owner LEFT JOIN scene_identity_merges redirects ON redirects.canonical_scene_id=owner.id
 ORDER BY redirects.source_scene_id LIMIT 65`), id, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var owner string
		var source sql.NullString
		if err := rows.Scan(&owner, &source); err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			ids = append(ids, owner)
		}
		if source.Valid {
			ids = append(ids, source.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) > 65 {
		return nil, fmt.Errorf("too many merged scene keys for a personal request")
	}
	if len(ids) == 0 {
		return []string{id}, nil
	}
	return ids, nil
}
