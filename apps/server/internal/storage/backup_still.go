package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// A backup still is what a client shows while the frame-cover
// gate holds a scene's cover (coverAwaitedSQL): a frame picked from the
// scene's ready scrubber sprite, the frames that already exist. It is display
// only: never bound as the cover, never protected, and it needs no job. A
// scene without a ready sprite has no backup still; clients show a neutral
// placeholder and nothing is queued.

// SceneCoverWait is a scene whose cover the gate holds.
type SceneCoverWait struct {
	// SpriteAssetID and SpriteChecksum name the scene's ready scrubber sprite
	// of the current recipe, which the backup still is picked from; both are
	// empty while it has none.
	SpriteAssetID, SpriteChecksum string
}

// sceneCoverWaitSQL is true while the scene of the row (scenes) shows no
// cover and an agent's may still come. No ready cover is bound; no person
// chose one (a chosen cover, or a local NFO's poster, always wins, even
// while it is being extracted); and either the gate holds the frame grab or
// an agent's cover is bound and still being fetched. The asset's status is read
// by ID, not joined: with stale statistics a join starts from the whole queue.
func sceneCoverWaitSQL() (string, []any) {
	awaited, awaitedArguments := coverAwaitedSQL()
	return `(NOT EXISTS (SELECT 1 FROM catalog_artwork_bindings shown
			JOIN generated_assets shown_asset ON shown_asset.id=shown.asset_id
			WHERE shown.library_id=scenes.library_id AND shown.target_kind='scene' AND shown.target_id=scenes.id
			AND shown.role='cover' AND shown_asset.status='ready')
		AND NOT EXISTS (SELECT 1 FROM catalog_artwork_bindings chosen
			WHERE chosen.library_id=scenes.library_id AND chosen.target_kind='scene' AND chosen.target_id=scenes.id
			AND chosen.role='cover' AND chosen.selected_by<>'automatic'
			AND chosen.recipe_version<>'provider-scene-cover-v1')
		AND (EXISTS (SELECT 1 FROM catalog_artwork_bindings fetching
				WHERE fetching.library_id=scenes.library_id AND fetching.target_kind='scene'
				AND fetching.target_id=scenes.id AND fetching.role='cover'
				AND fetching.recipe_version='provider-scene-cover-v1'
				AND (SELECT fetching_asset.status FROM generated_assets fetching_asset
				WHERE fetching_asset.id=fetching.asset_id) IN ('pending','running') OFFSET 0)
			OR ` + awaited + `))`, awaitedArguments
}

// SceneCoverWaits returns the scenes of sceneIDs, all in libraryID, whose
// cover the gate holds, with the ready sprite each one's backup still comes
// from. It reads nothing for a scene that shows a cover, and queues nothing.
func (database *Database) SceneCoverWaits(ctx context.Context, libraryID string,
	sceneIDs []string) (map[string]SceneCoverWait, error) {
	libraries := make([]string, len(sceneIDs))
	for i := range libraries {
		libraries[i] = libraryID
	}
	return database.sceneCoverWaits(ctx, sceneIDs, libraries)
}

