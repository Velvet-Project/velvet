# Recommendations

Velvet retrieves bounded, explainable catalog candidates in Core and ranks personal suggestions in
the browser. You can use catalog recommendations without enabling personal storage. The current
catalog algorithm is `catalog-v1`, or `catalog-v2` for a scene's related scenes, exposed through API `v1`; its scores are deterministic heuristics,
not probabilities or a trained model.

## Catalog API

You need catalog-read access: an OIDC `user` or `admin`, or a device token with `catalog:read`.
Use a library, and a scene or performer in it, that the caller can read.

| Request | Result |
| --- | --- |
| `GET /api/v1/libraries/{libraryId}/recommendations` | Recent and seeded exploration candidates |
| `GET /api/v1/libraries/{libraryId}/account-recommendations` | Opted-in account favorites plus catalog candidates; unavailable without an authorized personal provider |
| `GET /api/v1/libraries/{libraryId}/scenes/{sceneId}/recommendations` | Related scenes, filled up with recent ones |
| `GET /api/v1/libraries/{libraryId}/entities/{entityId}/recommendations` | Scenes related to a performer, without the performer's own scenes and without fallback |
| `GET /api/v1/admin/recommendations/diagnostics` | Administrator-only process counters |

All candidate endpoints accept `seed` (up to 64 characters, default `catalog`), `video` (`vr` or
`flat`, omitted for both), `limit` (1–100, default 60), and an opaque `cursor` (up to 2,048
characters). The library, account and performer operations also accept `category` (`straight`,
`gay` or `trans`; see [Content category](#content-category)); related scenes do not. Use a nonpersonal seed and keep it stable while paging. A new seed changes exploration;
it does not request a different personal profile.

For example, after setting `VELVET_URL`, `VELVET_TOKEN`, `LIBRARY_ID`, and `SCENE_ID` for your
installation:

```sh
curl --fail-with-body --get \
  -H "Authorization: Bearer ${VELVET_TOKEN}" \
  -H 'Velvet-API-Version: v1' \
  --data-urlencode 'seed=discovery-session-1' \
  --data-urlencode 'limit=24' \
  "${VELVET_URL}/api/v1/libraries/${LIBRARY_ID}/recommendations"

curl --fail-with-body --get \
  -H "Authorization: Bearer ${VELVET_TOKEN}" \
  -H 'Velvet-API-Version: v1' \
  --data-urlencode 'seed=discovery-session-1' \
  --data-urlencode 'limit=12' \
  "${VELVET_URL}/api/v1/libraries/${LIBRARY_ID}/scenes/${SCENE_ID}/recommendations"
```

Each response contains `items`, `nextCursor`, `revision`, `algorithmVersion`, and `diagnostics`.
Each item has a canonical `scene`, heuristic `score`, structured `reasons`, and contributing
`sources` (`recent`, `related`, `favorites`, or `exploration`). Reasons use `shared_performers`, `shared_studios`,
`shared_tags`, `favorite_entities`, `recently_added`, or `discovery`; shared reasons include the matching entity IDs and
names. Render the explanation that accompanies the candidate rather than inferring it from its
position in the list. Diversity can put a lower-scoring item before a higher-scoring one.

To fetch another page, pass `nextCursor` with the same library, scene or performer context, seed,
video filter and category. Stop when `nextCursor` is `null`. The cursor binds its offset to the query and candidate
revision. When a scene of the first page is edited while Core loads it, Core tries once more by itself. On HTTP 409 `recommendations_changed`, discard the cursor and refresh from page one;
do not append the new snapshot to the old one. Malformed or mismatched cursors return HTTP 400.
Missing contexts return HTTP 404 (`not_found`; on the performer operation, an entity that is not a
performer of that library returns `catalog_entity_not_found`); an unavailable recommendation service returns HTTP 503,
and so do related scenes that could not be found in time (`recommendations_unavailable`; ask again).
Those that were found in time come as a shorter list. Catalog
responses, late ones included, use `Cache-Control: private, no-store`. See the [OpenAPI contract](../api/openapi.yaml)
for complete response schemas.

## Retrieval and ranking bounds

Core considers only scenes in the requested library with an available rendition on an enabled delivery source, excludes merged
source identities and the context scene itself, and applies the requested video filter. Retrieval
uses 128 recent IDs and two exploration queries of up to 64 IDs each.
Exploration samples around a seed-derived UUID pivot instead of using a random database sort.
Duplicate IDs merge source labels; distinct scenes with the same title remain distinct.

The union contains at most 256 candidates. Opted-in account retrieval can add up to 96 favorite-entity candidates (at most
352 unique candidates), using up to eight favorites of each kind supplied by the personal
provider. The browser sends no favorite IDs, and personal candidate queries and appended
pages are scoped to the active account. Favorite reasons include matching catalog entities. Each source query has a 750 ms timeout inside the service's three-second request deadline;
summaries hydrate in batches of at most 200. If one source fails but others yield candidates,
Core can return the remaining candidates and report `sourceFailures`/`fallback`. An empty catalog
can return an empty page. If every usable source fails without yielding candidates, the request
fails. These are bounded candidate sets, not an exhaustive ranking of the library.

Related scenes of a scene or performer load after the page, so those requests get eight seconds; a
performer's source queries get two each. At most four such requests read at a time and the others
wait their turn. A request ends when its reader leaves. When time runs out, Core returns the related
scenes it has, the best ranked first, and HTTP 503 when it has none.

Related scenes start from what the scene has: the 24 newest scenes of each of its performers and
studios, then of its rarest tags, ten in all. The other tags still count for the score. Core checks
only the best ranked for a playable file and the video filter. A scene that fails makes room for the
next older ones of the same performer, studio or tag, up to 360 each and about 480 checks for a
request. Recent scenes follow when the related ones run out; they never come before them, and never
replace related scenes that were late. Finding them has 750 ms.

A performer context stands in for a context scene. Core counts, in SQL, the co-performers, studios,
and tags of the performer's 40 newest eligible scenes (with the video filter applied) and keeps the
3 most frequent co-performers, 2 studios, and 3 tags, ties going to the lower ID. Each of those
contributes up to its 24 newest eligible scenes as `related` candidates (at most 192), and any scene
that features the performer is excluded. There is no recent or exploration padding, so a performer
without shared connections gets an empty page; `fallback` reports only a failed source there. The
candidates then go through the same ranking as related-scene recommendations. Web shows the first
24 and applies account exclusions and recommendation feedback in the browser.

Related ranking adds weights for matching performers (0.45 per match), studios (0.15), and tags
(0.4, discounted by library tag frequency, which is an estimate from PostgreSQL's statistics above
100,000 scene links). A small seed-derived tie variation and recent-source
bonus keep the result deterministic for the same snapshot and seed. Without a context scene,
ranking interleaves up to three recent candidates with one exploration candidate. A final soft
diversity pass prefers an adjacent scene with a different studio and performers when one is
available; it yields to filling a small or single-studio catalog.

## Content category

The All, Straight, Gay and Trans setting is a client setting (Web keeps it in the `visual`
settings document); Core never reads it. A client sends it as the optional `category` query
parameter (`straight`, `gay` or `trans`; omit it for All) and Core selects inside its queries, so
every page is full and cursors stay valid. A cursor is bound to its category, so one from another
category answers HTTP 400. These operations take it:

| Operation | Lists |
| --- | --- |
| `listCanonicalScenes` | The scenes the category lists |
| `listRecommendationCandidates`, `listAccountRecommendationCandidates` | Candidate scenes the category lists, before each source's bound |
| `listEntityRecommendations` | Candidate scenes the category lists (the performer's own scenes still choose the connections) |
| `listCatalogEntityDirectory`, `/summary` and `/letters` with `kind=performer` | Performers with at least one scene the category lists; with `video`, one scene must pass both. Another kind with a category answers 400 |

Search and related scenes (`listRelatedScenes`) are never filtered. Featured categories are counted
per category from the same scenes.

The rule is rule v3 (`internal/contentcategory`, `contentcategory.Version` "3", replacing the earlier hide-only
rule). Each of Straight, Gay and Trans selects scenes, and a
scene can be in several. Genders decide first, from each performer's resolved gender (an active
override, else the best-ranked unexpired provider claim); tags are only a fallback:

| A scene's performers | Categories |
| --- | --- |
| any trans performer (intersex and non-binary are grouped with trans for now) | Trans (and Straight too with a woman and a man) |
| a woman and a man, in any group | Straight |
| two or more, all women or all men | Gay (girl-girl is Gay) |
| a solo woman or a solo man | Straight only, whatever the tags (Gay needs two or more) |
| some genders unknown | the known ones when they settle it (a trans performer, a woman with a man, two or more of one gender); otherwise the category tags; otherwise Straight |
| every gender unknown, including a solo performer | the category tags (a solo performer tagged gay is Gay); otherwise Straight |
| none | the categories its tags name; with no category tag, All only |

When genders decide, they beat tags: a woman and a man tagged "gay" stay Straight.

Tag keywords, which name a category when a tag holds one as whole words:

- Straight: `straight`, `heterosexual`, `male-female`, `mf`, `boy-girl`, `bg`.
- Gay: `gay`, `homosexual`, `male-male`, `mm`, `boy-boy`, `bb`.
- Trans: `trans`, `transgender`, `transsexual`, `ts`, `tgirl`, `shemale`, `ladyboy`,
  `crossdresser`, `sissy`, `femboy`, `mtf`, `ftm`.

Keywords match whole words, never parts of words. A tag name is reduced to its name match key
(NFKC, Unicode case fold, whitespace collapsed; the same key Velvet uses to decide two names are
the same) and split into words: the longest runs of letters, digits and combining marks. Spaces,
hyphens, slashes, brackets, apostrophes and every other character separate words. A keyword
matches when its words appear consecutively, and its last word also matches with a plural `s`.
So `TS`, `Trans Woman`, `Tgirls`, `Male / Male` and `Boy/Girl` match, while `Big Tits`,
`Cumming`, `Chubby`, `Comfort`, `Shorts`, `Transparent` and `BBC` do not.

A gender is lower-cased with each space or hyphen read as `_` and compared exactly: `female` and
`woman` are women, `male` and `man` men, and `transgender_female`, `transgender_male`, `trans`,
`transgender`, `trans_female`, `trans_male`, `trans_woman`, `trans_man`, `intersex`,
`non_binary` and `nonbinary` are the trans group. Any other gender, and none, is unknown.

Core stores every value the rule derives, so a category or VR choice is an indexed predicate and
no read resolves a gender: each tag's categories (`catalog_entities.content_category_tags`), each
performer's normalized resolved gender, each scene's categories (a bit mask, with whether its
genders were mixed and whether they decided) and video formats, and each performer's scene count
under every category and format (`performer_content_memberships`, with a bit per choice on the
performer's row). Statement triggers queue every write that can change them (gender claims and
overrides, providers, scene links, tag renames, presentations, merges), and a background refresh
applies them within about a second, in batches; a sweep re-resolves genders whose winning claim
expired. The refresh is the one writer of a scene's stored values, formats included: it locks the
scene rows before it reads them, and a write that changes a scene meanwhile holds or waits on the
scene's queued row and queues it again, so no newer change is overwritten. The migration fills
every scene's formats itself, so VR and flat never lose a scene while the backfill runs. A row the
refresh cannot write is parked with its error and logged, so it never holds up the rest. A
reconciliation compares every scene's stored values with a fresh computation, in bounded steps,
when the queues first drain and then every six hours, and queues the scenes that differ; at
163k scenes a sweep takes about five seconds of work. A change of a library's scene categories
makes its featured categories due, and a drain queues them at once. Each refresh
batch that changes a stored value advances the catalog generation, so directory snapshots and
cached first pages are rebuilt; a directory walk already in progress keeps its snapshot, by
design, until it ends or the snapshot expires (15 minutes). Administrators read the counts with
`getContentCategoryDiagnostics` (`/api/v1/libraries/{libraryId}/content-categories`): scenes and
performers per category, the scenes only All lists (a queued scene is pending, not All only),
mixed scenes and how many fell back, the rows still queued and parked, and the last
reconciliation's counts and cost.

While a library still has content category work queued (for about fifteen seconds after the
upgrade at 163k scenes, and for about a second after a write), a scene list or performer directory
read under a category or VR choice carries `contentCategoriesPending: true`: it can lack items not
yet sorted into the choice. Such a directory page is not cached.

A change to the lists, the gender groups or the rule bumps `contentcategory.Version` and ships with
a migration that queues every scene, so the refresh computes the stored values again within its
drain (rule v3's took about eight seconds at 163k scenes), memberships and featured categories
follow, and lists under a choice say `contentCategoriesPending` meanwhile; a test fails when a
version has no such migration. `api/fixtures/content-category-cases.json` holds the lists,
the cases Core and Web both check, and Core's match key and words for each case. The TypeScript SDK's
`nameMatchKey` reproduces the match key step for step. Whatever depends on the Unicode version comes
from tables generated from Core's Go build, not from the JavaScript engine: case folding, which code
points are assigned and which are word characters, and the non-starter counts behind Go's
stream-safe U+034F insertion (`go test ./internal/namekey -run TestTypeScript -update`). A code point
Core leaves unassigned stays as it is and separates words, even where the engine knows a later
Unicode version. `api/fixtures/name-match-key-conformance.json` holds Core's words for every Unicode
scalar X and for `trans`+X, and `make sdk-check` compares the port with them. An engine on an earlier
Unicode version than Core's can still differ for code points assigned in between, because NFKC
itself is the engine's; Web applies the same rule in the browser only to data Core
does not serve, such as viewing history and continue watching.

### Clients

Every client (Web, Android including Quest and TV, and the Apple platforms) does the same:

- send `category` and `video` together on every read the setting drives, including Home's
  performer row (`/entity-directory/summary?kind=performer&sort=created_at&direction=desc&limit=100`),
  so a performer shows only with a scene that passes both, and key any cache by both;
- on a switch of category or VR choice, keep the previous page on screen until the new one
  arrives, and cancel the superseded request;
- once Home shows its own pages, fetch the other VR choices for the same category in the
  background at low priority, so the next switch is instant;
- while a list says `contentCategoriesPending`, say that the library is being sorted into
  categories and read again after a few seconds;
- apply the rule itself only to what Core does not serve (device-local history and continue
  watching), with the cases in `api/fixtures/content-category-cases.json`.

## Personal ranking and storage ownership

Web combines catalog candidates with its recent-content pool, then computes personal affinities
locally from the current account's authorized history, favorites, and settings. It prepares the
affinity profile once per candidate batch. Catalog candidate requests contain no viewing history,
favorite list, or personal affinity profile. Core owns no personal recommendation table. In account mode, after the existing server-storage
authority check, a separate private endpoint reads favorite entity IDs from that actor’s
provider for transient catalog retrieval; the generic endpoint never invokes the provider.

Personal records follow the existing User Data Home decision. Browser storage is the default,
scoped to the current account. The optional `app.velvetproject.user-data` plugin owns server-stored
records only after an administrator explicitly enables it and separately grants `user-data:store`.
Recommendation availability neither activates the plugin nor grants storage. Unknown capability
does not authorize server storage. Feedback operations recheck account and storage authority;
an unavailable newer operation in an established server home reports an error instead of quietly
moving that feedback into browser storage.

Web holds one candidate seed for the mounted homepage, uses seeded discovery order, and preserves
already revealed card order as pages arrive or background data refreshes. Feedback and filter
changes can remove or reorder cards. Failed candidate retrieval leaves a recent-content fallback
and a retry control; related-scene failures have their own retry and empty states.

## Measured watching and older providers

`home-rails.v5` adds `activeWatchSeconds` and recommendation feedback. Inspect the system-info
`UserDataCapabilities` flags `measuredHistoryAvailable` and `recommendationFeedbackAvailable`;
missing flags mean unsupported. An already opted-in installation needs a local upgrade of its
user-data plugin to use these optional server features.

`activeWatchSeconds` measures observed playback progress independently of the resume position.
The attached-media Playback Trust runtime samples advancing, ready, nonpaused playback, accounts
for playback rate, and rejects seek jumps and long sample gaps. A seek near the end is not a full
watch. Personal affinity uses this measured value; absent values have unknown measurement and
receive a conservative prior (0.15), while zero or invalid measurements contribute no affinity.
The field is bounded to 1,000,000 seconds.

When a provider does not advertise `measuredHistoryAvailable: true`, Web omits
`activeWatchSeconds` from history writes and keeps the established storage home. Older providers
continue receiving their supported history fields. Existing position-based `watchedSeconds` and
resume behavior are preserved; clients must not reinterpret them as measured active watching.

## Feedback, undo, and erasure

The compact card selector offers **Not interested** for a scene and **Less from** for its
performers, studios, and up to six tags. A scene dismissal removes that identity from suggestion
lists. Entity feedback lowers matching candidates in the local order; it does not delete or
exclude catalog content from ordinary browsing. Feedback matches both library and entity ID.

The browser or `home-rails.v5` provider keeps at most 500 choices. The forwarding API is
`GET`/`PUT /api/v1/account/recommendation-feedback`; it returns `{ "items": [...] }` and uses
private, noncacheable responses. The actor comes from authentication, never the request body.

| PUT command | Effect |
| --- | --- |
| `{"action":"dismiss","kind":"scene","id":"scene-1","libraryId":"library-1"}` | Hide this scene from suggestions |
| `{"action":"less","kind":"performer","id":"performer-1","libraryId":"library-1"}` | Lower matching performer suggestions; `studio` and `tag` also work |
| `{"action":"remove","kind":"scene","id":"scene-1","libraryId":"library-1"}` | Remove that saved choice |
| `{"action":"reset"}` | Remove all recommendation choices for the current actor |

Use real canonical IDs in commands. `dismiss` requires kind `scene`; `less` requires `performer`,
`studio`, or `tag`. `remove` requires the saved record's library, kind, and ID. `reset` must omit
all target fields. The provider stamps update times through Core.

After a successful choice, **Undo** restores the previous value or removes the new choice. It
applies to the last choice in the current view; reset is not undoable. **Reset recommendation
choices** clears feedback without deleting history or favorites. **Export recommendation choices**
downloads `velvet-recommendation-feedback.json` containing the currently loaded feedback only.
This export is separate from a full account export.

The existing clear-user-data flow erases plugin-owned account data through
`DELETE /api/v1/user-data`, clears browser feedback and exposure state, and switches recommendations
off. Plugin erasure removes its collections document, including feedback and history. Merely
switching recommendations off disables feedback reads and controls and stops recording history,
but keeps the account's existing viewing history and saved choices; use reset or erasure when you
intend to delete them.

## Visible impressions

Homepage repeat control records a card only after at least half of it is visible for one second
while the document is visible. Delivered cards alone do not count as impressions. These records
stay in account-scoped browser `sessionStorage`, expire after two hours, and retain at most 1,000
entries. They lower previously visible cards on a subsequent feed construction without shifting
already delivered cards. They are optional when browser storage or observation is unavailable,
are not sent to Core or the plugin, and do not count as active watching or persistent history.

## Home feed composition

Core has no home-feed operation. Each client composes the home feed from Core's lists and the
device's own data, and Web and the native apps follow the same rules. The rules live in Web's
`src/modules/homepage/homeFeed.ts`, one pure function per stage, with time, favorites and the
discovery seed passed in. `api/fixtures/home-feed-cases.json` holds the shared cases.

The inputs are:

- Core's first catalog page (`listCanonicalScenes`).
- The recommendation candidates (`listRecommendationCandidates` or
  `listAccountRecommendationCandidates`, with their `sources`).
- Later pages of either list.
- The performer directory.
- The device's or account's viewing history, favorites, recommendation feedback, visible-card
  exposure and saved progress.
- The settings and the clock.

The stages run in this order:

1. **Pool.** One scene per ID: a scene keeps the position of its first appearance and the fields
   of its last. Scenes of other libraries, watched scenes when watched scenes are hidden, and
   excluded entities are dropped. The *recent pool* is the scenes with no sources or with `recent`.
2. **Personal history.** The newest 50 entries, with the content category rule (genders first,
   whole-word tags) and the VR filter applied, because Core never sees history. There is none when recommendations are off.
   Core's own lists are already filtered, so a client does not filter them again.
3. **Recommendations** scored from that history; **performers**: those the history recommends, in
   their order and with their reasons, then the directory in its order, skipping those already
   listed, up to 20 in all (a directory performer has no reason); with no history
   performer in the directory, recommendations off or no history, the directory as returned. A
   recommended performer's reason is "You've watched N of their scenes" (two or more history
   entries) or "You recently watched one of their scenes" (one).
4. **Featured performer and rail.** Nobody while personalization is off. Otherwise the first
   favorite performer found in the list, else the first favorite ("Because you liked …"), else the
   first listed performer who appears in a personal-history entry ("Because you watch …"). The
   directory fallback lists nobody watched, so without favorites it features nobody. The rail is
   12, 8 or 6 pool scenes by thumbnail size; without a featured performer there is no rail.
5. **Feed.**
   1. *Performer picks are reserved first.* The three performers with the highest affinity among
      those named in the personal history (ties keep the order of first appearance in the
      newest-first history) each reserve up to two pool scenes that feature them, are not in the
      history and are not reserved yet, in pool order.
   2. *Interleave.* Two new, one recommendation and one discovery, repeated, skipping reserved
      scenes; an empty recommendation or discovery slot takes the next new scene. Discovery is the
      pool without history scenes, in FNV-1a seeded order with the fixed seed `home-v1` (equal
      hashes in UTF-16 code unit order, never locale collation) and exploration-only candidates
      first.
   3. *Picks are inserted* in reservation order. With n interleaved cards and k picks, the interval
      is max(floor(n / (k + 1)), section size), and pick i goes at min(interval + i × (interval + 1),
      current length).
   4. Soft diversity, then feedback (dismiss removes a card, each "less" moves it back, "more" moves
      it forward), then exposure (cards seen in the last two hours on this device move after unseen
      ones). Cards already revealed keep their place, and the rail's scenes leave the feed.
   5. *Section headings come last*, on that final order: the first card starts a section, and a card
      whose reason differs from its section's first card starts a new one once the section holds
      three grid rows (18, 12 or 9 cards).
6. **Continue watching.** Progress that is not completed (90 % of the duration) with a position
   past zero, resolved to the pool or the newest six history entries, most recently updated first,
   with the category and VR filter applied. The rail shows only when recommendations are on and the
   session is not ghost.

Every sort is stable. The candidate seed a client sends to Core is per homepage visit; it only
changes Core's exploration and never the client's discovery order.

### Using the shared cases in an app

The fixture has four parts:

- `constants`: page and section sizes, history windows, weights, the exposure lifetime and the
  completion fraction.
- `rules`: each rule's ID and wording.
- `seededOrder` and `playbackCompleted`: the cases for the discovery hash and the completion
  threshold.
- `cases`: each case names the rules it covers. Its `input` holds the settings, sources, history,
  favorites, feedback, exposure, delivered IDs and progress. Its `expected` holds every stage's
  output: the pool, recent pool, personal history, recommendations, performers with their reasons,
  the featured performer and heading, the rail, the feed (ID, reason and section label) and continue
  watching.

Times are epoch milliseconds, except progress `updatedAt`, which is fractional epoch seconds
(Web stores `Date.now() / 1000`), so parse it as a floating-point number. A computation takes one
`now` and uses it throughout. A value exactly on a boundary is therefore decided by that single
snapshot: whether an exposure entry is still inside the two-hour window, and whether a scene gets
the seven-day new-scene bonus. A history entry's `activeWatchSeconds` of `null` is an unmeasured
view: its engagement is the 0.15 prior and the entry still counts. Zero or a negative value drops
the entry from affinity. A scene's first studio is its studio. Fixture scenes are already in the shape the rules read. When Web maps a Core
scene, it adds a `Virtual Reality` tag to one with `isVr`, so the VR filter in continue watching
sees it; an app does the same. Reasons and labels are Web's English source strings, which are also the
translation keys.

An app decodes the file and runs its own implementation over each case's `input`. It compares
every stage, so a difference shows the stage where it starts. The SDK's native fixture checks
(`scripts/check-native-sdk-generation.sh`, run by `make sdk-generated-check`) decode it with Swift
and Kotlin models (`sdk/fixtures/swift/HomeFeedFixtureTests.swift`,
`sdk/fixtures/kotlin/HomeFeedFixtureTest.kt`). They check its schema: every key, every enum, every
expected ID taken from the inputs, and every rule covered. They also implement the seeded order and
the completion threshold. An app can copy those models.

Web is the reference. Its `homeFeed.fixture.test.ts` checks every case against the synced copy
(`velvet-sdk:sync` copies the file; `make check` diffs the copy). To change a rule:

1. Change `homeFeed.ts`.
2. Rewrite the expectations with
   `VELVET_UPDATE_HOME_FEED_CASES=1 npx vitest run homeFeed.fixture` from `apps/web`.
3. Review the diff and sync.
4. Change the native apps to match.

## Diagnostics and evaluation

Per-response diagnostics report candidate/source counts, selected count, distinct studios and
performers, fallback state, source failures, and elapsed milliseconds. The administrator endpoint
reports only process-lifetime numbers: `requests`, `failures`, `candidates`, `returned`, `fallbacks`,
and `totalDurationMs`. It does not expose identities, histories, titles, or preference traces.
Counters reset with the process and do not measure satisfaction.

From `apps/server`, run the independent catalog-ranking fixtures:

```sh
go run ./cmd/velvet-recommend-eval
go run ./cmd/velvet-recommend-eval -fixtures internal/recommendations/testdata/evaluation.json
```

The evaluator emits JSON with `algorithmVersion` and per-case results, and exits nonzero on failed
expectations. The bundled cases check distinct same-title identities, matching-performer relevance
and explanation, small-catalog fill, studio coverage, and early exploration. They read no customer
catalogs or accounts. They exercise the serving rank function on specified snapshots; they do not
measure database latency, production retrieval coverage, browser personal ranking, or user
satisfaction. Passing fixtures is a regression check, not evidence of learned relevance.
