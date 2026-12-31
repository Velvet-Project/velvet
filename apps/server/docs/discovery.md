# Catalog discovery

`GET /api/v1/libraries/{libraryId}/search` searches one logical library and returns a stable cursor,
per-kind totals, and normalized navigation targets. The query is always literal: `%`, `_`, and `!`
are escaped rather than interpreted as SQL wildcards.

| Kind | Searchable fields | Access |
| --- | --- | --- |
| scene | title, performer names and aliases, studio, tags, studio code, file name | user |
| image | title, description, portable identity key | user |
| gallery | name, description, portable identity key | user |
| performer, studio, tag, group | name, aliases, description | user |
| marker | marker title, owning scene title | user |
| file | relative path, source name | administrator |
| folder | folder-gallery name, relative directory, source name | administrator |

In `contains` mode (the default), case and accents are ignored and each word may match a different
field. Scenes and entities read search documents that triggers keep current on every write, merge,
and rename. Words of one or two letters match at a word start. With PostgreSQL's `pg_trgm`, which a
database owner can install (Core tries at startup), a word of four or more letters that no known
word starts with also matches its closest known words, below exact matches. Without `pg_trgm`, the
server logs why once and matching stays substring-only.

With `pg_trgm`, Core also builds trigram indexes on image titles, descriptions and identity keys, and on
marker and scene titles, in the background after startup. They change how fast a search is, never what it
finds: until they are ready, and for words of one or two letters, a search reads those tables in full, once
by relevance and twice in another order. SHA-256 identity keys are left out, so a query of only hex digits
reads the images table too.

The web search page waits for two characters while typing. Enter and direct
links still search for one character. A single Han character, Japanese kana
or complete Hangul syllable starts a search immediately.

For image matches, search reads the browser's membership and pending changes
in one database snapshot. It rechecks affected images against the live visibility
rules. A pending reset, missing membership data or more than 4,096 relevant
changes or affected images makes it check all matches against the live rules.

`qMode` `prefix` and `equals` keep the literal per-column matching. `description` distinguishes
`any`, `present`, and `missing`; kinds without descriptions are always missing. `parentId` restricts
performer, studio, tag, or group results to one hierarchy node, and `includeDescendants=true`
expands that node recursively. Mixed physical and logical queries are never available to ordinary
users.

With a query, results sort by `relevance` unless another sort is asked for: an exact field match,
then a prefix, a word start, a substring, and a corrected word, with the title, performers, and
code weighted above the studio, tags, and file name. Otherwise they sort by normalized name,
creation time, or update time. The opaque cursor carries the sort value (and score) plus kind and
Velvet ID, so equal values remain deterministic. Counts describe the full filtered result set;
under relevance they come from the same statement as the page. `perKindLimit` keeps each kind's
best few, for a typeahead. `category` and the `exclude*` lists apply a viewer's content category
and blocked scenes, performers, studios, and tags as the scene list does.

A write queues the documents it changes, and Core refreshes them within about a second. A search first
refreshes what is queued itself, so it finds an edit made just before it, when at most 2,000 rows are queued
and the refresh takes at most half a second in all. Otherwise it searches the documents as they are, and new
or changed text is found once the background refresh reaches it. Renaming a performer, studio or tag
queues one row first and then every scene linked to it, so right after such a rename the first search can
miss some of those scenes. Old documents only change which words match, the order of results, and which
scenes `description` considers present or missing: names, access, categories and blocked items are always
read live.

Each result also carries optional card fields, read the way the scene and entity lists read the same
row, so a client can draw a result without one request per hit:

| Field | Kinds | Meaning |
| --- | --- | --- |
| `artworkUrl` | scene, performer, studio, tag, group | The list's ready cover, portrait, logo or gallery image URL |
| `gender`, `sceneCount` | performer | Resolved gender (override, else best provider claim) and scene count |
| `previewUrl` | scene | A ready flat preview clip; absent for one cut from a stereo-packed source |
| `studioName`, `releaseDate` | scene | First studio and resolved release date |

Each field is absent when unknown. `artworkUrl` and `previewUrl` are also absent when the effective
client policy forbids images. Cards add a fixed number of batched reads per kind, never one per
result (`BenchmarkCatalogSearchPage`).

`GET /api/v1/libraries/{libraryId}/statistics` is administrator-only. Logical totals distinguish
scenes, editions, presentations, and renditions. Physical totals distinguish unique regular/archive-member
blobs, all regular/archive-member locations, available locations, and available bytes. Available bytes
measure actual source files; archive members are not added again because their bytes already live inside
the counted archive.

Saved and default views are client state. Velvet Core intentionally has no saved-view or
personalization table. A client may persist a versioned view locally; cross-device synchronization
belongs to a separately installed and explicitly enabled user-data plugin.

## Blocks on images and galleries

The image and gallery lists, the single image and gallery reads, and search take the scene list's four
`exclude*` lists, with the same bounds: 200 scenes, and 50 performers, studios and tags each. A gallery is
hidden when it, or one of its scenes, is blocked or linked to a blocked performer, studio or tag. An image is
hidden when it is linked to one, or is in any hidden gallery, also when it is seen from another one. Pages stay
full and totals exact. A gallery's cover and item count follow the images that are left. One without any stays,
with none. A hidden image or gallery read by its ID answers 404. An administrator's `folder` results are galleries and
follow the same rule. `file` results are not filtered.

This is a display filter for the viewer who sends the lists, not an access rule: Core does not store them, a
request without them returns everything, and image files stay reachable by their address. To edit a gallery, load
it without them, because an update replaces all its items. A performer without a portrait of their own can still
be shown with one borrowed from a gallery that is hidden.

## Blocks on the directories

The performer, studio and tag directory, its summary and its letters take `excludeEntityId`, at most 50. They leave
out these entities and the ones they were merged into, from the pages, the total and the letters. Scene counts
still count every scene. The sorted order Core keeps per catalog state is shared by everyone: what one viewer
blocked is left out as a page is read, so it is no part of a cache key or a cursor.
