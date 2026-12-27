package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/text/unicode/norm"
)

// Search documents: each scene's folded title, performer names and aliases, studio, tags, code and
// file names (scene_search_documents), and each performer's, studio's, tag's and group's folded name
// and aliases (entity_search_names). Triggers keep both current on every write, merge and rename;
// search reads them with LIKE, and with trigram similarity when pg_trgm is installed.

// The fold: NFKD with combining marks (U+0300–U+036F) removed, so every decomposable accent and
// compatibility form goes; then the Latin letters that do not decompose, by translate() or, for
// two-letter forms, replace(); lower case; apostrophes dropped (Don't and Dont fold alike); and
// whitespace, ASCII punctuation and common typographic marks one space.
const (
	searchFoldAccented    = "ØøĐđÐðŁłĦħıŦŧƀƒ"
	searchFoldPlain       = "ooddddllhhittbf"
	searchFoldSeparators  = "!-/:-@[-`{-~–—‐−“”„«»‹›·…•"
	searchFoldApostrophes = "'’‘ʼ"
)

var searchFoldMultiple = [][2]string{{"æ", "ae"}, {"Æ", "ae"}, {"œ", "oe"}, {"Œ", "oe"}, {"ß", "ss"}, {"ẞ", "ss"},
	{"þ", "th"}, {"Þ", "th"}}

// searchFoldFunctionSQL creates velvet_search_fold(text). It is IMMUTABLE, so it can back an index,
// and needs no extension. Go's searchFold is the same rule.
func searchFoldFunctionSQL() string {
	expression := `translate(regexp_replace(normalize(value, NFKD), '[\u0300-\u036f]', '', 'g'), '` +
		searchFoldAccented + `', '` + searchFoldPlain + `')`
	for _, pair := range searchFoldMultiple {
		expression = `replace(` + expression + `, '` + pair[0] + `', '` + pair[1] + `')`
	}
	return `CREATE OR REPLACE FUNCTION velvet_search_fold(value text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
SELECT btrim(regexp_replace(regexp_replace(lower(` + expression + `), '[` +
		strings.ReplaceAll(searchFoldApostrophes, "'", "''") + `]', '', 'g'),
	'[[:space:]` + searchFoldSeparators + `]+', ' ', 'g'))
$$`
}

// searchFold is velvet_search_fold in Go, for choosing which alias a result shows.
func searchFold(value string) string {
	var stripped strings.Builder
	for _, char := range norm.NFKD.String(value) {
		if char < 0x300 || char > 0x36f {
			stripped.WriteRune(char)
		}
	}
	value = strings.ToLower(searchFoldReplacer.Replace(stripped.String()))
	var builder strings.Builder
	space := false
	for _, char := range value {
		switch {
		case strings.ContainsRune(searchFoldApostrophes, char):
			continue
		case unicode.IsSpace(char) || searchFoldSeparator(char):
			space = true
			continue
		}
		if space && builder.Len() > 0 {
			builder.WriteByte(' ')
		}
		space = false
		builder.WriteRune(char)
	}
	return builder.String()
}

func searchFoldSeparator(char rune) bool {
	if char < 0x80 {
		return (char >= '!' && char <= '/') || (char >= ':' && char <= '@') || (char >= '[' && char <= '`') ||
			(char >= '{' && char <= '~')
	}
	return strings.ContainsRune("–—‐−“”„«»‹›·…•", char)
}

var searchFoldReplacer = func() *strings.Replacer {
	pairs := []string{}
	plain := []rune(searchFoldPlain)
	for index, char := range []rune(searchFoldAccented) {
		pairs = append(pairs, string(char), string(plain[index]))
	}
	for _, pair := range searchFoldMultiple {
		pairs = append(pairs, pair[0], pair[1])
	}
	return strings.NewReplacer(pairs...)
}()

// sceneSearchLinksSQL is a scene's (alias scene) folded performer, studio and tag names and aliases,
// in link order. The links drive the join, one aggregate per kind.
const sceneSearchLinksSQL = `SELECT
	COALESCE(string_agg(name.document, ' ' ORDER BY link.position, link.entity_id) FILTER (WHERE name.kind = 'performer'), '') AS people,
	COALESCE(string_agg(name.document, ' ' ORDER BY link.position, link.entity_id) FILTER (WHERE name.kind = 'studio'), '') AS studio,
	COALESCE(string_agg(name.document, ' ' ORDER BY link.position, link.entity_id) FILTER (WHERE name.kind = 'tag'), '') AS tags
	FROM scene_entity_relationships link JOIN entity_search_names name ON name.entity_id = link.entity_id
	WHERE link.scene_id = scene.id`

// sceneSearchFieldsSQL computes a scene's (alias scene) other folded search fields. Code holds the code
// override, or without one each code claim, also without spaces (ABC-123 is searchable as abc123), as
// an override replaces the resolved code; files holds each file name in the scene's library without
// its directory or extension.
const sceneSearchFieldsSQL = `SELECT
	COALESCE(velvet_search_fold(scene.title), '') AS title,
	COALESCE((SELECT string_agg(DISTINCT variant, ' ' ORDER BY variant) FROM (
		SELECT velvet_search_fold(code.value) AS folded FROM (
			SELECT velvet_try_jsonb(override.value_json) #>> '{}' AS value FROM scene_metadata_overrides override
				WHERE override.scene_id = scene.id AND override.field_name = 'studioCode'
			UNION SELECT velvet_try_jsonb(claim.value_json) #>> '{}' FROM scene_provider_metadata_claims claim
				WHERE claim.scene_id = scene.id AND claim.field_name = 'code' AND NOT EXISTS (SELECT 1
					FROM scene_metadata_overrides override WHERE override.scene_id = scene.id AND override.field_name = 'studioCode')
			UNION SELECT velvet_try_jsonb(claim.value_json) #>> '{}' FROM scene_metadata_claims claim
				WHERE claim.scene_id = scene.id AND claim.field_name = 'code' AND NOT EXISTS (SELECT 1
					FROM scene_metadata_overrides override WHERE override.scene_id = scene.id AND override.field_name = 'studioCode')
		) code
		WHERE code.value IS NOT NULL) codes
		CROSS JOIN LATERAL (VALUES (codes.folded), (replace(codes.folded, ' ', ''))) variants(variant)
		WHERE variant <> ''), '') AS code,
	COALESCE((SELECT string_agg(DISTINCT file_name, ' ' ORDER BY file_name) FROM (
		SELECT velvet_search_fold(regexp_replace(regexp_replace(location.relative_path, '^.*[/\\]', ''),
			'\.[[:alnum:]]{1,5}$', '')) AS file_name
		FROM editions edition JOIN presentations presentation ON presentation.edition_id = edition.id
		JOIN renditions rendition ON rendition.presentation_id = presentation.id
		JOIN file_locations location ON location.blob_id = rendition.blob_id AND location.library_id = scene.library_id
		WHERE edition.scene_id = scene.id) files WHERE file_name <> ''), '') AS files`

// searchWordSQL keeps the words (term) worth correcting to: four to 64 characters (shorter words are
// not corrected, discoveryFuzzyMinimum) and no digits, which file names and codes are full of.
const searchWordSQL = `char_length(term) BETWEEN 4 AND 64 AND term !~ '[0-9]'`

