# Catalog discovery

`GET /api/v1/libraries/{libraryId}/search` searches one logical library and returns a stable cursor,
per-kind totals, and normalized navigation targets. The query is always literal: `%`, `_`, and `!`
are escaped rather than interpreted as SQL wildcards.

| Kind | Searchable fields | Access |
| --- | --- | --- |
| scene | canonical title | user |
| image | title, description, portable identity key | user |
| gallery | name, description, portable identity key | user |
| performer, studio, tag, group | name, description | user |
| marker | marker title, owning scene title | user |
| file | relative path, source name | administrator |
| folder | folder-gallery name, relative directory, source name | administrator |

`qMode` provides literal `contains`, `prefix`, and `equals` matching. `description` distinguishes
`any`, `present`, and `missing`; kinds without descriptions are always missing. `parentId` restricts
performer, studio, tag, or group results to one hierarchy node, and `includeDescendants=true`
expands that node recursively. Mixed physical and logical queries are never available to ordinary
users.

Results sort by normalized name, creation time, or update time in ascending or descending order.
The opaque cursor carries that selected sort value plus kind and Velvet ID, so equal values remain
deterministic. Counts describe the full filtered result set, not only the current page.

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