// Pair each scene with its own library. Independent IN filters would
// allow a scene to use another requested library's assets.
func (database *Database) sceneCoverWaits(ctx context.Context, sceneIDs, libraries []string) (map[string]SceneCoverWait, error) {
	var result map[string]SceneCoverWait
	if len(sceneIDs) == 0 {
		return nil, nil
	}
	statement := database.sceneCoverWaitsStatement()
	arguments := append(make([]any, 0, len(statement.arguments)+2), sceneIDs, libraries)
	rows, err := database.sql.QueryContext(ctx, statement.text, append(arguments, statement.arguments...)...)
	if err != nil {
		return nil, fmt.Errorf("list scene cover waits: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sceneID string
		var wait SceneCoverWait
		if err := rows.Scan(&sceneID, &wait.SpriteAssetID, &wait.SpriteChecksum); err != nil {
			return nil, fmt.Errorf("scan scene cover wait: %w", err)
		}
		if result == nil {
			result = map[string]SceneCoverWait{}
		}
		result[sceneID] = wait
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene cover waits: %w", err)
	}
	return result, nil
}

// sceneCoverWaitsQuery is SceneCoverWaits' statement, built once: its text
// is the same for every page, with paired scene IDs and library IDs as its
// first two parameters. Its fixed arguments, Core's own constants, are
// written into the text as literals (sqlLiteral), so a page encodes only its
// own two values; arguments holds any fixed argument no literal is written
// for. key is the preferred pHash generator, the one fixed argument that can
// change while the server runs; a change builds the statement again.
type sceneCoverWaitsQuery struct {
	key       string
	text      string
	arguments []any
}

func (database *Database) sceneCoverWaitsStatement() *sceneCoverWaitsQuery {
	key := preferredPHashGenerator()
	if cached := database.coverWaitsQuery.Load(); cached != nil && cached.key == key {
		return cached
	}
	waiting, waitingArguments := sceneCoverWaitSQL()
	// The newest ready sprite of the scene's renditions, by its own link, as
	// the browse page reads a scene's scrubber; a sprite whose every tile the
	// picker dropped gives none.
	query := `SELECT scenes.id,
			COALESCE(sprite.id,''),COALESCE(sprite.checksum,'')
		FROM scenes LEFT JOIN LATERAL (SELECT asset.id,asset.checksum FROM editions edition
			JOIN presentations presentation ON presentation.edition_id=edition.id
			JOIN renditions rendition ON rendition.presentation_id=presentation.id
			JOIN generated_asset_renditions link ON link.rendition_id=rendition.id
			JOIN generated_assets asset ON asset.id=link.asset_id AND asset.blob_id=rendition.blob_id
			WHERE edition.scene_id=scenes.id AND asset.library_id=scenes.library_id AND asset.asset_type=?
			AND asset.generator_version=? AND asset.status=? AND COALESCE(asset.checksum,'')<>''
			AND COALESCE(asset.storage_key,'')<>''
			AND NOT EXISTS (SELECT 1 FROM sprite_backup_stills unusable WHERE unusable.sprite_asset_id=asset.id
				AND unusable.sprite_checksum=asset.checksum AND unusable.storage_key='')
			ORDER BY asset.updated_at DESC,asset.id LIMIT 1) sprite ON TRUE
		WHERE (scenes.id,scenes.library_id) IN (SELECT * FROM unnest(?::varchar[],?::varchar[])) AND ` + waiting
	fixed := append([]any{SeekAssetSprite, spriteGeneratorVersion, GeneratedAssetReady}, waitingArguments...)
	text, arguments := inlineFixedArguments(query, fixed, 3)
	statement := &sceneCoverWaitsQuery{key: key, text: text, arguments: arguments}
	database.coverWaitsQuery.Store(statement)
	return statement
}

// inlineFixedArguments numbers query's placeholders as parameters for the
// per-call arguments and writes the fixed ones as SQL literals. The per-call
// arguments are the placeholders after the first fixedBefore; they become $1,
// $2, ... in order, and any fixed argument sqlLiteral cannot write follows
// them as a further parameter, in arguments.
func inlineFixedArguments(query string, fixed []any, fixedBefore int) (string, []any) {
	var builder strings.Builder
	builder.Grow(len(query) + 256)
	placeholders := strings.Count(query, "?")
	perCall := placeholders - len(fixed)
	arguments := []any{}
	placeholder, fixedIndex := 0, 0
	for _, character := range query {
		if character != '?' {
			builder.WriteRune(character)
			continue
		}
		if placeholder >= fixedBefore && placeholder < fixedBefore+perCall {
			builder.WriteString("$" + strconv.Itoa(placeholder-fixedBefore+1))
		} else {
			value := fixed[fixedIndex]
			fixedIndex++
			if literal, ok := sqlLiteral(value); ok {
				builder.WriteString(literal)
			} else {
				arguments = append(arguments, value)
				builder.WriteString("$" + strconv.Itoa(perCall+len(arguments)))
			}
		}
		placeholder++
	}
	return builder.String(), arguments
}

// sqlLiteral writes a constant as a SQL literal: a string (quotes doubled),
// an integer or a boolean. It is only for Core's own constants, never for a
// value a request supplies.
func sqlLiteral(value any) (string, bool) {
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.String:
		return "'" + strings.ReplaceAll(reflected.String(), "'", "''") + "'", true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(reflected.Int(), 10), true
	case reflect.Bool:
		if reflected.Bool() {
			return "TRUE", true
		}
		return "FALSE", true
	}
	return "", false
}

// Covered scenes need no gate lookup.
func (database *Database) hydrateSceneCoverWaits(ctx context.Context, scenes []Scene) error {
	var ids, libraries []string
	for i := range scenes {
		if scenes[i].ArtworkState != string(GeneratedAssetReady) {
			ids = append(ids, scenes[i].ID)
			libraries = append(libraries, scenes[i].LibraryID)
		}
	}
	waits, err := database.sceneCoverWaits(ctx, ids, libraries)
	if err != nil || len(waits) == 0 {
		return err
	}
	for index := range scenes {
		if wait, held := waits[scenes[index].ID]; held {
			scenes[index].CoverWait = &wait
		}
	}
	return nil
}

