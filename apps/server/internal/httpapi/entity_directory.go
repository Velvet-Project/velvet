package httpapi

import (
	"container/list"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The entity directory (performers, studios, tags) is what every client's Home, browse and
// pickers read.
//
// Paging is consistent while the catalog changes. A cacheable query (no name search, no
// free-text attribute filter, not random) is read once per catalog change generation into a
// snapshot: the whole sorted, filtered order as entity IDs, its total and, by name, its letter
// starts. A cursor names the generation and a position in that snapshot, so later pages slice
// the same order even after renames, deletes or count changes; only the page's rows are read
// fresh. When the snapshot is gone (evicted, expired, or a restart), the cursor's page answers 409
// directory_cursor_expired and the client starts again from the first page. A search or attribute
// filter is not cached (the text is the requester's): it pages by keyset within one generation
// and answers 409 once the catalog changed. A random order's keys never change, so it pages by
// keyset across generations.
//
// The cache holds snapshots and first-page bodies (with their ETags), keyed by the generation and
// a length-prefixed encoding of the query; a later page is never cached, so a request's cursor
// cannot add entries. Every entry counts its key, body, ETag, snapshot and a fixed overhead
// against directoryCacheBytes, and at most directoryCacheEntries are kept, least recently used
// first out.
//
// What a viewer blocked (excludeEntityId) is left out of the shared snapshot as its pages, total
// and letters are read, so it is no part of a cache key or a cursor, and nothing is kept per viewer.

const (
	// directorySnapshotTTL keeps a generation's order for a browse session. Rows are read fresh on
	// every page, so only the order can be stale, and a walk keeps its order on purpose.
	directorySnapshotTTL = 15 * time.Minute
	// directoryBodyTTL bounds derived state a first-page body holds that changes without a catalog
	// event: generated artwork readiness and provider claims expiring.
	directoryBodyTTL      = 45 * time.Second
	directoryCacheBytes   = 64 << 20
	directoryCacheEntries = 4096
	// directoryEntryBytes keeps one oversized entry from evicting everything else.
	directoryEntryBytes = 24 << 20
	// directoryEntryOverhead is what an entry costs beyond its strings: list element, map slot,
	// struct and slice headers, conservatively.
	directoryEntryOverhead = 512
)

// errDirectoryCursorExpired is a cursor whose snapshot or generation is gone.
var errDirectoryCursorExpired = errors.New("directory cursor expired")

type directorySnapshot struct {
	ids         []string
	sceneCounts map[string]int64
	letters     []storage.DirectoryLetterIndex
}

func (snapshot *directorySnapshot) size() int {
	size := 64 + len(snapshot.ids)*16
	for _, id := range snapshot.ids {
		size += len(id)
	}
	// A map slot costs its key, value and bucket share; count it twice the payload.
	size += len(snapshot.sceneCounts) * 2 * (16 + 8 + 40)
	size += len(snapshot.letters) * 32
	return size
}

// positions are where the entities with these IDs stand in the order, ascending.
func (snapshot *directorySnapshot) positions(ids []string) []int {
	if len(ids) == 0 {
		return nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	positions := make([]int, 0, len(ids))
	for position, id := range snapshot.ids {
		if wanted[id] {
			positions = append(positions, position)
		}
	}
	return positions
}

// page is up to limit IDs (all without one) from start on, without those at the blocked positions, and where the
// next page starts: the end of the order when only blocked ones follow.
func (snapshot *directorySnapshot) page(start, limit int, blocked []int) ([]string, int) {
	end := min(start, len(snapshot.ids))
	next, _ := slices.BinarySearch(blocked, end)
	ids := []string{}
	for ; end < len(snapshot.ids); end++ {
		if next < len(blocked) && blocked[next] == end {
			next++
			continue
		}
		if limit > 0 && len(ids) == limit {
			break
		}
		ids = append(ids, snapshot.ids[end])
	}
	return ids, end
}

type directoryCacheEntry struct {
	key      string
	expires  time.Time
	size     int
	body     []byte
	etag     string
	snapshot *directorySnapshot
	// needs is the snapshot key a first-page body's cursor walks: the body is served only while
	// that snapshot is held, and serving it keeps the snapshot fresh too.
	needs string
	// oversized marks an order too large to keep as a snapshot: its walks page by keyset, and the
	// order is not read again for this generation and query.
	oversized bool
}

type catalogEntityDirectoryCache struct {
	mu       sync.Mutex
	entries  map[string]*list.Element
	order    list.List // front: most recently used
	bytes    int
	building map[string]*directoryBuild
	// reserved is what snapshot builds in flight hold: directoryEntryBytes each, the most a kept
	// snapshot can be. It counts against directoryCacheBytes with the entries, and a build waits
	// (on room) until its reservation fits, so builds cannot together exceed the bound.
	reserved int
	room     *sync.Cond
}

// directoryBuild is one snapshot build that concurrent first-page reads share.
type directoryBuild struct {
	done     chan struct{}
	snapshot *directorySnapshot
	stored   bool
	err      error
}

func (cache *catalogEntityDirectoryCache) get(key string, now time.Time) (directoryCacheEntry, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	element, ok := cache.entries[key]
	if !ok {
		return directoryCacheEntry{}, false
	}
	entry := element.Value.(*directoryCacheEntry)
	if !now.Before(entry.expires) {
		cache.removeLocked(element)
		return directoryCacheEntry{}, false
	}
	cache.order.MoveToFront(element)
	return *entry, true
}

// put stores entry for ttl and reports whether it was kept: an entry over directoryEntryBytes is not.
func (cache *catalogEntityDirectoryCache) put(entry directoryCacheEntry, ttl time.Duration, now time.Time) bool {
	entry.size = directoryEntryOverhead + 2*len(entry.key) + len(entry.body) + len(entry.etag) + len(entry.needs)
	if entry.snapshot != nil {
		entry.size += entry.snapshot.size()
	}
	if entry.size > directoryEntryBytes {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.entries == nil {
		cache.entries = map[string]*list.Element{}
	}
	if element, ok := cache.entries[entry.key]; ok {
		cache.removeLocked(element)
	}
	entry.expires = now.Add(ttl)
	cache.entries[entry.key] = cache.order.PushFront(&entry)
	cache.bytes += entry.size
	cache.evictLocked()
	return true
}

// evictLocked drops least recently used entries until entries and reservations fit the bounds.
func (cache *catalogEntityDirectoryCache) evictLocked() {
	for cache.order.Len() > 0 && (cache.bytes+cache.reserved > directoryCacheBytes || len(cache.entries) > directoryCacheEntries) {
		cache.removeLocked(cache.order.Back())
	}
}

// body returns a cached first-page body, unless the snapshot its cursor walks is gone: then the
// body is dropped, so the page is read again and the snapshot rebuilt.
func (cache *catalogEntityDirectoryCache) body(key string, now time.Time) (directoryCacheEntry, bool) {
	entry, ok := cache.get(key, now)
	if !ok || entry.needs == "" {
		return entry, ok
	}
	if snapshot, held := cache.get(entry.needs, now); held && snapshot.snapshot != nil {
		return entry, true
	}
	cache.mu.Lock()
	if element, present := cache.entries[key]; present {
		cache.removeLocked(element)
	}
	cache.mu.Unlock()
	return directoryCacheEntry{}, false
}

func (cache *catalogEntityDirectoryCache) removeLocked(element *list.Element) {
	entry := element.Value.(*directoryCacheEntry)
	cache.order.Remove(element)
	delete(cache.entries, entry.key)
	cache.bytes -= entry.size
}

// snapshot returns the cached snapshot for key, building it once for concurrent callers, and
// whether it is kept (a later page can walk it). An order too large to keep is built once and
// not kept: a small marker says so for the snapshot's life, and the caller pages by keyset.
func (cache *catalogEntityDirectoryCache) snapshot(key string, now time.Time,
	build func() (*directorySnapshot, error)) (*directorySnapshot, bool, error) {
	if entry, ok := cache.get(key, now); ok && (entry.snapshot != nil || entry.oversized) {
		return entry.snapshot, entry.snapshot != nil, nil
	}
	cache.mu.Lock()
	if cache.building == nil {
		cache.building = map[string]*directoryBuild{}
	}
	if pending, ok := cache.building[key]; ok {
		cache.mu.Unlock()
		<-pending.done
		return pending.snapshot, pending.stored, pending.err
	}
	pending := &directoryBuild{done: make(chan struct{})}
	cache.building[key] = pending
	// Reserve the build's memory before it runs, waiting while other builds hold the bound;
	// cached entries make way, reservations do not.
	if cache.room == nil {
		cache.room = sync.NewCond(&cache.mu)
	}
	for cache.reserved+directoryEntryBytes > directoryCacheBytes {
		cache.room.Wait()
	}
	cache.reserved += directoryEntryBytes
	cache.evictLocked()
	cache.mu.Unlock()
	pending.snapshot, pending.err = build()
	cache.mu.Lock()
	cache.reserved -= directoryEntryBytes
	cache.room.Broadcast()
	cache.mu.Unlock()
	if pending.err == nil {
		pending.stored = cache.put(directoryCacheEntry{key: key, snapshot: pending.snapshot}, directorySnapshotTTL, now)
		if !pending.stored {
			cache.put(directoryCacheEntry{key: key, oversized: true}, directorySnapshotTTL, now)
		}
	}
	cache.mu.Lock()
	delete(cache.building, key)
	cache.mu.Unlock()
	close(pending.done)
	return pending.snapshot, pending.stored, pending.err
}

// stats are the cache's counted bytes and entries, and the bytes its entries really hold (tests).
func (cache *catalogEntityDirectoryCache) stats() (counted, entries, held int) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for _, element := range cache.entries {
		entry := element.Value.(*directoryCacheEntry)
		held += len(entry.key) + len(entry.body) + len(entry.etag)
		if entry.snapshot != nil {
			for _, id := range entry.snapshot.ids {
				held += len(id)
			}
		}
	}
	return cache.bytes + cache.reserved, len(cache.entries), held
}

// keys lists the cached keys (tests).
func (cache *catalogEntityDirectoryCache) keys() []string {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	keys := make([]string, 0, len(cache.entries))
	for key := range cache.entries {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// clear drops every entry, as eviction or a restart does (tests).
func (cache *catalogEntityDirectoryCache) clear() {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.entries, cache.bytes = nil, 0
	cache.order.Init()
}

// directoryShape is what a directory read answers with.
type directoryShape string

const (
	directoryFull    directoryShape = "full"
	directorySummary directoryShape = "summary"
	directoryLetters directoryShape = "letters"
)

// entityDirectoryQuery is a validated directory request.
type entityDirectoryQuery struct {
	libraryID string
	kind      storage.CatalogEntityKind
	filters   storage.EntityDirectoryFilters
	shape     directoryShape
	cursor    *entityDirectoryCursor
	// blocked are the entities the viewer blocked, with what those were merged into.
	blocked []string
}

// maxBlockedEntities is how many entities one read leaves out, as many as the scene list takes of a type.
const maxBlockedEntities = 50

// canonicalEncoder writes each field as <length>:<value>, so no value can run into the next.
type canonicalEncoder struct{ builder strings.Builder }

func (encoder *canonicalEncoder) field(value string) {
	encoder.builder.WriteString(strconv.Itoa(len(value)))
	encoder.builder.WriteByte(':')
	encoder.builder.WriteString(value)
}

func (encoder *canonicalEncoder) list(values []string) {
	normalized := make([]string, len(values))
	for index, value := range values {
		normalized[index] = strings.ToLower(strings.TrimSpace(value))
	}
	slices.Sort(normalized)
	encoder.field(strconv.Itoa(len(normalized)))
	for _, value := range normalized {
		encoder.field(value)
	}
}

// canonical is every field that selects or orders the directory (not paging, row shape or what the
// viewer blocked), in a fixed order: the snapshot's identity and what a cursor is bound to. It includes the search text
// and the random seed; requests with either are never cached.
func (query entityDirectoryQuery) canonical() string {
	filters := query.filters
	var encoder canonicalEncoder
	organized := ""
	if filters.Organized != nil {
		organized = strconv.FormatBool(*filters.Organized)
	}
	for _, value := range []string{"v2", query.libraryID, string(query.kind), filters.Sort, filters.Direction,
		filters.Video, string(filters.Category), strconv.FormatBool(filters.ActiveOnly), organized, filters.Parent,
		strings.ToLower(strings.TrimSpace(filters.Query)), filters.Seed} {
		encoder.field(value)
	}
	for _, values := range [][]string{filters.Gender, filters.Country, filters.Ethnicity, filters.EyeColor, filters.HairColor} {
		encoder.list(values)
	}
	return encoder.builder.String()
}

// cacheable: no search text and no free-text attribute filter (what a requester types is never a
// cache key), and not random (its seed is new on every first page, and its keys never change).
func (query entityDirectoryQuery) cacheable() bool {
	filters := query.filters
	return strings.TrimSpace(filters.Query) == "" && filters.Sort != "random" &&
		len(filters.Gender)+len(filters.Country)+len(filters.Ethnicity)+len(filters.EyeColor)+len(filters.HairColor) == 0
}

func (query entityDirectoryQuery) binding() string {
	digest := sha256.Sum256([]byte(query.canonical()))
	return hex.EncodeToString(digest[:12])
}

func snapshotKey(query entityDirectoryQuery, generation int64) string {
	return "snapshot\x00" + strconv.FormatInt(generation, 10) + "\x00" + query.binding()
}

func firstPageKey(query entityDirectoryQuery, generation int64) string {
	return "page\x00" + strconv.FormatInt(generation, 10) + "\x00" + query.binding() + "\x00" + string(query.shape) +
		"\x00" + strconv.Itoa(query.filters.Limit)
}

// entityDirectoryCursor is the opaque cursor clients pass back.
type entityDirectoryCursor struct {
	Version    int   `json:"v"`
	Generation int64 `json:"g"`
	// Mode is "s" (a position in the generation's snapshot) or "k" (a keyset position).
	Mode      string `json:"m"`
	Position  int    `json:"p,omitempty"`
	SortValue string `json:"s,omitempty"`
	NameKey   string `json:"n,omitempty"`
	ID        string `json:"i,omitempty"`
	Seed      string `json:"r,omitempty"`
	// Rank is a search's match rank at the cursor: 0 a name match, 1 an alias match.
	Rank  int    `json:"k,omitempty"`
	Query string `json:"b"`
}

func (query entityDirectoryQuery) encodeCursor(cursor entityDirectoryCursor) string {
	cursor.Version, cursor.Seed, cursor.Query = 2, query.filters.Seed, query.binding()
	payload, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(payload)
}

// decodeCursor reads raw and checks it continues this request; its seed comes from the cursor.
func (query *entityDirectoryQuery) decodeCursor(raw string) bool {
	if len(raw) > 2048 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return false
	}
	var cursor entityDirectoryCursor
	if json.Unmarshal(payload, &cursor) != nil || cursor.Version != 2 || cursor.Generation < 0 {
		return false
	}
	query.filters.Seed = cursor.Seed
	if cursor.Query != query.binding() {
		return false
	}
	switch cursor.Mode {
	case "s":
		if !query.cacheable() || cursor.Position < 0 {
			return false
		}
	case "k":
		// A cacheable query's walk pages by keyset too when its order is too large to keep.
		if cursor.ID == "" {
			return false
		}
		if cursor.Rank < 0 || cursor.Rank > 1 {
			return false
		}
		query.filters.After = &storage.EntityDirectoryCursor{SortValue: cursor.SortValue, NameKey: cursor.NameKey, ID: cursor.ID,
			Rank: cursor.Rank}
	default:
		return false
	}
	query.cursor = &cursor
	return true
}

// catalogEntitySummaryResponse is a summary directory row: what a Home row, browse tile or
// picker shows.
type catalogEntitySummaryResponse struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	SceneCount int64  `json:"sceneCount"`
	ArtworkURL string `json:"artworkUrl"`
	// ArtworkTone is the logo's tone, as on a catalog entity.
	ArtworkTone string `json:"artworkTone,omitempty"`
	// MarkURL and MarkTone are a studio's square mark, as on a
	// catalog entity.
	MarkURL  string `json:"markUrl,omitempty"`
	MarkTone string `json:"markTone,omitempty"`
	// MatchedAlias is set only on a search's alias match.
	MatchedAlias string `json:"matchedAlias,omitempty"`
}

func mapCatalogEntitySummaries(values []storage.CatalogEntity) []catalogEntitySummaryResponse {
	result := make([]catalogEntitySummaryResponse, len(values))
	for index, value := range values {
		full := toCatalogEntityResponse(value)
		result[index] = catalogEntitySummaryResponse{ID: full.ID, Name: full.Name, SceneCount: full.SceneCount,
			ArtworkURL: full.ArtworkURL, ArtworkTone: full.ArtworkTone, MarkURL: full.MarkURL, MarkTone: full.MarkTone,
			MatchedAlias: full.MatchedAlias}
	}
	return result
}

func (handler *Handler) parseEntityDirectoryQuery(response http.ResponseWriter, request *http.Request, shape directoryShape) (entityDirectoryQuery, bool) {
	invalid := func(message string) (entityDirectoryQuery, bool) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", message)
		return entityDirectoryQuery{}, false
	}
	const notValid = "The catalog directory request is not valid."
	libraryID := request.PathValue("libraryId")
	values := request.URL.Query()
	kind := storage.CatalogEntityKind(values.Get("kind"))
	if libraryID == "" || (kind != storage.CatalogEntityPerformer && kind != storage.CatalogEntityStudio && kind != storage.CatalogEntityTag) {
		return invalid(notValid)
	}
	filters := storage.EntityDirectoryFilters{
		Gender: values["gender"], Country: values["country"], Ethnicity: values["ethnicity"],
		EyeColor: values["eyeColor"], HairColor: values["hairColor"], ActiveOnly: values.Get("activeOnly") == "true",
		Sort: values.Get("sort"), Direction: values.Get("direction"), Video: strings.TrimSpace(values.Get("video")),
		Query: strings.TrimSpace(values.Get("q")), Parent: values.Get("parent"),
	}
	if filters.Parent != "" && (kind != storage.CatalogEntityStudio || (filters.Parent != "top" && filters.Parent != "subsidiary")) {
		return invalid(notValid)
	}
	if filters.Video != "" && filters.Video != "vr" && filters.Video != "flat" {
		return invalid(notValid)
	}
	if raw := strings.TrimSpace(values.Get("organization")); raw != "" {
		organized, ok := handler.parseOrganizationFilter(response, request, raw, notValid)
		if !ok {
			return entityDirectoryQuery{}, false
		}
		filters.Organized = &organized
	}
	if raw := values.Get("activeOnly"); raw != "" && raw != "true" && raw != "false" {
		return invalid(notValid)
	}
	category, ok := parseContentCategory(response, request, values, notValid)
	if !ok {
		return entityDirectoryQuery{}, false
	}
	if category != contentcategory.All && kind == storage.CatalogEntityTag {
		return invalid("The content category filters performers and studios only.")
	}
	filters.Category = category
	// A limit keeps the first entities of the sorted, filtered directory; total stays the
	// number the filters keep, so a client can tell there are more.
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > storage.MaxEntityDirectoryLimit {
			return invalid(notValid)
		}
		filters.Limit = limit
	}
	if len([]rune(filters.Query)) > storage.MaxEntityDirectoryQueryLength {
		return invalid(notValid)
	}
	if filters.Sort == "" {
		filters.Sort = "name"
	}
	if filters.Direction == "" {
		filters.Direction = "asc"
	}
	if filters.Sort == "random" {
		filters.Direction = "asc"
	}
	if len(values["excludeEntityId"]) > maxBlockedEntities {
		return invalid("The catalog directory request is not valid: excludeEntityId takes at most " +
			strconv.Itoa(maxBlockedEntities) + " values.")
	}
	query := entityDirectoryQuery{libraryID: libraryID, kind: kind, filters: filters, shape: shape,
		blocked: lowerIDs(values["excludeEntityId"])}
	if shape == directoryLetters && (filters.Sort != "name" || filters.Limit != 0 || values.Get("cursor") != "") {
		return invalid("The letter index reads the directory by name, without limit or cursor.")
	}
	if raw := strings.TrimSpace(values.Get("cursor")); raw != "" {
		if filters.Limit == 0 || !query.decodeCursor(raw) {
			return invalid("The catalog directory cursor is not valid for this request.")
		}
	} else if filters.Sort == "random" && filters.Limit > 0 {
		// A limited random read starts a seeded walk its next cursor continues.
		var seed [16]byte
		if _, err := rand.Read(seed[:]); err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error",
				"The catalog directory could not be read.")
			return entityDirectoryQuery{}, false
		}
		query.filters.Seed = hex.EncodeToString(seed[:])
	}
	return query, true
}

