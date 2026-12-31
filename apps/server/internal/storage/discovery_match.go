package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// discoveryMatch is how a catalog search matches and scores its query.
type discoveryMatch struct {
	query string
	// folded matches contains-mode queries word by word against the search documents
	// (search_documents.go); otherwise each kind matches its columns by LIKE in the query mode.
	folded bool
	phrase string
	words  []discoveryWord
	// score computes the relevance score; other sorts read 0.
	score bool
	// pattern is the LIKE pattern for the columns kinds without a document match; patternArg is
	// it as a query argument, boxed once for every kind.
	pattern    string
	patternArg any
	// aliasPattern is the alias match key pattern, when entity aliases are searched by LIKE.
	aliasPattern string
}

// discoveryWord is one folded query word and, when no known word starts with it, the known words
// it is likely a mistyping of.
type discoveryWord struct {
	text        string
	corrections []DiscoveryCorrection
	// patterns are the word's LIKE arguments, made once per query (patternsFor).
	patterns []any
}

// DiscoveryCorrection is a known word a query word is likely a mistyping of.
type DiscoveryCorrection struct {
	Word string `json:"word"`
	// Percent is what a correction's match counts for: its similarity, at most
	// discoveryCorrectionWeight percent of an exact word's.
	Percent int `json:"percent"`
}

const (
	// discoveryFuzzyMinimum is the fewest runes a word needs to be corrected: shorter words share
	// too few trigrams for a near match to mean anything.
	discoveryFuzzyMinimum = 4
	// discoveryWordStartMaximum is the most runes a word matched only at a word start has: one or
	// two letters inside words match nearly everything.
	discoveryWordStartMaximum = 2
	// discoveryMaxWordRunes bounds each query word.
	discoveryMaxWordRunes = 64
	// discoveryCorrections bounds the corrections of one word, and discoveryCorrectionSimilarity is
	// the least trigram similarity of one.
	discoveryCorrections          = 3
	discoveryCorrectionSimilarity = 0.35
	discoveryCorrectionWeight     = 60
)

// discoveryMatchFor folds a contains-mode query in the database, so it folds as the documents did,
// and looks up corrections for its words that no known word starts with.
func (database *Database) discoveryMatchFor(ctx context.Context, params SearchCatalogParams, relevance bool) (discoveryMatch, error) {
	match := discoveryMatch{query: params.Query, score: relevance}
	if params.Query == "" {
		return match, nil
	}
	escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	literal := escape.Replace(strings.ToLower(params.Query))
	match.pattern = literal
	switch params.QueryMode {
	case "contains":
		match.pattern = "%" + literal + "%"
	case "prefix":
		match.pattern += "%"
	}
	if params.QueryMode == "contains" {
		// One round trip folds the query and counts the documents writes left to refresh.
		var queued int
		if err := database.sql.QueryRowContext(ctx, `SELECT COALESCE(velvet_search_fold($1), ''),
			`+queuedSearchDocumentsSQL("$2::bigint"), params.Query, database.searchReads.queue+1).
			Scan(&match.phrase, &queued); err != nil {
			return discoveryMatch{}, fmt.Errorf("fold catalog search query: %w", err)
		}
		// A search reads its own writes; a bulk import's queue is left to the background refresh.
		if err := database.refreshQueuedForRead(ctx, queued); err != nil {
			return discoveryMatch{}, err
		}
		match.words = foldedWords(match.phrase)
		// A query of only punctuation folds to nothing; it matches as literal text.
		match.folded = len(match.words) > 0
		switch {
		case params.HasCursor:
			// A later page keeps the first page's corrections, so its matches and scores do not
			// move when the known words change in between.
			for index := range match.words {
				match.words[index].corrections = params.Corrections[match.words[index].text]
			}
		case match.folded && database.searchTrigram.Load():
			if err := database.correctDiscoveryWords(ctx, match.words); err != nil {
				return discoveryMatch{}, err
			}
		}
	} else {
		match.phrase = searchFold(params.Query)
	}
	if !match.folded && searchesAliases(params.Query) {
		aliasLiteral := escape.Replace(searchMatchKey(params.Query))
		match.aliasPattern = aliasLiteral
		switch params.QueryMode {
		case "contains":
			match.aliasPattern = "%" + aliasLiteral + "%"
		case "prefix":
			match.aliasPattern += "%"
		}
	}
	match.patternArg = match.pattern
	for index := range match.words {
		match.words[index].patterns = match.words[index].patternsFor()
	}
	return match, nil
}