// BackupStillSource is what a backup still is cut from: a ready sprite of
// the current recipe, its tile layout, and the still already picked for this
// revision of it, if any.
type BackupStillSource struct {
	SpriteStorageKey, SpriteChecksum string
	Columns, Rows, Width, Height     int64
	IntervalMS, DurationMS           int64
	// Picked is true once a still was picked for this sprite revision;
	// StillStorageKey is then its file, or "" when every tile was dropped
	// (black, white, flat or at an edge) and the scene keeps the placeholder.
	Picked                         bool
	StillStorageKey, StillChecksum string
}

// ErrBackupStillUnavailable is a backup still asked of an asset that is not
// a ready sprite of the current recipe in the library.
var ErrBackupStillUnavailable = errors.New("no ready sprite for a backup still")

// LoadBackupStillSource returns the source of spriteAssetID's backup still.
func (database *Database) LoadBackupStillSource(ctx context.Context, libraryID,
	spriteAssetID string) (BackupStillSource, error) {
	var source BackupStillSource
	var parameters string
	var picked sql.NullString
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COALESCE(asset.storage_key,''),
			COALESCE(asset.checksum,''),asset.parameters_json,still.storage_key,COALESCE(still.checksum,'')
		FROM generated_assets asset LEFT JOIN sprite_backup_stills still ON still.sprite_asset_id=asset.id
			AND still.sprite_checksum=asset.checksum
		WHERE asset.library_id=? AND asset.id=? AND asset.asset_type=? AND asset.generator_version=?
		AND asset.status=?`), libraryID, spriteAssetID, SeekAssetSprite, spriteGeneratorVersion,
		GeneratedAssetReady).Scan(&source.SpriteStorageKey, &source.SpriteChecksum, &parameters, &picked,
		&source.StillChecksum)
	if errors.Is(err, sql.ErrNoRows) {
		return BackupStillSource{}, ErrBackupStillUnavailable
	}
	if err != nil {
		return BackupStillSource{}, fmt.Errorf("load backup still source: %w", err)
	}
	var identity seekAssetIdentityParameters
	if json.Unmarshal([]byte(parameters), &identity) != nil || source.SpriteStorageKey == "" ||
		source.SpriteChecksum == "" || identity.Columns < 1 || identity.Rows < 1 || identity.Width < 1 ||
		identity.Height < 1 || identity.IntervalMS < 1 {
		return BackupStillSource{}, ErrBackupStillUnavailable
	}
	source.Columns, source.Rows, source.Width, source.Height = identity.Columns, identity.Rows, identity.Width,
		identity.Height
	source.IntervalMS, source.DurationMS = identity.IntervalMS, identity.DurationMS
	if source.DurationMS < 1 && identity.RenditionID != "" {
		// The sprite's rendition gives where each tile lies in the video.
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT duration_ms FROM renditions WHERE id=?`),
			identity.RenditionID).Scan(&source.DurationMS); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return BackupStillSource{}, fmt.Errorf("load backup still duration: %w", err)
		}
	}
	if source.DurationMS < 1 {
		source.DurationMS = source.Columns * source.Rows * source.IntervalMS
	}
	source.Picked, source.StillStorageKey = picked.Valid, picked.String
	return source, nil
}

// RecordBackupStill records the still picked from spriteAssetID at its
// revision spriteChecksum: storageKey and checksum, or "" when every tile was
// dropped. It records nothing when the sprite changed since it was read.
func (database *Database) RecordBackupStill(ctx context.Context, spriteAssetID, spriteChecksum, storageKey,
	checksum string, timestampMS int64) error {
	_, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO sprite_backup_stills
			(sprite_asset_id,sprite_checksum,storage_key,checksum,timestamp_ms,created_at)
		SELECT asset.id,?,?,?,?,? FROM generated_assets asset WHERE asset.id=? AND asset.checksum=?
		ON CONFLICT (sprite_asset_id) DO UPDATE SET sprite_checksum=excluded.sprite_checksum,
			storage_key=excluded.storage_key,checksum=excluded.checksum,timestamp_ms=excluded.timestamp_ms,
			created_at=excluded.created_at`), spriteChecksum, storageKey, checksum, timestampMS,
		formatTime(time.Now().UTC()), spriteAssetID, spriteChecksum)
	if err != nil {
		return fmt.Errorf("record backup still: %w", err)
	}
	return nil
}