// searchWordInboxSQL appends the words of changed documents (a CTE changed with a column document)
// that search_words does not hold yet; a backfill fills search_words itself.
const searchWordInboxSQL = `INSERT INTO search_word_inbox (word) SELECT DISTINCT term FROM changed
CROSS JOIN LATERAL regexp_split_to_table(changed.document, ' ') term
WHERE ` + searchWordSQL + `
	AND current_setting('velvet.search_backfill', true) IS DISTINCT FROM 'on'
	AND NOT EXISTS (SELECT 1 FROM search_words known WHERE known.word = term)`

// sceneSearchStatements are migrationSceneSearchDocuments: the fold, the two tables, their refresh
// functions, the backfill, then the triggers (created after the backfill, which they would repeat).
func sceneSearchStatements() []string {
	statements := []string{
		searchFoldFunctionSQL(),
		// The aliases one claim or override value holds: a JSON array, or a string of lines.
		`CREATE OR REPLACE FUNCTION velvet_search_aliases(value text) RETURNS SETOF text
LANGUAGE sql STABLE AS $$
WITH source AS (SELECT velvet_try_jsonb(value) AS parsed)
SELECT element #>> '{}' FROM source CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(parsed) = 'array'
	THEN parsed ELSE '[]'::jsonb END) element WHERE jsonb_typeof(element) = 'string'
UNION ALL SELECT regexp_split_to_table(parsed #>> '{}', E'\n') FROM source WHERE jsonb_typeof(parsed) = 'string'
$$`,
		// A word's match tier in a folded field: exact, the field's first whole word, a whole word, a
		// prefix, a word start, a substring, or none. The term is folded, so it has no LIKE wildcards.
		`CREATE OR REPLACE FUNCTION velvet_search_tier(field text, term text) RETURNS integer
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
SELECT CASE WHEN term = '' OR field = '' THEN 0
	WHEN field = term THEN 1000
	WHEN field LIKE term || ' %' THEN 950
	WHEN ' ' || field || ' ' LIKE '% ' || term || ' %' THEN 900
	WHEN field LIKE term || '%' THEN 800
	WHEN ' ' || field LIKE '% ' || term || '%' THEN 600
	WHEN field LIKE '%' || term || '%' THEN 400
	ELSE 0 END
$$`,
		`CREATE TABLE IF NOT EXISTS entity_search_names (
			entity_id VARCHAR(36) PRIMARY KEY,
			library_id VARCHAR(36) NOT NULL,
			kind VARCHAR(24) NOT NULL,
			name TEXT NOT NULL,
			aliases TEXT NOT NULL,
			document TEXT NOT NULL,
			FOREIGN KEY (entity_id) REFERENCES catalog_entities(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS entity_search_names_library_kind_idx ON entity_search_names (library_id, kind)`,
		`CREATE TABLE IF NOT EXISTS scene_search_documents (
			scene_id VARCHAR(36) PRIMARY KEY,
			library_id VARCHAR(36) NOT NULL,
			title TEXT NOT NULL,
			people TEXT NOT NULL,
			studio TEXT NOT NULL,
			tags TEXT NOT NULL,
			code TEXT NOT NULL,
			files TEXT NOT NULL,
			document TEXT NOT NULL,
			FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS scene_search_documents_library_idx ON scene_search_documents (library_id)`,
		// The words of every document, for correcting a mistyped query word. Writers append unknown
		// words to the inbox, which has no key, so they never wait on each other; one drainer moves
		// them into search_words (RefreshSearchWords).
		`CREATE TABLE IF NOT EXISTS search_words (word TEXT PRIMARY KEY)`,
		`CREATE TABLE IF NOT EXISTS search_word_inbox (word TEXT NOT NULL)`,
		// Scenes whose performer, studio or tag names changed, refreshed in the background
		// (RefreshSearchDocuments): one rename can reach many scenes, more than its write should hold.
		`CREATE TABLE IF NOT EXISTS scene_search_dirty (scene_id VARCHAR(36) NOT NULL)`,
		// Rows are written in key order and only when they change, as the content category triggers do.
		// The IDs are joined, not compared with = ANY, which is quadratic for a backfill's array.
		`CREATE OR REPLACE FUNCTION velvet_search_refresh_entities(ids VARCHAR[]) RETURNS void
LANGUAGE sql AS $$
WITH computed AS (SELECT entity.id AS entity_id, entity.library_id, entity.kind, folded.name, folded.aliases,
	btrim(folded.name || ' ' || folded.aliases) AS document
FROM (SELECT DISTINCT id FROM unnest(ids) AS target(id)) target JOIN catalog_entities entity ON entity.id = target.id
CROSS JOIN LATERAL (SELECT COALESCE(velvet_search_fold(entity.name), '') AS name,
	COALESCE((SELECT string_agg(DISTINCT alias, ' ' ORDER BY alias) FROM (
		SELECT velvet_search_fold(value) AS alias FROM (
			SELECT override.value_json FROM metadata_overrides override
				WHERE override.entity_id = entity.id AND override.field_name = 'aliases' AND override.active_key = 'active'
			UNION ALL SELECT claim.value_json FROM relational_metadata_claims claim
				WHERE claim.entity_id = entity.id AND claim.field_name = 'aliases' AND NOT EXISTS (SELECT 1
					FROM metadata_overrides override WHERE override.entity_id = entity.id AND override.field_name = 'aliases'
						AND override.active_key = 'active')
		) source CROSS JOIN LATERAL velvet_search_aliases(source.value_json) value) aliases WHERE alias <> ''), '') AS aliases
) folded),
changed AS (INSERT INTO entity_search_names AS current (entity_id, library_id, kind, name, aliases, document)
SELECT computed.* FROM computed LEFT JOIN entity_search_names existing ON existing.entity_id = computed.entity_id
WHERE existing.entity_id IS NULL OR (existing.library_id, existing.kind, existing.name, existing.aliases)
	IS DISTINCT FROM (computed.library_id, computed.kind, computed.name, computed.aliases)
ORDER BY computed.entity_id
ON CONFLICT (entity_id) DO UPDATE SET library_id = EXCLUDED.library_id, kind = EXCLUDED.kind, name = EXCLUDED.name,
	aliases = EXCLUDED.aliases, document = EXCLUDED.document
WHERE (current.library_id, current.kind, current.name, current.aliases)
	IS DISTINCT FROM (EXCLUDED.library_id, EXCLUDED.kind, EXCLUDED.name, EXCLUDED.aliases)
RETURNING document)
` + searchWordInboxSQL + `
$$`,
		// A refresh skips unchanged rows before its upsert, so it locks only the documents it writes.
		`CREATE OR REPLACE FUNCTION velvet_search_refresh_scenes(ids VARCHAR[]) RETURNS void
LANGUAGE sql AS $$
WITH computed AS (SELECT scene.id AS scene_id, scene.library_id, fields.title, linked.people, linked.studio, linked.tags,
	fields.code, fields.files, concat_ws(' ', NULLIF(fields.title, ''), NULLIF(linked.people, ''), NULLIF(linked.studio, ''),
		NULLIF(linked.tags, ''), NULLIF(fields.code, ''), NULLIF(fields.files, '')) AS document
FROM (SELECT DISTINCT id FROM unnest(ids) AS target(id)) target JOIN scenes scene ON scene.id = target.id
CROSS JOIN LATERAL (` + sceneSearchLinksSQL + `) linked CROSS JOIN LATERAL (` + sceneSearchFieldsSQL + `) fields),
changed AS (INSERT INTO scene_search_documents AS current (scene_id, library_id, title, people, studio, tags, code, files, document)
SELECT computed.* FROM computed LEFT JOIN scene_search_documents existing ON existing.scene_id = computed.scene_id
WHERE existing.scene_id IS NULL OR (existing.library_id, existing.document, existing.title, existing.people, existing.studio,
	existing.tags, existing.code) IS DISTINCT FROM (computed.library_id, computed.document, computed.title, computed.people,
	computed.studio, computed.tags, computed.code)
ORDER BY computed.scene_id
ON CONFLICT (scene_id) DO UPDATE SET library_id = EXCLUDED.library_id, title = EXCLUDED.title, people = EXCLUDED.people,
	studio = EXCLUDED.studio, tags = EXCLUDED.tags, code = EXCLUDED.code, files = EXCLUDED.files, document = EXCLUDED.document
WHERE (current.library_id, current.document, current.title, current.people, current.studio, current.tags, current.code)
	IS DISTINCT FROM (EXCLUDED.library_id, EXCLUDED.document, EXCLUDED.title, EXCLUDED.people, EXCLUDED.studio,
		EXCLUDED.tags, EXCLUDED.code)
RETURNING document)
` + searchWordInboxSQL + `
$$`,
		// The backfill: every entity, then every scene, which reads the entities' names; then their
		// words at once, not through the inbox.
		// Current statistics keep the backfill's per-scene lookups on their indexes; an empty
		// library has nothing to plan for.
		`DO $$ BEGIN
			IF EXISTS (SELECT 1 FROM scenes) THEN
				ANALYZE scenes, scene_entity_relationships, catalog_entities, relational_metadata_claims, metadata_overrides,
					editions, presentations, renditions, file_locations, scene_provider_metadata_claims, scene_metadata_claims,
					scene_metadata_overrides;
			END IF;
		END $$`,
		`SET LOCAL velvet.search_backfill = 'on'`,
		`SELECT velvet_search_refresh_entities(ARRAY(SELECT id FROM catalog_entities))`,
		`ANALYZE entity_search_names`,
		`SELECT velvet_search_refresh_scenes(ARRAY(SELECT id FROM scenes))`,
		`ANALYZE scene_search_documents`,
		`SET LOCAL velvet.search_backfill = 'off'`,
		`INSERT INTO search_words (word) SELECT DISTINCT term FROM (SELECT document FROM scene_search_documents
			UNION ALL SELECT document FROM entity_search_names) documents
			CROSS JOIN LATERAL regexp_split_to_table(documents.document, ' ') term
			WHERE ` + searchWordSQL + ` ORDER BY term ON CONFLICT DO NOTHING`,
	}
	statements = append(statements, sceneSearchTriggerFunctions...)
	for _, trigger := range sceneSearchTriggers {
		statements = append(statements, `DROP TRIGGER IF EXISTS `+trigger.name+` ON `+trigger.table,
			`CREATE TRIGGER `+trigger.name+` `+trigger.definition)
	}
	return statements
}