// patternsFor is a word's LIKE arguments: a word of up to discoveryWordStartMaximum runes at the
// start of the column or of a word in it, a longer one anywhere; then each correction anywhere.
func (word discoveryWord) patternsFor() []any {
	patterns := make([]any, 0, 2+len(word.corrections))
	if utf8.RuneCountInString(word.text) <= discoveryWordStartMaximum {
		patterns = append(patterns, word.text+"%", "% "+word.text+"%")
	} else {
		patterns = append(patterns, "%"+word.text+"%")
	}
	for _, correction := range word.corrections {
		patterns = append(patterns, "%"+correction.Word+"%")
	}
	return patterns
}

// correctDiscoveryWords finds, for each word of discoveryFuzzyMinimum runes or more that no known
// word starts with (a word still being typed has none), the known words most like it.
func (database *Database) correctDiscoveryWords(ctx context.Context, words []discoveryWord) error {
	candidates := []string{}
	for _, word := range words {
		if utf8.RuneCountInString(word.text) >= discoveryFuzzyMinimum {
			candidates = append(candidates, word.text)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	rows, err := database.sql.QueryContext(ctx, `SELECT term.word, correction.Word, correction.similarity
		FROM unnest($1::text[]) term(word)
		CROSS JOIN LATERAL (SELECT known.word, similarity(known.word, term.word) AS similarity FROM search_words known
			WHERE known.word % term.word AND similarity(known.word, term.word) >= $2
				AND NOT EXISTS (SELECT 1 FROM search_words prefix WHERE prefix.word LIKE term.word || '%')
			ORDER BY 2 DESC, 1 LIMIT $3) correction`, candidates, discoveryCorrectionSimilarity, discoveryCorrections)
	if err != nil {
		return fmt.Errorf("correct catalog search words: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var word, correction string
		var similarity float64
		if err := rows.Scan(&word, &correction, &similarity); err != nil {
			return fmt.Errorf("scan catalog search correction: %w", err)
		}
		for index := range words {
			if words[index].text == word {
				words[index].corrections = append(words[index].corrections, DiscoveryCorrection{Word: correction,
					Percent: max(1, int(similarity*discoveryCorrectionWeight))})
			}
		}
	}
	return rows.Err()
}

// corrections are the corrections the match used, by word, for a cursor to carry.
func (match discoveryMatch) corrections() map[string][]DiscoveryCorrection {
	corrections := map[string][]DiscoveryCorrection{}
	for _, word := range match.words {
		if len(word.corrections) > 0 {
			corrections[word.text] = word.corrections
		}
	}
	return corrections
}

// foldedWords are the distinct words of a folded text, at most discoveryMaxWords.
func foldedWords(folded string) []discoveryWord {
	words := []discoveryWord{}
	seen := map[string]bool{}
	for _, word := range strings.Fields(folded) {
		if utf8.RuneCountInString(word) > discoveryMaxWordRunes {
			word = string([]rune(word)[:discoveryMaxWordRunes])
		}
		if !seen[word] && len(words) < discoveryMaxWords {
			seen[word] = true
			candidate := discoveryWord{text: word}
			candidate.patterns = candidate.patternsFor()
			words = append(words, candidate)
		}
	}
	return words
}

// wordsSQL requires every query word, or one of its corrections, in a document column, or, when
// descriptions names a column, a word of discoveryFuzzyMinimum runes or more anywhere in it. A word
// of one or two letters matches only at a word start. Every pattern can use a trigram index.
func (match discoveryMatch) wordsSQL(column, descriptions string) (string, []any) {
	var builder strings.Builder
	args := make([]any, 0, 3*len(match.words))
	builder.WriteByte('(')
	for index, word := range match.words {
		if index > 0 {
			builder.WriteString(" AND ")
		}
		builder.WriteByte('(')
		for alternative := range word.patterns {
			if alternative > 0 {
				builder.WriteString(" OR ")
			}
			builder.WriteString(column)
			builder.WriteString(` LIKE ?`)
		}
		args = append(args, word.patterns...)
		if descriptions != "" && utf8.RuneCountInString(word.text) >= discoveryFuzzyMinimum {
			// patterns[0] is the word anywhere: it is longer than discoveryWordStartMaximum.
			builder.WriteString(" OR ")
			builder.WriteString(descriptions)
			builder.WriteString(` LIKE ?`)
			args = append(args, word.patterns[0])
		}
		builder.WriteByte(')')
	}
	builder.WriteByte(')')
	return builder.String(), args
}

// likeSQL matches any of the columns by the LIKE pattern, lower case.
func (match discoveryMatch) likeSQL(columns ...string) (string, []any) {
	var builder strings.Builder
	args := make([]any, 0, len(columns))
	builder.WriteByte('(')
	for index, column := range columns {
		if index > 0 {
			builder.WriteString(" OR ")
		}
		builder.WriteString(`LOWER(`)
		builder.WriteString(column)
		builder.WriteString(`) LIKE ? ESCAPE '!'`)
		args = append(args, match.patternArg)
	}
	builder.WriteByte(')')
	return builder.String(), args
}

// indexedLikeSQL is likeSQL for columns with a trigram index. A text without a trigram would read the whole
// index, and a cached plan does not know the text, so its condition is written so that no index matches it.
func (match discoveryMatch) indexedLikeSQL(columns ...string) (string, []any) {
	condition, args := match.likeSQL(columns...)
	return match.unlessIndexed(condition), args
}

func (match discoveryMatch) unlessIndexed(condition string) string {
	if match.hasTrigram() {
		return condition
	}
	return `(` + condition + ` IS TRUE)`
}

// hasTrigram reports whether the pattern holds a trigram: three letters or digits in a row, or a word whose
// start it fixes. Only a word right after a leading wildcard may start earlier.
func (match discoveryMatch) hasTrigram() bool {
	words := strings.FieldsFunc(match.pattern, func(char rune) bool { return !unicode.IsLetter(char) && !unicode.IsDigit(char) })
	if len(words) == 0 {
		return false
	}
	return len(words) > 1 || !strings.HasPrefix(match.pattern, "%"+words[0]) || utf8.RuneCountInString(words[0]) > 2
}

// imageHashKeySQL is the identity key of a scanned image: its SHA-256. Those keys are left out of
// catalog_images_key_trgm_idx, where they would take most of the space and write time.
const imageHashKeySQL = `identity_key ~ '^[0-9A-Fa-f]{64}$'`

// imageSQL matches an image's title, description or identity key. A pattern with anything but hex digits
// cannot match a hash, and saying so lets every part use a trigram index. The hash test is slow, so it runs
// only on a key that matches.
func (match discoveryMatch) imageSQL() (string, []any) {
	condition, args := match.likeSQL("title", "description", "identity_key")
	if strings.Trim(match.pattern, "%0123456789abcdef") == "" {
		return condition, args
	}
	condition, _ = match.likeSQL("title", "description")
	return match.unlessIndexed(`(` + condition + ` OR (LOWER(identity_key) LIKE ? ESCAPE '!' AND NOT ` + imageHashKeySQL + `))`), args
}

// weightedField is a folded document column and its weight in percent. A contains field (a
// description) scores only a substring match, and only for a term no other field matches: its text
// is long, and its weight too low to change a better match's score.
type weightedField struct {
	column   string
	weight   int
	contains bool
}

// discoveryContainsTier is the tier of a contains field's match: velvet_search_tier's substring tier.
const discoveryContainsTier = 400

// scoreSQL is the relevance score of a document row: for each word, its best tier in any field by
// that field's weight (a correction's by its share); plus, for a query of several words, twice the
// whole query's best weighted tier, so a phrase outranks its words found apart. The expression is
// written out per word, not as a subquery each row would run.
func (match discoveryMatch) scoreSQL(fields []weightedField) (string, []any) {
	if !match.score {
		return `0::bigint`, nil
	}
	args := []any{}
	tiers := func(term string) string {
		parts, fallbacks := make([]string, 0, len(fields)), []string{}
		for _, field := range fields {
			if field.contains {
				fallbacks = append(fallbacks, fmt.Sprintf(`CASE WHEN strpos(%s,?::text)>0 THEN %d ELSE 0 END`, field.column,
					discoveryContainsTier*field.weight))
				continue
			}
			// Every positive tier requires a literal match for a folded term.
			// Skip ranking the other fields of a matching document.
			parts = append(parts, fmt.Sprintf(`CASE WHEN strpos(%[1]s,?::text)>0 THEN velvet_search_tier(%[1]s,?::text)*%[2]d ELSE 0 END`,
				field.column, field.weight))
			args = append(args, term, term)
		}
		best := `GREATEST(` + strings.Join(parts, ",") + `)`
		if len(fallbacks) == 0 {
			return best
		}
		for range fallbacks {
			args = append(args, term)
		}
		return `COALESCE(NULLIF(` + best + `,0),GREATEST(` + strings.Join(fallbacks, ",") + `,0))`
	}
	scores := []string{}
	for _, word := range match.words {
		options := []string{tiers(word.text)}
		for _, correction := range word.corrections {
			options = append(options, tiers(correction.Word)+fmt.Sprintf(`*%d/100`, correction.Percent))
		}
		if len(options) == 1 {
			scores = append(scores, options[0]+`/100`)
		} else {
			scores = append(scores, `GREATEST(`+strings.Join(options, ",")+`)/100`)
		}
	}
	if len(match.words) > 1 {
		scores = append(scores, `2*`+tiers(match.phrase)+`/100`)
	}
	return `(` + strings.Join(scores, "+") + `)::bigint`, args
}

// titleScoreSQL scores a kind without a document by its title's tier alone.
func (match discoveryMatch) titleScoreSQL(title string) (string, []any) {
	if !match.score {
		return `0::bigint`, nil
	}
	// A document scores each word and then the phrase twice; a title tier scales to that range.
	scale := max(1, len(match.words))
	if len(match.words) > 1 {
		scale += 2
	}
	return `(velvet_search_tier(velvet_search_fold(` + title + `),?::text)*` + fmt.Sprint(scale) + `)::bigint`,
		[]any{match.phrase}
}

var (
	sceneSearchFields = []weightedField{{"document.title", 100, false}, {"document.people", 95, false},
		{"document.code", 90, false}, {"document.studio", 70, false}, {"document.tags", 50, false},
		{"document.files", 40, false},
		{"document.details", 10, true}}
	entitySearchFields = []weightedField{{"names.name", 100, false}, {"names.aliases", 90, false}}
)

// discoveryEntityDescriptionScore is what a description match alone scores: below any name match.
const discoveryEntityDescriptionScore = 10

// sceneFilterSQL applies the scene lists' content category and the viewer's exclusions to the
// scenes aliased scene.
func sceneFilterSQL(params SearchCatalogParams, scene string) (string, []any) {
	condition := sceneContentCategorySQL(params.Category, scene)
	args := []any{}
	if len(params.ExcludeSceneIDs) > 0 {
		condition += ` AND ` + scene + `.id NOT IN (` + placeholderList(len(params.ExcludeSceneIDs)) + `)`
		for _, id := range params.ExcludeSceneIDs {
			args = append(args, id)
		}
	}
	entities := append(append(append([]string{}, params.ExcludePerformerIDs...), params.ExcludeStudioIDs...),
		params.ExcludeTagIDs...)
	if len(entities) > 0 {
		condition += ` AND NOT EXISTS (SELECT 1 FROM scene_entity_relationships excluded
			WHERE excluded.scene_id=` + scene + `.id AND excluded.entity_id IN (` + placeholderList(len(entities)) + `))`
		for _, id := range entities {
			args = append(args, id)
		}
	}
	return condition, args
}

// entityFilterSQL applies the category to performers and studios, and leaves out excluded entities.
func entityFilterSQL(params SearchCatalogParams, kind DiscoveryKind, entity string) (string, []any) {
	condition, args := "", []any{}
	if params.Category != contentcategory.All && (kind == DiscoveryPerformer || kind == DiscoveryStudio) {
		condition, args = entityChoiceSQL(params.Category, "", entity)
	}
	excluded := map[DiscoveryKind][]string{DiscoveryPerformer: params.ExcludePerformerIDs,
		DiscoveryStudio: params.ExcludeStudioIDs, DiscoveryTag: params.ExcludeTagIDs}[kind]
	if len(excluded) > 0 {
		condition += ` AND ` + entity + `.id NOT IN (` + placeholderList(len(excluded)) + `)`
		for _, id := range excluded {
			args = append(args, id)
		}
	}
	return condition, args
}

// discoveryKindArgs are the entity kinds as query arguments, boxed once.
var discoveryKindArgs = map[DiscoveryKind]any{DiscoveryPerformer: DiscoveryPerformer, DiscoveryStudio: DiscoveryStudio,
	DiscoveryTag: DiscoveryTag, DiscoveryGroup: DiscoveryGroup}

type discoveryBranch struct {
	kind  DiscoveryKind
	query string
	args  []any
}

// discoveryBranches selects every requested kind's matches with the columns kind, id, title, subtitle,
// created_at, updated_at, sort_name, description_present and score.
func discoveryBranches(params SearchCatalogParams, match discoveryMatch, shareImages bool) []discoveryBranch {
	selected := make(map[DiscoveryKind]bool, len(params.Kinds))
	for _, kind := range params.Kinds {
		selected[kind] = true
	}
	parts := make([]discoveryBranch, 0, len(params.Kinds))
	// Arguments every kind repeats, boxed once.
	var library any = params.LibraryID
	// add appends a kind's statement: its select list (with a score expression and its arguments
	// first), then its source and conditions.
	add := func(kind DiscoveryKind, columns string, scoreSQL string, scoreArgs []any, source string, values ...any) {
		if !selected[kind] {
			return
		}
		branch := `SELECT ` + columns + `,` + scoreSQL + ` AS score ` + source
		parts = append(parts, discoveryBranch{kind, branch, append(scoreArgs, values...)})
	}
	// like adds a kind's LIKE condition when there is a query.
	like := func(source string, values []any, columns ...string) (string, []any) {
		if match.query == "" {
			return source, values
		}
		condition, conditionArgs := match.likeSQL(columns...)
		return source + ` AND ` + condition, append(values, conditionArgs...)
	}

	// Scenes. A scene's resolved description is its search document's details.
	sceneColumns := `'scene' AS kind,scene.id,scene.title,'' AS subtitle,scene.created_at,scene.updated_at,
		LOWER(scene.title) AS sort_name,`
	sceneDescribed := `EXISTS (SELECT 1 FROM scene_search_documents described WHERE described.scene_id=scene.id
		AND described.details<>'') AS description_present`
	if params.DescriptionState == "any" {
		// Only the description filter reads the column.
		sceneDescribed = `false AS description_present`
	}
	sceneFilter, sceneFilterArgs := sceneFilterSQL(params, "scene")
	sceneMerged := ` AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`
	if match.folded {
		// Descriptions are searched in full searches; a typeahead keeps to names, titles and files.
		fields, descriptions := sceneSearchFields, "document.details"
		if params.PerKindLimit > 0 {
			fields, descriptions = sceneSearchFields[:len(sceneSearchFields)-1], ""
		}
		score, scoreArgs := match.scoreSQL(fields)
		condition, conditionArgs := match.wordsSQL("document.document", descriptions)
		add(DiscoveryScene, sceneColumns+`document.details<>'' AS description_present`, score, scoreArgs,
			`FROM scene_search_documents document
			JOIN scenes scene ON scene.id=document.scene_id WHERE document.library_id=? AND scene.library_id=?`+
				sceneMerged+` AND `+condition+sceneFilter,
			append(append([]any{library, library}, conditionArgs...), sceneFilterArgs...)...)
	} else {
		score, scoreArgs := match.titleScoreSQL("scene.title")
		source, values := like(`FROM scenes scene WHERE scene.library_id=?`+sceneMerged, []any{library}, "scene.title")
		add(DiscoveryScene, sceneColumns+sceneDescribed, score, scoreArgs, source+sceneFilter,
			append(values, sceneFilterArgs...)...)
	}

	// Images and galleries match their title, description and identity key as written.
	// What the viewer blocked is left out of the matches here, and of a blank browse in discoveryBrowsePage.
	blocks := params.blocks()
	score, scoreArgs := match.titleScoreSQL("ci.title")
	source, values := visibleCatalogImages, []any{library}
	if match.query != "" && params.TargetID != "" {
		// One image is read by its ID, which must reach the table.
		source, values = like(source, values, "ci.title", "ci.description", "ci.identity_key")
	} else if match.query != "" {
		condition, conditionArgs := match.imageSQL()
		source, values = matchedCatalogImages(condition), append(values, conditionArgs...)
		if !blocks.Empty() {
			source, values = blocks.allowedMatchesSQL(blockedImages, catalogImageMatches(condition), values)
			source = ` FROM (` + source + `) ci WHERE ` + currentImageVisibilitySQL
		}
	}
	if params.TargetID != "" && !blocks.Empty() {
		hidden, hiddenArgs := blocks.hiddenRowSQL(blockedImages, "ci.id")
		source, values = source+" AND NOT "+hidden, append(values, hiddenArgs...)
	}
	imageSort := "LOWER(ci.title)"
	if shareImages {
		imageSort = "ci.image_name"
		source, values = "FROM visible_images ci", nil
	}
	add(DiscoveryImage, `'image' AS kind,ci.id,ci.title,ci.description AS subtitle,ci.created_at,ci.updated_at,
		`+imageSort+` AS sort_name,(TRIM(ci.description)<>'') AS description_present`, score, scoreArgs, source, values...)
	score, scoreArgs = match.titleScoreSQL("gallery.name")
	source, values = like(`FROM catalog_galleries gallery WHERE gallery.library_id=? AND `+BrowsableGallerySQL,
		[]any{library}, "gallery.name", "gallery.description", "gallery.identity_key")
	if params.TargetID != "" && !blocks.Empty() {
		hidden, hiddenArgs := blocks.hiddenRowSQL(blockedGalleries, "gallery.id")
		source, values = source+" AND NOT "+hidden, append(values, hiddenArgs...)
	} else if match.query != "" && !blocks.Empty() {
		source, values = blocks.allowedMatchesSQL(blockedGalleries,
			`SELECT gallery.id,gallery.name,gallery.description,gallery.created_at,gallery.updated_at `+source, values)
		source = `FROM (` + source + `) gallery`
	}
	gallerySort := "LOWER(gallery.name)"
	if params.Sort == "name" && params.Query == "" && params.TargetID == "" {
		source = `FROM discovery_gallery_names names JOIN catalog_galleries gallery
  ON gallery.id=names.id AND gallery.library_id=names.library_id WHERE names.library_id=? AND ` + BrowsableGallerySQL
		gallerySort = "names.sort_name"
	}
	add(DiscoveryGallery, `'gallery' AS kind,gallery.id,gallery.name AS title,gallery.description AS subtitle,
		gallery.created_at,gallery.updated_at,`+gallerySort+` AS sort_name,
		(TRIM(gallery.description)<>'') AS description_present`, score, scoreArgs, source, values...)

	// Performers, studios, tags and groups.
	for _, kind := range []DiscoveryKind{DiscoveryPerformer, DiscoveryStudio, DiscoveryTag, DiscoveryGroup} {
		columns := `entity.kind,entity.id,entity.name AS title,entity.description AS subtitle,entity.created_at,
			entity.updated_at,entity.name_key AS sort_name,(TRIM(entity.description)<>'') AS description_present`
		statement := ` WHERE entity.library_id=? AND entity.kind=?`
		values := []any{library, discoveryKindArgs[kind]}
		if params.ParentID != "" && params.IncludeDescendants {
			statement += ` AND entity.id IN (WITH RECURSIVE entity_scope(id) AS (
				SELECT id FROM catalog_entities WHERE library_id=? AND id=?
				UNION ALL SELECT child.id FROM catalog_entities child
				JOIN entity_scope parent ON child.parent_id=parent.id WHERE child.library_id=?
			) SELECT id FROM entity_scope)`
			values = append(values, library, params.ParentID, library)
		} else if params.ParentID != "" {
			statement += ` AND entity.id=?`
			values = append(values, params.ParentID)
		}
		filter, filterArgs := entityFilterSQL(params, kind, "entity")
		statement += filter
		values = append(values, filterArgs...)
		switch {
		case match.folded:
			// A name or alias holds every word, or the description holds the query as written.
			score, scoreArgs := match.scoreSQL(entitySearchFields)
			if match.score {
				score = `(` + score + `+CASE WHEN LOWER(entity.description) LIKE ? ESCAPE '!' THEN ` +
					fmt.Sprint(discoveryEntityDescriptionScore) + ` ELSE 0 END)`
				scoreArgs = append(scoreArgs, match.pattern)
			}
			// Aliases are searched from aliasSearchMinimumLength characters, as in the directory.
			document := "names.document"
			if utf8.RuneCountInString(match.phrase) < aliasSearchMinimumLength {
				document = "names.name"
			}
			condition, conditionArgs := match.wordsSQL(document, "")
			add(kind, columns, score, scoreArgs, `FROM catalog_entities entity
				JOIN entity_search_names names ON names.entity_id=entity.id`+statement+
				` AND (`+condition+` OR LOWER(entity.description) LIKE ? ESCAPE '!')`,
				append(append(values, conditionArgs...), match.pattern)...)
		case match.query != "":
			score, scoreArgs := match.titleScoreSQL("entity.name")
			condition, conditionArgs := match.likeSQL("entity.name", "entity.description")
			if match.aliasPattern != "" {
				// A performer, studio, tag or group also matches by an alias, in the same mode, from
				// aliasSearchMinimumLength characters.
				condition = `(` + condition + ` OR entity.id IN (` + aliasMatchSQL + `))`
				conditionArgs = append(conditionArgs, match.aliasPattern, match.aliasPattern)
			}
			add(kind, columns, score, scoreArgs, `FROM catalog_entities entity`+statement+` AND `+condition,
				append(values, conditionArgs...)...)
		default:
			add(kind, columns, `0::bigint`, nil, `FROM catalog_entities entity`+statement, values...)
		}
	}

	// Markers follow their scene's category and exclusions.
	markerFilter, markerFilterArgs := sceneFilterSQL(params, "scene")
	score, scoreArgs = match.titleScoreSQL("marker.title")
	const markerColumns = `'marker' AS kind,marker.id,marker.title,scene.title AS subtitle,marker.created_at,marker.updated_at,
		LOWER(marker.title) AS sort_name,false AS description_present`
	source = `FROM scene_markers marker JOIN scenes scene ON scene.id=marker.scene_id WHERE scene.library_id=?` + markerFilter
	markerValues := append([]any{library}, markerFilterArgs...)
	if match.query == "" {
		add(DiscoveryMarker, markerColumns, score, scoreArgs, source, markerValues...)
	} else {
		// By its own title, then by its scene's: no index serves an OR over two tables.
		own, ownArgs := match.indexedLikeSQL("marker.title")
		scenes, sceneArgs := match.indexedLikeSQL("scene.title")
		add(DiscoveryMarker, markerColumns, score, scoreArgs, source+` AND `+own,
			slices.Concat(markerValues, ownArgs)...)
		add(DiscoveryMarker, markerColumns, score, scoreArgs, source+` AND `+scenes+` AND NOT `+own,
			slices.Concat(markerValues, sceneArgs, ownArgs)...)
	}

	// Files and folders (administrators only). A folder is a gallery, so blocks hide it like one; files are not filtered.
	score, scoreArgs = match.titleScoreSQL("location.relative_path")
	source, values = like(`FROM file_locations location JOIN library_sources source ON source.id=location.source_id
		WHERE location.library_id=?`, []any{library}, "location.relative_path", "source.name")
	add(DiscoveryFile, `'file' AS kind,location.id,location.relative_path AS title,source.name AS subtitle,
		location.created_at,location.updated_at,LOWER(location.relative_path) AS sort_name,false AS description_present`,
		score, scoreArgs, source, values...)
	score, scoreArgs = match.titleScoreSQL("gallery.name")
	source, values = like(`FROM catalog_galleries gallery JOIN scanner_folder_galleries folder ON folder.gallery_id=gallery.id
		JOIN library_sources source ON source.id=folder.source_id WHERE gallery.library_id=?`, []any{library},
		"gallery.name", "source.name", "folder.directory_path")
	folderSource := "source.name"
	if params.TargetID != "" && !blocks.Empty() {
		hidden, hiddenArgs := blocks.hiddenRowSQL(blockedGalleries, "gallery.id")
		source, values = source+" AND NOT "+hidden, append(values, hiddenArgs...)
	} else if match.query != "" && !blocks.Empty() {
		source, values = blocks.allowedMatchesSQL(blockedGalleries,
			`SELECT gallery.id,gallery.name,gallery.created_at,gallery.updated_at,source.name AS source_name `+source, values)
		source, folderSource = `FROM (`+source+`) gallery`, "gallery.source_name"
	}
	add(DiscoveryFolder, `'folder' AS kind,gallery.id,gallery.name AS title,`+folderSource+` AS subtitle,gallery.created_at,
		gallery.updated_at,LOWER(gallery.name) AS sort_name,false AS description_present`, score, scoreArgs, source, values...)
	return parts
}

func discoveryUnion(branches []discoveryBranch, blank bool) (string, []any) {
	parts := make([]string, 0, len(branches))
	var args []any
	for _, b := range branches {
		branch := b.query
		if blank && len(branches) > 1 {
			branch = `SELECT kind::text,id::text,title::text,subtitle::text,created_at,updated_at,
                sort_name::text,description_present,score FROM (` + branch + `) branch`
		}
		parts = append(parts, branch)
		args = append(args, b.args...)
	}
	return strings.Join(parts, " UNION ALL "), args
}