func (handler *Handler) listCatalogEntityDirectory(response http.ResponseWriter, request *http.Request) {
	handler.serveCatalogEntityDirectory(response, request, directoryFull)
}

// listCatalogEntityDirectorySummary is the same directory with summary rows, on its own path so
// generated SDKs type it without changing the full directory's method.
func (handler *Handler) listCatalogEntityDirectorySummary(response http.ResponseWriter, request *http.Request) {
	handler.serveCatalogEntityDirectory(response, request, directorySummary)
}

// listCatalogEntityDirectoryLetters answers where each letter starts in the directory read by
// name with the same filters, as cursors, for an A-Z index.
func (handler *Handler) listCatalogEntityDirectoryLetters(response http.ResponseWriter, request *http.Request) {
	handler.serveCatalogEntityDirectory(response, request, directoryLetters)
}

func (handler *Handler) serveCatalogEntityDirectory(response http.ResponseWriter, request *http.Request, shape directoryShape) {
	if !handler.requireCatalog(response, request, CommandReadCatalogScene) {
		return
	}
	query, ok := handler.parseEntityDirectoryQuery(response, request, shape)
	if !ok {
		return
	}
	// Read the generation before the directory so a mutation committed mid-read can only leave an
	// entry under an already superseded generation, never a stale entry under the current one.
	generation, err := handler.catalogEntities.CatalogChangeGeneration(request.Context())
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	if len(query.blocked) > 0 {
		if query.blocked, err = handler.catalogEntities.FollowedCatalogEntityIDs(request.Context(), query.blocked); err != nil {
			handler.writeCatalogEntityError(response, request, err)
			return
		}
	}
	firstPage := query.cacheable() && query.cursor == nil && shape != directoryLetters && len(query.blocked) == 0
	if firstPage {
		if entry, ok := handler.entityDirectory.body(firstPageKey(query, generation), time.Now()); ok {
			writeEntityDirectoryBody(response, request, entry.etag, entry.body)
			return
		}
	}
	body, needs, err := handler.readCatalogEntityDirectory(request, query, generation)
	if errors.Is(err, errDirectoryCursorExpired) {
		writeAPIError(response, request, http.StatusConflict, "directory_cursor_expired",
			"The directory changed since this page's cursor was read; read it again from the first page.")
		return
	}
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	// Under a category or VR choice, a library whose content categories are still being sorted
	// says so: the page can lack performers or studios not yet sorted into
	// the choice. Such a page is not cached, so the flag never outlives the work.
	pending := false
	if shape != directoryLetters {
		if pending, err = handler.catalogEntities.DirectoryChoicePending(request.Context(), query.libraryID,
			query.kind, query.filters); err != nil {
			handler.writeCatalogEntityError(response, request, err)
			return
		}
		if pending {
			body["contentCategoriesPending"] = true
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The catalog directory could not be read.")
		return
	}
	encoded = append(encoded, '\n')
	digest := sha256.Sum256(encoded)
	// The generation names the catalog state; the digest also covers what changes without a
	// catalog event (artwork readiness, expiring claims), so an unchanged ETag is always an
	// unchanged body.
	etag := `"` + strconv.FormatInt(generation, 10) + "-" + hex.EncodeToString(digest[:12]) + `"`
	if firstPage && !pending {
		handler.entityDirectory.put(directoryCacheEntry{key: firstPageKey(query, generation), body: encoded, etag: etag,
			needs: needs}, directoryBodyTTL, time.Now())
	}
	writeEntityDirectoryBody(response, request, etag, encoded)
}

func (handler *Handler) directorySnapshot(request *http.Request, query entityDirectoryQuery, generation int64) (*directorySnapshot, bool, error) {
	return handler.entityDirectory.snapshot(snapshotKey(query, generation), time.Now(), func() (*directorySnapshot, error) {
		order, err := handler.catalogEntities.ListCatalogEntityDirectoryOrder(request.Context(), query.libraryID, query.kind, query.filters)
		if err != nil {
			return nil, err
		}
		return &directorySnapshot{ids: order.IDs, sceneCounts: order.SceneCounts, letters: order.LetterStarts}, nil
	})
}

// readCatalogEntityDirectory answers a page, and the snapshot key its next cursor walks ("" when
// it walks none): a snapshot for a query that can keep one, keyset otherwise and for an order too
// large to keep.
func (handler *Handler) readCatalogEntityDirectory(request *http.Request, query entityDirectoryQuery, generation int64) (map[string]any, string, error) {
	if query.cacheable() && (query.cursor == nil || query.cursor.Mode == "s") {
		return handler.readDirectorySnapshotPage(request, query, generation)
	}
	body, err := handler.readDirectoryKeysetPage(request, query, generation)
	return body, "", err
}

// readDirectorySnapshotPage answers from the snapshot: the current generation's for a first page
// or the letter index, the cursor's generation for a later page (409 when it is gone).
func (handler *Handler) readDirectorySnapshotPage(request *http.Request, query entityDirectoryQuery, generation int64) (map[string]any, string, error) {
	snapshotGeneration, start := generation, 0
	var snapshot *directorySnapshot
	if query.cursor != nil {
		snapshotGeneration, start = query.cursor.Generation, query.cursor.Position
		entry, ok := handler.entityDirectory.get(snapshotKey(query, snapshotGeneration), time.Now())
		if !ok || entry.snapshot == nil {
			return nil, "", errDirectoryCursorExpired
		}
		snapshot = entry.snapshot
	} else {
		built, stored, err := handler.directorySnapshot(request, query, generation)
		if err != nil {
			return nil, "", err
		}
		if !stored {
			// Too large to keep: no snapshot cursor can be honored, so this walk pages by keyset,
			// which continues while the catalog is unchanged and answers 409 after a change.
			body, err := handler.readDirectoryKeysetPage(request, query, generation)
			return body, "", err
		}
		snapshot = built
	}
	blocked := snapshot.positions(query.blocked)
	total := len(snapshot.ids) - len(blocked)
	if query.shape == directoryLetters {
		letters := make([]map[string]string, 0, len(snapshot.letters))
		for index, start := range snapshot.letters {
			end := len(snapshot.ids)
			if index+1 < len(snapshot.letters) {
				end = snapshot.letters[index+1].Index
			}
			before, _ := slices.BinarySearch(blocked, start.Index)
			through, _ := slices.BinarySearch(blocked, end)
			if through-before == end-start.Index {
				continue // every entity under this letter is blocked
			}
			letter := map[string]string{"letter": start.Letter}
			if start.Index > before {
				letter["cursor"] = query.encodeCursor(entityDirectoryCursor{Generation: snapshotGeneration, Mode: "s", Position: start.Index})
			}
			letters = append(letters, letter)
		}
		return map[string]any{"letters": letters}, "", nil
	}
	ids, end := snapshot.page(start, query.filters.Limit, blocked)
	entities := []storage.CatalogEntity{}
	for from := 0; from < len(ids); from += storage.MaxEntityDirectoryLimit {
		to := min(from+storage.MaxEntityDirectoryLimit, len(ids))
		rows, err := handler.catalogEntities.CatalogEntityDirectoryRows(request.Context(), query.libraryID,
			ids[from:to], snapshot.sceneCounts)
		if err != nil {
			return nil, "", err
		}
		entities = append(entities, rows...)
	}
	body := map[string]any{"total": total}
	if query.shape == directorySummary {
		body["items"] = mapCatalogEntitySummaries(entities)
	} else {
		body["items"] = mapCatalogEntities(entities)
	}
	needs := ""
	if query.filters.Limit > 0 && end < len(snapshot.ids) {
		body["nextCursor"] = query.encodeCursor(entityDirectoryCursor{Generation: snapshotGeneration, Mode: "s", Position: end})
		needs = snapshotKey(query, snapshotGeneration)
	}
	return body, needs, nil
}

// readDirectoryKeysetPage answers a search, an attribute filter or a random order by keyset: a
// later page continues only within the generation it started in, except random, whose keys never
// change.
func (handler *Handler) readDirectoryKeysetPage(request *http.Request, query entityDirectoryQuery, generation int64) (map[string]any, error) {
	if query.cursor != nil && query.filters.Sort != "random" && query.cursor.Generation != generation {
		return nil, errDirectoryCursorExpired
	}
	query.filters.ExcludeIDs = query.blocked
	if query.shape == directoryLetters {
		starts, err := handler.catalogEntities.ListCatalogEntityDirectoryLetters(request.Context(), query.libraryID, query.kind, query.filters)
		if err != nil {
			return nil, err
		}
		letters := make([]map[string]string, 0, len(starts))
		for _, start := range starts {
			letter := map[string]string{"letter": start.Letter}
			if start.After != nil {
				letter["cursor"] = query.encodeCursor(entityDirectoryCursor{Generation: generation, Mode: "k",
					SortValue: start.After.SortValue, NameKey: start.After.NameKey, ID: start.After.ID})
			}
			letters = append(letters, letter)
		}
		return map[string]any{"letters": letters}, nil
	}
	page, err := handler.catalogEntities.ListCatalogEntityDirectoryPage(request.Context(), query.libraryID, query.kind, query.filters)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"total": page.Total}
	if query.shape == directorySummary {
		body["items"] = mapCatalogEntitySummaries(page.Items)
	} else {
		body["items"] = mapCatalogEntities(page.Items)
	}
	if page.Next != nil {
		body["nextCursor"] = query.encodeCursor(entityDirectoryCursor{Generation: generation, Mode: "k",
			SortValue: page.Next.SortValue, NameKey: page.Next.NameKey, ID: page.Next.ID, Rank: page.Next.Rank})
	}
	return body, nil
}

// writeEntityDirectoryBody answers with the body, or 304 when the client already holds it.
// private, no-cache: a client keeps it and revalidates every time; no shared cache keeps it, and
// Vary: Authorization keeps one that ignores private from serving it to another caller.
func writeEntityDirectoryBody(response http.ResponseWriter, request *http.Request, etag string, body []byte) {
	header := response.Header()
	header.Set("ETag", etag)
	header.Set("Cache-Control", "private, no-cache")
	header.Set("Vary", "Authorization")
	if match := request.Header.Get("If-None-Match"); match != "" && etagMatches(match, etag) {
		response.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", "application/json; charset=utf-8")
	response.WriteHeader(http.StatusOK)
	_, _ = response.Write(body)
}