// sceneSearchTriggerFunctions refresh the documents a write changes. Statement triggers read the
// transition tables old_rows and new_rows; row triggers fire only when a searched column changes.
var sceneSearchTriggerFunctions = []string{
	`CREATE OR REPLACE FUNCTION search_scenes_inserted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	PERFORM velvet_search_refresh_scenes(ARRAY(SELECT id FROM new_rows));
	RETURN NULL;
END
$$`,
	// A row trigger: the scene's new and old IDs (an edition or rendition moving between scenes).
	`CREATE OR REPLACE FUNCTION search_scene_row_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_TABLE_NAME = 'scenes' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY[NEW.id]);
	ELSIF TG_TABLE_NAME = 'editions' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY[OLD.scene_id, NEW.scene_id]);
	ELSIF TG_TABLE_NAME = 'presentations' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT scene_id FROM editions
			WHERE id IN (OLD.edition_id, NEW.edition_id)));
	ELSIF TG_TABLE_NAME = 'renditions' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT edition.scene_id FROM presentations presentation
			JOIN editions edition ON edition.id = presentation.edition_id
			WHERE presentation.id IN (OLD.presentation_id, NEW.presentation_id)));
	ELSIF TG_TABLE_NAME = 'file_locations' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT edition.scene_id FROM renditions rendition
			JOIN presentations presentation ON presentation.id = rendition.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id
			WHERE rendition.blob_id IN (OLD.blob_id, NEW.blob_id)));
	END IF;
	RETURN NULL;
END
$$`,
	`CREATE OR REPLACE FUNCTION search_links_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP IN ('INSERT', 'UPDATE') THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT scene_id FROM new_rows));
	END IF;
	IF TG_OP IN ('DELETE', 'UPDATE') THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT scene_id FROM old_rows));
	END IF;
	RETURN NULL;
END
$$`,
	// Code claims and overrides; TG_ARGV[0] names the code field.
	`CREATE OR REPLACE FUNCTION search_codes_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP IN ('INSERT', 'UPDATE') THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT scene_id FROM new_rows WHERE field_name = TG_ARGV[0]));
	END IF;
	IF TG_OP IN ('DELETE', 'UPDATE') THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT scene_id FROM old_rows WHERE field_name = TG_ARGV[0]));
	END IF;
	RETURN NULL;
END
$$`,
	// Media rows that add or remove a scene's file names.
	`CREATE OR REPLACE FUNCTION search_media_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_TABLE_NAME = 'editions' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT scene_id FROM old_rows));
	ELSIF TG_TABLE_NAME = 'presentations' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT edition.scene_id FROM old_rows
			JOIN editions edition ON edition.id = old_rows.edition_id));
	ELSIF TG_TABLE_NAME = 'renditions' AND TG_OP = 'INSERT' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT edition.scene_id FROM new_rows
			JOIN presentations presentation ON presentation.id = new_rows.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id));
	ELSIF TG_TABLE_NAME = 'renditions' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT edition.scene_id FROM old_rows
			JOIN presentations presentation ON presentation.id = old_rows.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id));
	ELSIF TG_TABLE_NAME = 'file_locations' AND TG_OP = 'INSERT' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT edition.scene_id FROM new_rows
			JOIN renditions rendition ON rendition.blob_id = new_rows.blob_id
			JOIN presentations presentation ON presentation.id = rendition.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id));
	ELSIF TG_TABLE_NAME = 'file_locations' THEN
		PERFORM velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT edition.scene_id FROM old_rows
			JOIN renditions rendition ON rendition.blob_id = old_rows.blob_id
			JOIN presentations presentation ON presentation.id = rendition.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id));
	END IF;
	RETURN NULL;
END
$$`,
	`CREATE OR REPLACE FUNCTION search_entities_inserted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	PERFORM velvet_search_refresh_entities(ARRAY(SELECT id FROM new_rows));
	RETURN NULL;
END
$$`,
	`CREATE OR REPLACE FUNCTION search_entity_renamed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	PERFORM velvet_search_refresh_entities(ARRAY[NEW.id]);
	RETURN NULL;
END
$$`,
	// Alias claims and overrides.
	`CREATE OR REPLACE FUNCTION search_aliases_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP IN ('INSERT', 'UPDATE') THEN
		PERFORM velvet_search_refresh_entities(ARRAY(SELECT DISTINCT entity_id FROM new_rows WHERE field_name = 'aliases'));
	END IF;
	IF TG_OP IN ('DELETE', 'UPDATE') THEN
		PERFORM velvet_search_refresh_entities(ARRAY(SELECT DISTINCT entity_id FROM old_rows WHERE field_name = 'aliases'));
	END IF;
	RETURN NULL;
END
$$`,
	// A changed name, alias list or kind queues the scenes the entity is linked to.
	`CREATE OR REPLACE FUNCTION search_names_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT link.scene_id FROM new_rows
		JOIN old_rows ON old_rows.entity_id = new_rows.entity_id
			AND (old_rows.kind, old_rows.document) IS DISTINCT FROM (new_rows.kind, new_rows.document)
		JOIN scene_entity_relationships link ON link.entity_id = new_rows.entity_id;
	RETURN NULL;
END
$$`,
}

// searchQueueStatements are migrationSearchDocumentQueues: the trigger functions again, now queueing
// the scenes and entities a write changes instead of refreshing them in the write, so a bulk
// statement pays an insert of IDs. RefreshSearchDocuments drains the queues in the background, and a
// search drains a short queue before it reads.
func searchQueueStatements() []string {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS entity_search_dirty (entity_id VARCHAR(36) NOT NULL)`,
		`CREATE OR REPLACE FUNCTION search_scenes_inserted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO scene_search_dirty (scene_id) SELECT id FROM new_rows;
	RETURN NULL;
END
$$`,
		`CREATE OR REPLACE FUNCTION search_scene_row_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_TABLE_NAME = 'scenes' THEN
		INSERT INTO scene_search_dirty (scene_id) VALUES (NEW.id);
	ELSIF TG_TABLE_NAME = 'editions' THEN
		INSERT INTO scene_search_dirty (scene_id) VALUES (OLD.scene_id), (NEW.scene_id);
	ELSIF TG_TABLE_NAME = 'presentations' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT scene_id FROM editions WHERE id IN (OLD.edition_id, NEW.edition_id);
	ELSIF TG_TABLE_NAME = 'renditions' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT edition.scene_id FROM presentations presentation
			JOIN editions edition ON edition.id = presentation.edition_id
			WHERE presentation.id IN (OLD.presentation_id, NEW.presentation_id);
	ELSIF TG_TABLE_NAME = 'file_locations' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT edition.scene_id FROM renditions rendition
			JOIN presentations presentation ON presentation.id = rendition.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id
			WHERE rendition.blob_id IN (OLD.blob_id, NEW.blob_id);
	END IF;
	RETURN NULL;
END
$$`,
		`CREATE OR REPLACE FUNCTION search_links_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP IN ('INSERT', 'UPDATE') THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT scene_id FROM new_rows;
	END IF;
	IF TG_OP IN ('DELETE', 'UPDATE') THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT scene_id FROM old_rows;
	END IF;
	RETURN NULL;
END
$$`,
		`CREATE OR REPLACE FUNCTION search_codes_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP IN ('INSERT', 'UPDATE') THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT scene_id FROM new_rows WHERE field_name = TG_ARGV[0];
	END IF;
	IF TG_OP IN ('DELETE', 'UPDATE') THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT scene_id FROM old_rows WHERE field_name = TG_ARGV[0];
	END IF;
	RETURN NULL;
END
$$`,
		`CREATE OR REPLACE FUNCTION search_media_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_TABLE_NAME = 'editions' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT scene_id FROM old_rows;
	ELSIF TG_TABLE_NAME = 'presentations' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT edition.scene_id FROM old_rows
			JOIN editions edition ON edition.id = old_rows.edition_id;
	ELSIF TG_TABLE_NAME = 'renditions' AND TG_OP = 'INSERT' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT edition.scene_id FROM new_rows
			JOIN presentations presentation ON presentation.id = new_rows.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id;
	ELSIF TG_TABLE_NAME = 'renditions' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT edition.scene_id FROM old_rows
			JOIN presentations presentation ON presentation.id = old_rows.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id;
	ELSIF TG_TABLE_NAME = 'file_locations' AND TG_OP = 'INSERT' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT edition.scene_id FROM new_rows
			JOIN renditions rendition ON rendition.blob_id = new_rows.blob_id
			JOIN presentations presentation ON presentation.id = rendition.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id;
	ELSIF TG_TABLE_NAME = 'file_locations' THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT edition.scene_id FROM old_rows
			JOIN renditions rendition ON rendition.blob_id = old_rows.blob_id
			JOIN presentations presentation ON presentation.id = rendition.presentation_id
			JOIN editions edition ON edition.id = presentation.edition_id;
	END IF;
	RETURN NULL;
END
$$`,
		`CREATE OR REPLACE FUNCTION search_entities_inserted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO entity_search_dirty (entity_id) SELECT id FROM new_rows;
	RETURN NULL;
END
$$`,
		`CREATE OR REPLACE FUNCTION search_entity_renamed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO entity_search_dirty (entity_id) VALUES (NEW.id);
	RETURN NULL;
END
$$`,
		`CREATE OR REPLACE FUNCTION search_aliases_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP IN ('INSERT', 'UPDATE') THEN
		INSERT INTO entity_search_dirty (entity_id) SELECT DISTINCT entity_id FROM new_rows WHERE field_name = 'aliases';
	END IF;
	IF TG_OP IN ('DELETE', 'UPDATE') THEN
		INSERT INTO entity_search_dirty (entity_id) SELECT DISTINCT entity_id FROM old_rows WHERE field_name = 'aliases';
	END IF;
	RETURN NULL;
END
$$`,
		// An entity's first search name reaches the scenes already linked to it.
		`CREATE OR REPLACE FUNCTION search_names_inserted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT link.scene_id FROM new_rows
		JOIN scene_entity_relationships link ON link.entity_id = new_rows.entity_id;
	RETURN NULL;
END
$$`,
	}
	for _, trigger := range searchQueueTriggers {
		statements = append(statements, `DROP TRIGGER IF EXISTS `+trigger.name+` ON `+trigger.table,
			`CREATE TRIGGER `+trigger.name+` `+trigger.definition)
	}
	return statements
}

// sceneSearchDetailsSQL is a scene's (alias scene) folded description, resolved as scene detail
// resolves it: the description override (even an empty one); else the best assisted claim when it
// is not empty; else the best of each provider's latest description that still has text. A later
// empty observation does not clear an older description. Provider expiry depends on the time of
// the read, so a stored document does not apply it.
var sceneSearchDetailsSQL = `COALESCE(velvet_search_fold(CASE
		WHEN EXISTS (SELECT 1 FROM scene_metadata_overrides override WHERE override.scene_id = scene.id
			AND override.field_name = 'description')
		THEN (SELECT velvet_try_jsonb(override.value_json) #>> '{}' FROM scene_metadata_overrides override
			WHERE override.scene_id = scene.id AND override.field_name = 'description' LIMIT 1)
		ELSE COALESCE((SELECT NULLIF(velvet_try_jsonb(claim.value_json) #>> '{}', '') FROM scene_metadata_claims claim
			WHERE claim.scene_id = scene.id AND claim.field_name = 'description' ORDER BY ` + assistedSceneClaimRankOrder + ` LIMIT 1),
			(SELECT description.text FROM scene_provider_metadata_claims c JOIN metadata_providers p ON p.id = c.provider_id
				CROSS JOIN LATERAL (SELECT velvet_try_jsonb(c.value_json) AS parsed) value
				CROSS JOIN LATERAL (SELECT regexp_replace(value.parsed #>> '{}', '^\s+|\s+$', '', 'g') AS text) description
				WHERE c.scene_id = scene.id AND c.field_name IN ('details', 'description') AND jsonb_typeof(value.parsed) = 'string'
					AND description.text <> '' AND octet_length(description.text) <= 20000
					AND ` + latestNonEmptySceneDescriptionSQL + `
				ORDER BY ` + sceneProviderClaimRankOrder + ` LIMIT 1))
	END), '')`

// searchDescriptionStatements are migrationSceneSearchDescriptions: each scene's description is
// stored with its search document as details, the lowest-weighted field. It stays out of document
// (and so out of search_words): a description is long prose whose common words would match every
// scene and every short query. Description claims and overrides queue their scenes as code ones
// already do; only scenes with a description are refreshed.
func searchDescriptionStatements() []string {
	statements := []string{
		`ALTER TABLE scene_search_documents ADD COLUMN IF NOT EXISTS details TEXT NOT NULL DEFAULT ''`,
		`CREATE OR REPLACE FUNCTION velvet_search_refresh_scenes(ids VARCHAR[]) RETURNS void
LANGUAGE sql AS $$
WITH computed AS (SELECT scene.id AS scene_id, scene.library_id, fields.title, linked.people, linked.studio, linked.tags,
	fields.code, fields.files, details.details, concat_ws(' ', NULLIF(fields.title, ''), NULLIF(linked.people, ''),
		NULLIF(linked.studio, ''), NULLIF(linked.tags, ''), NULLIF(fields.code, ''), NULLIF(fields.files, '')) AS document
FROM (SELECT DISTINCT id FROM unnest(ids) AS target(id)) target JOIN scenes scene ON scene.id = target.id
CROSS JOIN LATERAL (` + sceneSearchLinksSQL + `) linked CROSS JOIN LATERAL (` + sceneSearchFieldsSQL + `) fields
CROSS JOIN LATERAL (SELECT ` + sceneSearchDetailsSQL + ` AS details) details),
changed AS (INSERT INTO scene_search_documents AS current (scene_id, library_id, title, people, studio, tags, code, files,
	details, document)
SELECT computed.* FROM computed LEFT JOIN scene_search_documents existing ON existing.scene_id = computed.scene_id
WHERE existing.scene_id IS NULL OR (existing.library_id, existing.document, existing.title, existing.people, existing.studio,
	existing.tags, existing.code, existing.details) IS DISTINCT FROM (computed.library_id, computed.document, computed.title,
	computed.people, computed.studio, computed.tags, computed.code, computed.details)
ORDER BY computed.scene_id
ON CONFLICT (scene_id) DO UPDATE SET library_id = EXCLUDED.library_id, title = EXCLUDED.title, people = EXCLUDED.people,
	studio = EXCLUDED.studio, tags = EXCLUDED.tags, code = EXCLUDED.code, files = EXCLUDED.files, details = EXCLUDED.details,
	document = EXCLUDED.document
WHERE (current.library_id, current.document, current.title, current.people, current.studio, current.tags, current.code,
	current.details) IS DISTINCT FROM (EXCLUDED.library_id, EXCLUDED.document, EXCLUDED.title, EXCLUDED.people,
	EXCLUDED.studio, EXCLUDED.tags, EXCLUDED.code, EXCLUDED.details)
RETURNING document)
` + searchWordInboxSQL + `
$$`,
		// Claims and overrides of the searched fields the trigger arguments name.
		`CREATE OR REPLACE FUNCTION search_fields_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP IN ('INSERT', 'UPDATE') THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT scene_id FROM new_rows WHERE field_name = ANY(TG_ARGV);
	END IF;
	IF TG_OP IN ('DELETE', 'UPDATE') THEN
		INSERT INTO scene_search_dirty (scene_id) SELECT DISTINCT scene_id FROM old_rows WHERE field_name = ANY(TG_ARGV);
	END IF;
	RETURN NULL;
END
$$`,
	}
	for _, trigger := range searchDescriptionTriggers {
		statements = append(statements, `DROP TRIGGER IF EXISTS `+trigger.name+` ON `+trigger.table,
			`CREATE TRIGGER `+trigger.name+` `+trigger.definition)
	}
	return append(statements, `DROP FUNCTION IF EXISTS search_codes_changed()`,
		`SET LOCAL velvet.search_backfill = 'on'`,
		`SELECT velvet_search_refresh_scenes(ARRAY(SELECT DISTINCT scene_id FROM (
			SELECT scene_id FROM scene_metadata_overrides WHERE field_name = 'description'
			UNION ALL SELECT scene_id FROM scene_metadata_claims WHERE field_name = 'description'
			UNION ALL SELECT scene_id FROM scene_provider_metadata_claims WHERE field_name IN ('details', 'description')) described))`,
		`SET LOCAL velvet.search_backfill = 'off'`,
		`ANALYZE scene_search_documents`)
}

// searchDescriptionTriggers replace the code triggers of migrationSceneSearchDocuments: the same
// tables now also queue a scene whose description claims or override change.
var searchDescriptionTriggers = func() []searchTrigger {
	triggers := searchStatementTriggers("search_provider_codes", "scene_provider_metadata_claims", "search_fields_changed",
		"'code', 'details', 'description'")
	triggers = append(triggers, searchStatementTriggers("search_claim_codes", "scene_metadata_claims", "search_fields_changed",
		"'code', 'description'")...)
	return append(triggers, searchStatementTriggers("search_override_codes", "scene_metadata_overrides", "search_fields_changed",
		"'studioCode', 'description'")...)
}()

// searchQueueTriggers are the triggers migrationSearchDocumentQueues adds.
var searchQueueTriggers = []searchTrigger{
	{"search_names_inserted", "entity_search_names", `AFTER INSERT ON entity_search_names
		REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION search_names_inserted()`},
}

type searchTrigger struct{ name, table, definition string }

func searchStatementTriggers(prefix, table, function string, args string) []searchTrigger {
	return []searchTrigger{
		{prefix + "_inserted", table, `AFTER INSERT ON ` + table + ` REFERENCING NEW TABLE AS new_rows
			FOR EACH STATEMENT EXECUTE FUNCTION ` + function + `(` + args + `)`},
		{prefix + "_updated", table, `AFTER UPDATE ON ` + table + ` REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
			FOR EACH STATEMENT EXECUTE FUNCTION ` + function + `(` + args + `)`},
		{prefix + "_deleted", table, `AFTER DELETE ON ` + table + ` REFERENCING OLD TABLE AS old_rows
			FOR EACH STATEMENT EXECUTE FUNCTION ` + function + `(` + args + `)`},
	}
}

func searchRowTrigger(name, table, columns string) searchTrigger {
	condition := []string{}
	for _, column := range strings.Split(columns, ", ") {
		condition = append(condition, `OLD.`+column+` IS DISTINCT FROM NEW.`+column)
	}
	return searchTrigger{name, table, `AFTER UPDATE OF ` + columns + ` ON ` + table + ` FOR EACH ROW
		WHEN (` + strings.Join(condition, " OR ") + `) EXECUTE FUNCTION search_scene_row_changed()`}
}

var sceneSearchTriggers = func() []searchTrigger {
	triggers := []searchTrigger{
		{"search_scenes_inserted", "scenes", `AFTER INSERT ON scenes REFERENCING NEW TABLE AS new_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_scenes_inserted()`},
		searchRowTrigger("search_scene_title_updated", "scenes", "title"),
		searchRowTrigger("search_edition_moved", "editions", "scene_id"),
		searchRowTrigger("search_presentation_moved", "presentations", "edition_id"),
		searchRowTrigger("search_rendition_moved", "renditions", "presentation_id, blob_id"),
		searchRowTrigger("search_file_location_updated", "file_locations", "relative_path, blob_id, library_id"),
		{"search_editions_deleted", "editions", `AFTER DELETE ON editions REFERENCING OLD TABLE AS old_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_media_changed()`},
		{"search_presentations_deleted", "presentations", `AFTER DELETE ON presentations REFERENCING OLD TABLE AS old_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_media_changed()`},
		{"search_renditions_inserted", "renditions", `AFTER INSERT ON renditions REFERENCING NEW TABLE AS new_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_media_changed()`},
		{"search_renditions_deleted", "renditions", `AFTER DELETE ON renditions REFERENCING OLD TABLE AS old_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_media_changed()`},
		{"search_file_locations_inserted", "file_locations", `AFTER INSERT ON file_locations REFERENCING NEW TABLE AS new_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_media_changed()`},
		{"search_file_locations_deleted", "file_locations", `AFTER DELETE ON file_locations REFERENCING OLD TABLE AS old_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_media_changed()`},
		{"search_entities_inserted", "catalog_entities", `AFTER INSERT ON catalog_entities REFERENCING NEW TABLE AS new_rows
			FOR EACH STATEMENT EXECUTE FUNCTION search_entities_inserted()`},
		{"search_entity_renamed", "catalog_entities", `AFTER UPDATE OF name, kind, library_id ON catalog_entities FOR EACH ROW
			WHEN (OLD.name IS DISTINCT FROM NEW.name OR OLD.kind IS DISTINCT FROM NEW.kind
				OR OLD.library_id IS DISTINCT FROM NEW.library_id) EXECUTE FUNCTION search_entity_renamed()`},
		{"search_names_updated", "entity_search_names", `AFTER UPDATE ON entity_search_names
			REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION search_names_changed()`},
	}
	triggers = append(triggers, searchStatementTriggers("search_links", "scene_entity_relationships", "search_links_changed", "")...)
	triggers = append(triggers, searchStatementTriggers("search_alias_claims", "relational_metadata_claims", "search_aliases_changed", "")...)
	triggers = append(triggers, searchStatementTriggers("search_alias_overrides", "metadata_overrides", "search_aliases_changed", "")...)
	triggers = append(triggers, searchStatementTriggers("search_provider_codes", "scene_provider_metadata_claims", "search_codes_changed", "'code'")...)
	triggers = append(triggers, searchStatementTriggers("search_claim_codes", "scene_metadata_claims", "search_codes_changed", "'code'")...)
	triggers = append(triggers, searchStatementTriggers("search_override_codes", "scene_metadata_overrides", "search_codes_changed", "'studioCode'")...)
	return triggers
}()

type searchTrigramIndex struct{ name, statement string }

// searchTrigramIndexes are built once pg_trgm is installed. Typo tolerance needs them.
var searchTrigramIndexes = []searchTrigramIndex{
	{"scene_search_documents_trgm_idx", `CREATE INDEX CONCURRENTLY scene_search_documents_trgm_idx
		ON scene_search_documents USING gin (document gin_trgm_ops)`},
	{"entity_search_names_trgm_idx", `CREATE INDEX CONCURRENTLY entity_search_names_trgm_idx
		ON entity_search_names USING gin (document gin_trgm_ops)`},
	{"search_words_trgm_idx", `CREATE INDEX CONCURRENTLY search_words_trgm_idx ON search_words USING gin (word gin_trgm_ops)`},
	{"scene_search_documents_details_trgm_idx", `CREATE INDEX CONCURRENTLY scene_search_documents_details_trgm_idx
		ON scene_search_documents USING gin (details gin_trgm_ops)`},
}

// catalogTrigramIndexes only make search faster on a large library. They are built after
// searchTrigramIndexes, and each expression is the one likeSQL or imageSQL writes.
var catalogTrigramIndexes = []searchTrigramIndex{
	{"catalog_images_text_trgm_idx", `CREATE INDEX CONCURRENTLY catalog_images_text_trgm_idx
		ON catalog_images USING gin (LOWER(title) gin_trgm_ops, LOWER(description) gin_trgm_ops)`},
	{"catalog_images_key_trgm_idx", `CREATE INDEX CONCURRENTLY catalog_images_key_trgm_idx
		ON catalog_images USING gin (LOWER(identity_key) gin_trgm_ops) WHERE NOT ` + imageHashKeySQL},
	{"scene_markers_title_trgm_idx", `CREATE INDEX CONCURRENTLY scene_markers_title_trgm_idx
		ON scene_markers USING gin (LOWER(title) gin_trgm_ops)`},
	{"scenes_title_trgm_idx", `CREATE INDEX CONCURRENTLY scenes_title_trgm_idx
		ON scenes USING gin (LOWER(title) gin_trgm_ops)`},
}

// catalogTrigramStaleSQL selects the tables of catalogTrigramIndexes to analyze: PostgreSQL gathers statistics
// on an index's expressions only then, not when it builds the index. An empty index has none.
var catalogTrigramStaleSQL = func() string {
	names := make([]string, 0, len(catalogTrigramIndexes))
	for _, index := range catalogTrigramIndexes {
		names = append(names, `to_regclass('`+index.name+`')`)
	}
	return `SELECT DISTINCT held.indrelid::regclass::text FROM pg_index held JOIN pg_class index ON index.oid = held.indexrelid
		WHERE held.indexrelid IN (` + strings.Join(names, ",") + `) AND index.reltuples > 0
		AND NOT EXISTS (SELECT 1 FROM pg_stats WHERE schemaname = index.relnamespace::regnamespace::text AND tablename = index.relname)`
}()

// searchWordsLockKey keeps one drainer of the search word inbox at a time ("velvetsw").
const searchWordsLockKey int64 = 0x76656c7665747377

// RefreshSearchWords moves the words writers queued into search_words, where a mistyped query word
// finds its corrections. A server that finds another replica draining skips the pass.
func (database *Database) RefreshSearchWords(ctx context.Context) (int64, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin search word refresh: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var locked bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, searchWordsLockKey).Scan(&locked); err != nil {
		return 0, fmt.Errorf("lock search word refresh: %w", err)
	}
	if !locked {
		return 0, nil
	}
	result, err := tx.ExecContext(ctx, `WITH drained AS (DELETE FROM search_word_inbox RETURNING word)
		INSERT INTO search_words (word) SELECT DISTINCT word FROM drained ORDER BY word ON CONFLICT DO NOTHING`)
	if err != nil {
		return 0, fmt.Errorf("refresh search words: %w", err)
	}
	added, _ := result.RowsAffected()
	return added, tx.Commit()
}

// searchPreparationLockKey keeps one server at a time preparing trigram matching ("velvetsi"); it is
// not the migration lock, so a slow index build never holds up another server's migrations.
const searchPreparationLockKey int64 = 0x76656c7665747369

// startSearchMatching prepares trigram matching in the background: an index build waits for every
// older transaction (a long backup, say), and search works without it, so startup never waits.
func (database *Database) startSearchMatching(ctx context.Context) {
	// Every wait finds a channel that closes: at once when there is nothing to prepare.
	prepared := make(chan struct{})
	database.searchMatchingPrepared = prepared
	// Once installed, every later start finds the extension and valid indexes in one query. An upgrade
	// that only adds catalog indexes stays typo tolerant while they are built.
	var ready, complete bool
	if err := database.sql.QueryRowContext(ctx, searchTrigramReadySQL).Scan(&ready, &complete); err == nil && ready {
		database.searchTrigram.Store(true)
		if complete {
			close(prepared)
			return
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	database.stopSearchMatching = cancel
	go func() {
		defer close(database.searchMatchingPrepared)
		err := database.prepareSearchMatching(ctx)
		switch {
		case err == nil || ctx.Err() != nil:
		case database.searchTrigram.Load():
			slog.Warn("search reads whole tables: its catalog indexes could not be prepared", "error", err)
		default:
			database.disableSearchTrigram("trigram matching could not be prepared", err)
		}
	}()
}

// searchTrigramReadySQL reports whether pg_trgm and every searchTrigramIndexes index are in place, and
// whether every catalogTrigramIndexes index is too, with its statistics.
var searchTrigramReadySQL = func() string {
	names := make([]string, 0, len(searchTrigramIndexes)+len(catalogTrigramIndexes))
	for _, index := range searchTrigramIndexes {
		names = append(names, `'`+index.name+`'`)
	}
	valid := func() string {
		return `(SELECT COUNT(*) FROM pg_index WHERE indisvalid AND indexrelid IN
			(SELECT to_regclass(name) FROM unnest(ARRAY[` + strings.Join(names, ",") + `]) name)) = ` + fmt.Sprint(len(names))
	}
	ready := `EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm') AND ` + valid()
	for _, index := range catalogTrigramIndexes {
		names = append(names, `'`+index.name+`'`)
	}
	return `SELECT ` + ready + `, ` + valid() + ` AND NOT EXISTS (` + catalogTrigramStaleSQL + `)`
}()

// AwaitSearchMatching waits until the background preparation of trigram matching ends, for a tool
// that prepares a database and closes it (a test template), which would otherwise stop it.
func (database *Database) AwaitSearchMatching(ctx context.Context) error {
	if database.searchMatchingPrepared == nil {
		return nil
	}
	select {
	case <-database.searchMatchingPrepared:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// prepareSearchMatching installs pg_trgm when the database role may (it is a trusted extension
// on PostgreSQL 13 and later, so a database owner can) and builds the trigram indexes. Without it
// search matches by substring only and is not typo tolerant; the reason is logged once.
func (database *Database) prepareSearchMatching(ctx context.Context) error {
	pool := database.searchSetup
	if pool == nil {
		pool = database.sql
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open search preparation connection: %w", err)
	}
	defer conn.Close()
	if pool == database.searchSetup {
		// A time limit set on the database or the role would stop a long index build and leave the index invalid. This
		// connection closes afterwards.
		if _, err := conn.ExecContext(ctx, `SELECT set_config(name, '0', FALSE) FROM pg_settings
			WHERE name IN ('statement_timeout', 'lock_timeout', 'transaction_timeout')`); err != nil {
			return fmt.Errorf("lift the time limits of the search preparation: %w", err)
		}
	}
	for {
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, searchPreparationLockKey).Scan(&locked); err != nil {
			return fmt.Errorf("acquire search preparation lock: %w", err)
		}
		if locked {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", searchPreparationLockKey)
	}()
	installed, err := searchTrigramInstalled(ctx, conn)
	if err != nil {
		return err
	}
	if !installed {
		if _, err := conn.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`); err != nil {
			database.disableSearchTrigram("pg_trgm could not be installed", err)
			return nil
		}
	}
	for _, index := range searchTrigramIndexes {
		if err := buildSearchTrigramIndex(ctx, conn, index); err != nil {
			database.disableSearchTrigram("a trigram index could not be built", err)
			return nil
		}
	}
	database.searchTrigram.Store(true)
	return prepareCatalogTrigrams(ctx, conn)
}

// prepareCatalogTrigrams builds the missing catalogTrigramIndexes and analyzes the tables whose indexes have
// no statistics, from this build or from one that stopped before it analyzed.
func prepareCatalogTrigrams(ctx context.Context, conn *sql.Conn) error {
	for _, index := range catalogTrigramIndexes {
		if err := buildSearchTrigramIndex(ctx, conn, index); err != nil {
			return err
		}
	}
	var tables string
	if err := conn.QueryRowContext(ctx, `SELECT COALESCE(string_agg(stale.name, ', '), '') FROM (`+catalogTrigramStaleSQL+`) stale(name)`).
		Scan(&tables); err != nil {
		return fmt.Errorf("find search indexes without statistics: %w", err)
	}
	if tables == "" {
		return nil
	}
	if _, err := conn.ExecContext(ctx, `ANALYZE `+tables); err != nil {
		return fmt.Errorf("analyze %s: %w", tables, err)
	}
	return nil
}

// indexBuildAttempts is how often a concurrent index build runs in all when it loses deadlocks, and indexBuildPause how
// long it waits before each new try. A variable for tests.
const indexBuildAttempts = 5

var indexBuildPause = 5 * time.Second

// retryIndexBuild runs a concurrent index build again when it lost a deadlock, to an ANALYZE or VACUUM somebody else
// started, say. A lost build leaves an invalid index that no query uses; build removes it before it starts again.
func retryIndexBuild(ctx context.Context, index string, build func() error) error {
	for attempt := 1; ; attempt++ {
		started := time.Now()
		err := build()
		if !deadlockDetected(err) || attempt == indexBuildAttempts {
			if err == nil && attempt > 1 {
				slog.Info("database index build succeeded after a lost deadlock", "index", index, "attempt", attempt)
			}
			return err
		}
		slog.Warn("database index build lost a deadlock and starts again", "index", index, "attempt", attempt,
			"attempts", indexBuildAttempts, "duration", time.Since(started).Round(time.Millisecond).String(), "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(indexBuildPause):
		}
	}
}

// indexBuildQuiet is how long an index build runs before it is logged: a new database builds dozens at once.
const indexBuildQuiet = time.Second

// runIndexBuild runs a CREATE INDEX CONCURRENTLY and logs one that takes long, while it runs and at its end. Reads work
// without the index meanwhile.
func runIndexBuild(ctx context.Context, conn *sql.Conn, index, statement string) error {
	started := time.Now()
	announcement := time.AfterFunc(indexBuildQuiet, func() {
		slog.Info("building a database index; reads that use it are slower until it is done", "index", index)
	})
	_, err := conn.ExecContext(ctx, statement)
	if quiet := announcement.Stop(); err != nil || quiet {
		return err
	}
	slog.Info("built a database index", "index", index, "duration", time.Since(started).Round(time.Millisecond).String())
	return nil
}

// buildSearchTrigramIndex builds an index that is missing or invalid.
func buildSearchTrigramIndex(ctx context.Context, conn *sql.Conn, index searchTrigramIndex) error {
	return retryIndexBuild(ctx, index.name, func() error { return tryBuildSearchTrigramIndex(ctx, conn, index) })
}

func tryBuildSearchTrigramIndex(ctx context.Context, conn *sql.Conn, index searchTrigramIndex) error {
	var valid bool
	err := conn.QueryRowContext(ctx, `SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass($1)`,
		index.name).Scan(&valid)
	if valid {
		return nil
	}
	if err == nil {
		// A failed concurrent build leaves an invalid index behind.
		if _, err := conn.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+index.name); err != nil {
			return fmt.Errorf("remove invalid index %s: %w", index.name, err)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("inspect index %s: %w", index.name, err)
	}
	if err := runIndexBuild(ctx, conn, index.name, index.statement); err != nil {
		return fmt.Errorf("build index %s: %w", index.name, err)
	}
	return nil
}

// searchDirtyLockKey keeps one drainer of the queued search documents at a time ("velvetsd").
const searchDirtyLockKey int64 = 0x76656c7665747364

// searchDirtyBatch is how many queued rows of each queue one transaction refreshes.
const searchDirtyBatch = 2000

// searchDeadlockRetries is how many times a refresh batch that lost a deadlock runs again.
const searchDeadlockRetries = 3

// RefreshSearchDocuments refreshes the queued entities, then the queued scenes (which an entity's
// new name queues), in batches of their own transactions, up to maxBatches. It reports how many
// queued rows it took. It leaves the queues to a drainer already running.
func (database *Database) RefreshSearchDocuments(ctx context.Context, maxBatches int) (int64, error) {
	var total int64
	for range maxBatches {
		taken, err := database.refreshSearchBatchRetrying(ctx, searchBatch{size: searchDirtyBatch})
		total += taken
		if err != nil || taken == 0 {
			return total, err
		}
	}
	return total, nil
}

// searchBatch is one transaction of a refresh: how many rows of each queue it takes and, for a search, when
// it stops. A search waits for the drainer lock; the background refresh takes nothing when another drainer runs.
type searchBatch struct {
	size  int
	until time.Time
}

// refreshSearchBatchRetrying runs a batch again when it lost a deadlock: it rolled back whole and its rows
// are still queued.
func (database *Database) refreshSearchBatchRetrying(ctx context.Context, batch searchBatch) (int64, error) {
	taken, err := database.refreshSearchBatch(ctx, batch)
	for retry := 0; retry < searchDeadlockRetries && deadlockDetected(err) && ctx.Err() == nil; retry++ {
		taken, err = database.refreshSearchBatch(ctx, batch)
	}
	return taken, err
}

var (
	searchEntityBatchSQL = searchBatchSQL("entity_search_dirty", "entity_id", "catalog_entities", "velvet_search_refresh_entities")
	searchSceneBatchSQL  = searchBatchSQL("scene_search_dirty", "scene_id", "scenes", "velvet_search_refresh_scenes")
)

// searchBatchSQL takes up to $1 rows from a queue, refreshes their documents and counts the rows. It holds the lock a
// document's foreign key needs before it reads the row, so a delete cannot commit in between and fail the refresh. A row
// another transaction is deleting is skipped and stays queued; rows already gone are dropped. SKIP LOCKED still waits for a
// row that was updated after this statement's snapshot, or by the transaction deleting it, so a batch can lose a deadlock.
func searchBatchSQL(queue, column, target, refresh string) string {
	return `WITH batch AS MATERIALIZED (SELECT dirty.ctid AS position, held.id FROM ` + queue + ` dirty
			LEFT JOIN LATERAL (SELECT id FROM ` + target + ` WHERE id = dirty.` + column + ` FOR KEY SHARE SKIP LOCKED) held ON TRUE
			WHERE held.id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM ` + target + ` gone WHERE gone.id = dirty.` + column + `)
			LIMIT $1),
		taken AS (DELETE FROM ` + queue + ` WHERE ctid IN (SELECT position FROM batch)),
		refreshed AS (SELECT ` + refresh + `(ARRAY(SELECT DISTINCT id FROM batch WHERE id IS NOT NULL)))
		SELECT (SELECT COUNT(*) FROM batch) FROM refreshed`
}

// deadlockDetected reports a transaction PostgreSQL canceled to end a deadlock (40P01).
func deadlockDetected(err error) bool {
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && pgError.Code == "40P01"
}

// refreshSearchBatch refreshes one batch of the queues.
func (database *Database) refreshSearchBatch(ctx context.Context, batch searchBatch) (int64, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin search document refresh: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if !batch.until.IsZero() {
		if err := boundSearchStatement(ctx, tx, batch.until); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, searchDirtyLockKey); err != nil {
			return 0, fmt.Errorf("lock search document refresh: %w", err)
		}
	} else {
		var locked bool
		if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, searchDirtyLockKey).Scan(&locked); err != nil {
			return 0, fmt.Errorf("lock search document refresh: %w", err)
		}
		if !locked {
			return 0, nil
		}
	}
	var entities, scenes int64
	if err := boundSearchStatement(ctx, tx, batch.until); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, searchEntityBatchSQL, batch.size).Scan(&entities); err != nil {
		return 0, fmt.Errorf("refresh queued entity search names: %w", err)
	}
	if err := boundSearchStatement(ctx, tx, batch.until); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, searchSceneBatchSQL, batch.size).Scan(&scenes); err != nil {
		return 0, fmt.Errorf("refresh queued scene search documents: %w", err)
	}
	if batch.until.IsZero() && entities+scenes == 0 {
		database.searchReadRetryAt.Store(0)
	}
	return entities + scenes, tx.Commit()
}

func searchTrigramInstalled(ctx context.Context, conn *sql.Conn) (bool, error) {
	var installed bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm')`).
		Scan(&installed); err != nil {
		return false, fmt.Errorf("read installed extensions: %w", err)
	}
	return installed, nil
}

func (database *Database) disableSearchTrigram(reason string, err error) {
	database.searchTrigram.Store(false)
	if database.searchTrigramLogged.CompareAndSwap(false, true) {
		slog.Warn("search is not typo tolerant: "+reason+"; it matches by substring only. "+
			"A database owner can run CREATE EXTENSION pg_trgm to enable it.", "error", err)
	}
}
