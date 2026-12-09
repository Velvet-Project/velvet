# Native parity with Velvet Web

## Status — 2026-12-09

This is the behavior reference, not a list of unimplemented features. The native repositories'
web-parity checklists and velvet-shared's refreshed native parity summary record adoption and
verification. Saved searches, clips, original/device downloads, version selection, exports,
Discovery settings, controllers and failed-session codes are implemented on their applicable
native surfaces. Physical headset/TV verification remains distinct from local build/test proof.

Web and Apple TV Home now keep the latest resume in the Continue Watching row; neither has a
separate Continue hero. Keep every eligible item, the existing ordering and card actions.
Apple's remaining implementation gaps include Home exposure memory, marker thumbnails, measured
active-watch writes and concrete interactive drivers. Server-backed completion uses Core's
under-five-seconds rule; browser/device-local history uses Web's 90% rule, so local completion
parity needs a separate decision. Shared-library extraction is staged architecture work, not a
missing consumer feature. Native hosted CI is deferred by the owner for this cleanup.


Use this checklist for Android phone, Android XR, Android TV and Quest, and for iPhone, iPad,
Mac, Apple TV and Apple Vision Pro. Apply each behavior in the platform's own navigation,
input and accessibility idiom. Device-specific adoption is tracked in each native repository.
All endpoint paths below start with `/api/v1`. The [OpenAPI contract](../apps/server/api/openapi.yaml)
is the source for operation names, request parameters, scopes and response fields.

## Scene cards

- **Behavior.** Show quality and VR badges, duration, up to two lines of cast, a localized
  month and year from the release date, and progress on unfinished scenes with valid positions
  and durations. Announce the watched percentage. Show the recommendation reason on hover or
  focus and make it reachable by touch or remote. Reveal the bookmark on hover or focus and
  keep it reachable by touch. Use a distinct pressed state and keep bookmark activation
  independent of opening the scene.
- **Contract and decisions.** `GET /libraries/{libraryId}/scenes` and `GET /scenes/summaries?ids=…`
  return `CanonicalSceneListItem`. Prefer `cardRendition.qualityClass` and `projection`.
  Older data can use measured `width`, `height`, `isVr` and preview or scrubber projection.
  Show a 4K badge where applicable. Prefer artwork, then the authorized `backupStillUrl` if
  available, then a neutral placeholder. Use `performers`, `releaseDate`, `durationMs`,
  and `organized` for cast, date, duration and the neutral Details pending mark.
  Continue records supply `positionSeconds` and `durationSeconds`. Use
  `/libraries/{libraryId}/scenes/{sceneId}/favorite` for the scene bookmark and reason data
  from the recommendation candidate results for the tooltip.
- **Tests.** Cover Core's choice when a scene has mixed renditions, badge fallback on older
  responses, date-only timezone stability, long cast names, absent or completed progress,
  fallback artwork, pending metadata, and keyboard, remote and touch access to both actions.
  [Card](../apps/web/src/components/CanonicalSceneCard.tsx),
  [reason](../apps/web/src/components/FeedReasonChip.tsx),
  [preview selection](../apps/web/src/components/scenePreviewSelection.ts),
  [card tests](../apps/web/src/components/__tests__/CanonicalSceneCard.render.test.tsx).

## Search results

- **Behavior.** Performer rows show the portrait, gender and scene count. Scene rows show the
  artwork, a hover or focus preview where previews play, the studio and the release month.
  Draw every row from the search answer; never read each hit's detail to fill it.
- **Contract.** `GET /libraries/{libraryId}/search` results carry optional `artworkUrl` (scenes,
  performers, studios, tags, groups), `gender` and `sceneCount` (performers), and `previewUrl`,
  `studioName` and `releaseDate` (scenes). Each is absent when unknown. `artworkUrl` and
  `previewUrl` are also absent when the client policy forbids images. `previewUrl` is always a
  flat clip. Apply blur, motion and Discreet Mode as on scene cards.
- **Tests.** Cover absent fields from older servers, image policy denial, blur, reduced motion
  and long names.
  [Search rows](../apps/web/src/modules/search/components/SceneResultsList.tsx),
  [search client](../apps/web/src/modules/search/searchClient.ts),
  [row tests](../apps/web/src/modules/search/components/SearchResultArtwork.test.tsx).

## Collection

### Saved searches

- **Behavior and decisions.** Make Saved searches a counted tab. Save the Scenes or Performers
  page's current query, sort and filters. Reopen with the saved values and allow rename and delete.
  Gate the tab and save action on Core storage support. Respect current access and the filter state
  the current client supports.
- **Contract.** `GET /saved-searches` and `PUT/DELETE /saved-searches/{savedSearchId}`.
  Use `id`, `name`, `page`, `query`, `filters`, `createdAt` and `updatedAt`. Filters
  can contain strings and arrays, including page settings such as `contentCategory` and `vrFilter`.
  Core stores the filters as provided by the client.
- **Tests.** Save, reopen and restore a populated view, rename without changing its filters, delete
  with confirmation, and cover loading, empty and error states and changing accounts.
  [Collection](../apps/web/src/app/pages/Favorites.tsx),
  [saved searches UI](../apps/web/src/components/SavedSearchesSection.tsx),
  [filter codec](../apps/web/src/modules/browse/savedSearchState.ts).

### Clips

- **Behavior and decisions.** Make Clips a counted tab and allow saving a named range from
  the player's A–B controls when Core stores clips. Playback seeks to the start and loops the
  saved range. A clip stores a reference and timestamps and uses the current authorized playback
  session. Keep clip names out of playback links.
- **Contract.** `GET /clips` and `PUT/DELETE /clips/{clipId}` use `id`, `sceneId`,
  `startMs`, `endMs`, `name`, `createdAt` and `updatedAt`. A merged scene resolves to its
  canonical ID. Use `/scenes/summaries` for scene presentation.
- **Tests.** Validate range ordering and current duration, restore a saved range, rename and remove,
  handle account capacity and a clip whose scene cannot be opened, and verify end-of-range behavior.
  [Clips tab](../apps/web/src/components/ClipsSection.tsx),
  [save dialog](../apps/web/src/components/SaveClipDialog.tsx),
  [scene clips](../apps/web/src/components/SceneClips.tsx).

### Viewing history

- **Behavior and decisions.** Hydrate history from today's catalog. Use live titles, art, cast
  and relationships. Hide unavailable, out-of-scope and currently filtered scenes, including
  old records with a saved title or thumbnail. Resolve redirects, deduplicate and keep most
  recent view first. Track active watching separately from seek position where supported.
- **Contract.** `GET /history` returns `sceneId`, `viewedAt`, `watchedSeconds`,
  `durationSeconds`, `playCount` and optional `activeWatchSeconds` and `unavailable`.
  `GET /scenes/summaries?ids=…` maps `requestedId` to the current canonical `scene`.
  Use `/history/{sceneId}` for per-scene writes. `includeUnavailable` on the history
  list is for callers that explicitly need unavailable rows, which Collection hides.
- **Tests.** Cover a deletion, a scope change, multiple historical IDs resolving to one scene,
  blocked tags, genre and VR filtering, renamed content, a missing cover, a late account response
  and cache reuse when only progress changes.
  [History grid](../apps/web/src/components/HistoryGrid.tsx),
  [summary hydration](../apps/web/src/modules/user-data/useHistorySceneSummaries.ts),
  [history storage](../apps/web/src/modules/user-data/viewingHistory.ts).

## Home Continue Watching and playback rails

- **Behavior and decisions.** Show eligible resumes in one Continue Watching row, newest updated
  first, with up to 20 items. The first resume remains in the row; no separate Home banner takes
  it away. Preserve the cards' playback, Details, progress and action-menu behavior.
  Eligibility starts at the earlier of 60 seconds
  and 2% of known duration, using the catalog duration if needed. With unknown duration, use
  60 seconds. Keep the general resume API usable for positions below the Home threshold.
- **Remove from Continue Watching.** When `SystemInfo.userData.continueHide` is true, offer
  the action on every Continue card. Remove the card immediately
  and refresh Continue after acknowledgement. Use `DELETE /libraries/{libraryId}/continue/{sceneId}`
  with the `resume` clear generation and `expectedAccount`. Keep the scene's Resume action
  available. New progress on any device makes the scene eligible for Continue again. Offer
  Undo after removal and use the resume PUT with the saved position and duration for that account.
- **Watch again.** Show finished history newest first, hydrated from the current catalog and
  filtered by category, VR and blocked entities, with up to 20 items. Exclude every unfinished resume, including
  those below the Home minimum or beyond its cap. Synced history finishes with under five
  seconds remaining on a known duration. Browser history uses the 90% playback threshold.
  History tracks the latest view and furthest position, so its ordering uses `viewedAt`.
  Personalization off and Ghost suppress these rails.
- **Contract.** `GET /continue`, `GET /libraries/{libraryId}/continue` and the per-scene
  `/libraries/{libraryId}/scenes/{sceneId}/resume` expose `sceneId`, `positionSeconds`,
  `durationSeconds` and `updatedAt`. `GET /history` and `GET /scenes/summaries` supply
  history and current presentation. Use current catalog dimensions and a known duration
  from the scene for fallback presentation.
- **Tests.** Exercise both sides of the exact 60-second and 2% boundaries, unknown duration,
  first-row item retention without duplication, cap, a previously finished scene just restarted below threshold,
  unavailable and blocked scenes, reduced motion, account switches, and the removal and Undo flow.
  [Home](../apps/web/src/app/pages/Homepage.tsx),
  [threshold selection](../apps/web/src/modules/homepage/homeFeed.ts),
  [rails](../apps/web/src/modules/homepage/components/HomepageContinueWatchingSection.tsx),
  [Home feed fixtures](../apps/server/api/fixtures/home-feed-cases.json).

## Accessibility, language and privacy

### Motion

- **Behavior and decisions.** Settings → Accessibility → Motion offers Match my device
  (default), Reduce motion and Allow motion. Observe OS changes live in device mode. Reduce
  motion suppresses decorative motion, smooth scrolling and automatic video previews on
  hover or focus. Manual scrub thumbnails and explicit playback stay available. Preserve
  any functional loading indicators and let Discreet Mode suppress automatic previews.
- **Contract.** `visual.motionPreference` is `device`, `reduce` or `allow`. Read
  `GET /user-settings/visual`. For server-backed changes, merge the field into the current
  document and use its `expectedRevision` on `POST /account-sync/apply`. Device-backed storage uses the active account's settings.
- **Tests.** Verify initial OS preference, live changes, both explicit overrides, persisted
  choice, account switching and no automatic motion in reduced mode. Exercise manual scrubbing.
  [Settings](../apps/web/src/app/pages/Settings.tsx),
  [settings owner](../apps/web/src/app/context/SettingsProvider.tsx),
  [motion policy](../apps/web/src/platform/velvet/webMotionPolicy.ts).

### RTL and locale

- **Behavior and decisions.** Arabic (`ar`), Persian (`fa`) and Hebrew (`he`) are RTL on
  first layout and after a change. Mirror navigation, row order, logical badges and passive
  progress. Keep time increasing from the physical left on scrubbers and seek bars. Preserve
  physical artwork coordinates, stereo eye order, play and seek conventions. Announce
  labels and preserve mixed-direction names and times.
- **Contract.** Local app language. No API field. A supported stored choice wins, then the
  browser or OS language with region fallback, then English. British English (`en-GB`) also
  covers `en-AU` and `en-NZ`. Other English regions use `en`. Use the resolved locale
  for calendar and number display. Klingon (`tlh`) is a left-to-right Web-only locale.
  Web formats its dates and numbers as English. Native locale inventories are separate.
- **Tests.** Exercise first run and stored language, domain spelling and dates, mixed scripts,
  RTL focus traversal on rails and level changes, and unchanged physical seek and stereo
  geometry. Ensure the native language list excludes Klingon.
  [Web locale runtime](../apps/web/src/i18n/runtime.ts),
  [early direction](../apps/web/public/velvet-entry.js),
  [language setting](../apps/web/src/components/settings/LanguageSettings.tsx),
  [direction and locale tests](../apps/web/src/i18n/__tests__/runtime.test.ts).

### Discreet Mode

- **Behavior and decisions.** Provide a device-local switch, default off. Cover sensitive
  UI and pause media as the app loses focus or enters the background. Use a neutral app
  switcher presentation, retain the cover while the app is inactive, and use platform
  screenshot or capture protection where available. Suppress Home banner motion and
  prevent automatic playback as the interface is revealed.
- **Contract.** Local device state only. Web stores `velvet.discreetMode`. No user-data field.
- **Tests.** Check background and foreground transitions, screen recording and app switcher
  behavior, a playback session in progress, and persistence after reopening.
  [Web setting](../apps/web/src/components/settings/DiscreetModeSettings.tsx),
  [cover and pause](../apps/web/src/modules/discreet/DiscreetModeGuard.tsx),
  [Web tests](../apps/web/src/modules/discreet/__tests__/DiscreetModeGuard.test.tsx).

### Server name

- **Behavior and decisions.** Where the app shows its name in the top bar, show the server's
  name when an administrator set one, else the brand. Discreet Mode shows the brand: a server
  name can identify its owner. Never put the server name in the app switcher title.
- **Contract.** `GET /system/info` returns optional `serverName` only to a signed-in caller with
  catalog read access; `name` stays the product name. Administrators read and set it with
  `GET` and `PUT /admin/server-identity` (at most 64 characters, one line; empty removes it).
- **Tests.** Check an unset name, a long or right-to-left name, sign-out, and Discreet Mode.
  [Web top bar](../apps/web/src/components/Layout.tsx),
  [name hook](../apps/web/src/platform/velvet/serverName.ts),
  [Web tests](../apps/web/src/platform/velvet/__tests__/serverName.test.tsx).

### Sign-in issuer

- **Behavior and decisions.** Sign in with the app's own OIDC client ID. Before discovery, read
  `GET /system/info` and use the `authentication.oidcClients` entry whose `clientId` equals the
  app's client ID; without one, use `authentication.oidcIssuer`. Never guess an issuer.
- **Contract.** `authentication.oidcClients` is `[{ clientId, issuer }]`, primary first, present
  only when OIDC is configured. Older servers omit it. See
  [the contract note](../apps/server/docs/sdk.md#contract-notes).
- **Tests.** Check a server that lists the app's client with its own issuer, one that lists only
  the primary client, and an older server without `oidcClients`.

## Account safety

- **Behavior and decisions.** Choose browser/device or Core storage through the current
  account's user-data capability and activation. Bind every user-data operation to the
  originating account and generation. Retire caches, views and pending publication as
  soon as a switch is observed. Reverify ambiguous session changes and coalesce in-flight
  confirmations. Drop late answers from the retired account even when a user signs back
  in to the same account. Partition cached views, offline state and queued writes by
  environment and account. Keep clears authoritative across devices and merge visual
  settings as field patches.
- **Contract.** `GET /system/info` supplies the user-data capability. Use the authenticated
  principal and the current session. Core validates `expectedAccount` on
  `POST /account-sync/read`, `POST /account-sync/apply` and applicable direct endpoints.
  Follow the `ExpectedAccount` recipe for the principal, and distinguish it from the
  policy's `accountId`. Carry the category's clear generation where the operation
  requires it. Validate `Velvet-Account` before adopting a response and use the generations
  in `Velvet-Clear-Generations`. `GET/DELETE /user-data` reads the generation snapshot or clears data.
  `409 account_mismatch` triggers reverification, and a stale clear generation causes
  the old write to be discarded.
- **Tests.** Bar A's queued write and slow response after A → B and A → B → A, including
  in another Web tab or a native session refreshed by the OS. Cover late responses and
  retries, concurrent edits to unrelated visual fields, unknown capability, a device-backed
  account, and a delayed write crossing a clear.
  [session retirement](../apps/web/src/app/context/SessionAuthProvider.tsx),
  [storage authority](../apps/web/src/modules/user-data/userDataHome.ts),
  [account cache scope](../apps/web/src/modules/user-data/accountBuckets.ts),
  [wire calls](../apps/web/src/platform/velvet/accountCollectionCalls.ts),
  [account-sync](../apps/web/src/modules/user-data/accountSync.ts),
  [account fixtures](../apps/server/api/fixtures/account-pin-cases.json).

## Generated previews

- **Behavior and decisions.** Play the current authorized preview asset. Core generates
  it from disjoint excerpts inside the intro and outro boundaries. Keep full-scene seek
  thumbnails independent. Use the published URL and refresh when the catalog publishes a
  replacement. The client can show a still or placeholder while no ready asset exists.
- **Contract.** Catalog scenes expose `previewState`, `previewUrl`, `previewSource`,
  `stereoPreviewState`, `stereoPreviewUrl`, `stereoPreview`, `scrubberState`, `scrubberUrl`
  and `scrubberSource`. Flat displays can use one eye of a packed preview, and stereo
  displays can use the stereo asset and its layout. The admin `/processing` contract carries
  `previewSampling.start` and `previewSampling.end` with `unit` and `value`.
  Each defaults to 10 seconds. Core caps fixed-duration skips to 5% and applies the
  same cap for percentage skips on sources under 25 seconds. Native playback uses
  the asset supplied by Core. Avoid client-side trimming or generating assets from browse.
- **Tests.** Play a replacement preview for both flat and stereo formats, exercise a stale
  or absent asset and scrub the full timeline, and respect image and motion policy.
  [Web preview source](../apps/web/src/components/scenePreviewSelection.ts),
  [Core sampling](../apps/server/internal/storage/preview_sampling.go),
  [Web admin settings](../apps/web/src/app/pages/admin/PreviewSamplingAdmin.tsx).

## Performer identity review, conditional on native admin

- **Behavior and decisions.** The existing native scope is consumer-only. For a future
  admin surface, show Possible same performers with server priority, filters, counts,
  pagination and retry. Show evidence and contradictions, allow a merge only when
  `mergeable` permits it, and keep undecided name-only proposals awaiting review.
  Show the configured StashDB page for each person when Core supplies a URL.
  Support the editor's split history, retired IDs and join-again flow if the editor ships.
  The count badge belongs in Administration navigation.
- **Contract.** Use `/libraries/{libraryId}/performer-proposals`, its `/count` and
  `/{proposalId}/decision` endpoints. Read `kind`, `reason`, `status`,
  `corroborations`, `contradictions`, `performers.providerIds`, `stashdbPeople`,
  `mergeable`, `total` and `nextCursor`. The editor uses
  `/libraries/{libraryId}/entities/{entityId}/splits` and its `/{splitId}/unsplit` action.
- **Tests.** Cover priority across pages, reason toggles, missing/deleted performers,
  stale terminal decisions, disabled arbitrary merges, merged/retired IDs, split reversal
  and correct links through a configured path prefix.
  [Proposal UI](../apps/web/src/app/pages/admin/PerformerReviewQueue.tsx),
  [proposal API](../apps/web/src/platform/admin/performerProposalsApi.ts),
  [performer editor](../apps/web/src/app/pages/CanonicalPerformerEdit.tsx).

## Open and partial items

Check adoption in each native repository before planning a release.

| Behavior and decisions | Contract | Web reference | Test expectations |
| --- | --- | --- | --- |
| Home category and format. Send the selected category and video type for feeds, studio/performer directories where supported and recommendation candidates. Surface featured tag tiles with curated or representative artwork or a glyph. Carry exposure memory per account. | Scene, entity and recommendation lists use the documented `category` and `video` parameters. `GET /libraries/{libraryId}/featured-categories` supplies tag tiles and artwork. Exposure memory is local. | [Home composition](../apps/web/src/modules/homepage/homeFeed.ts) | Switch category and video during requests. Verify filtered personal rows, valid and distinct artwork, glyph fallback and account-safe exposure history. |
| Recommendation reasons and choices (Like, Dislike, Undo, Reset and Export). Show the related reason on the card. Restore local choices where Core storage is unavailable. | `GET/PUT /account/recommendation-feedback`, `/libraries/{libraryId}/recommendations` and `/account-recommendations` under that library. Retain choice action and scene/library identifiers. | [Reason chip](../apps/web/src/components/FeedReasonChip.tsx), [feedback](../apps/web/src/modules/user-data/recommendationFeedback.ts) | Test undo, reset and export, unauthorized or failed reads, and consistent ranking and failure notices. |
| Search filters and recent searches. Keep group tabs, exact or descriptive matching, sort and page state. Store recents using the account's device storage. Use the Saved searches tab above for durable saved browse views. | `GET /libraries/{libraryId}/search` with `q` and the documented filters. Recent queries are device state. | [Search](../apps/web/src/app/pages/Search.tsx), [search contracts](../apps/web/src/modules/search/searchContracts.ts) | Test 300 ms and two-character suggestions, type and sort changes, clear recents, and canonical-link routing and isolation. |
| Lists and playlist continuation. Add reorder as applicable. From an opened list, Previous and Next use the order captured at open, skip unavailable rows and return focus to the last shown card. | `/playlists` and `/playlists/{playlistId}`. Keep `items[].id` and omit `sceneId` when resubmitting an unavailable entry. | [Playlists](../apps/web/src/app/pages/Playlists.tsx), [detail and reorder](../apps/web/src/app/pages/PlaylistDetail.tsx), [continuation](../apps/web/src/modules/playback/playlistContinuation.ts) | Reorder with an unavailable item, check Play All and both direction boundaries, and return correct remote focus after the list scrolls. |
| Clear All in Collection clears the active account's favorites after confirmation. | Read scene and entity favorites from `/favorites` and `/favorites/{kind}`. Send account-bound scoped removals through the user-data contract. | [Collection](../apps/web/src/app/pages/Favorites.tsx), [favorites storage](../apps/web/src/utils/favorites.ts) | Verify confirmation, all favorite kinds and an account switch while the removal is pending. |
| Scene/profile details. Fill missing cast, tags, relationships, studio code, director, URLs, sub-studios or galleries on the form factors still marked partial. | `GET /scenes/{sceneId}`, `GET /scenes/{sceneId}/relationships/{kind}`, catalog lists and the library's entities and galleries. Use declared metadata and relationship fields. | [Scene detail](../apps/web/src/app/pages/CanonicalSceneDetail.tsx), [entity detail](../apps/web/src/app/pages/CanonicalEntityDetail.tsx) | Check empty fields, multi-value details, accessible focus, canonical tag deep links and related scene failure/retry. |
| Playback controls. Provide player seek and marker thumbnails, edition/rendition selection, A–B loop and platform picture-in-picture where supported. Keep any mini-player handoff anchored to the current playback session. | Scene `editions`, `renditions`, `scrubberUrl` and `/scenes/{sceneId}/markers`. Use `/scenes/{sceneId}/playback-plans`, playback targets and sessions. PiP and loop state are client-side. | [Player](../apps/web/src/components/VidstackVideoPlayer.tsx), [scene metadata and picker](../apps/web/src/app/pages/sceneDetailSections.tsx), [mini-player continuity](../apps/web/src/utils/miniPlayerContinuity.ts) | Exercise remote seek focus, one-eye thumbnails for packed VR where needed, version switch position, loop clear and PiP restore. |
| Playback loading and retry. Name Preparing, Starting conversion, Connecting or Buffering from measured player and session signals. Show Connecting and Buffering after one second. At twelve seconds offer retry and give old unheld sessions up to three seconds to revoke. | `/scenes/{sceneId}/playback-plans`, `/playback-sessions/{sessionId}/master.m3u8` and `/playback-sessions/{sessionId}`. Starting conversion requires a `transcode` plan and `425 playback_preparing`. | [Loading stage](../apps/web/src/modules/playback/loadingStage.ts), [player](../apps/web/src/components/VidstackVideoPlayer.tsx) | Exercise slow and failed starts, mid-play buffering, revocation before retry and autoplay intent. |
| Original downloads. Show when allowed by client policy and download scope. Reuse the SDK download and offline-grant lifecycle. | `/client-policy`, `/scenes/{sceneId}/renditions/{renditionId}/original`, `offline-authorization` and `/offline-playback-grants`. Keep media digest, rendition and account bindings. | [Scene detail download](../apps/web/src/app/pages/CanonicalSceneDetail.tsx), [offline helpers](../apps/web/src/platform/velvet/offline) | Verify permission gating, grant expiry, revocation or denial, sign-out and retry with the same authorized media identity. |
| Releases. Carry New, Wanted, Ignored and All with follow, unfollow, local or synced views, export and clear. | `/account/release-following` and `/release-sources/javdb/performers/{actorId}`. Use available release/check status and account preference data. | [New releases](../apps/web/src/app/pages/NewReleases.tsx), [release state](../apps/web/src/modules/user-data/releaseFollowing.ts) | Test tab counts, unavailable provider, persisted choices, export and scoped clear. |
| Display and Discovery. Use the OS or account preference for previews, image blur, thumbnail sizing, watched visibility, blocked entities and recommendation mode. Apply PIN and personalization authority when required. | `/user-settings/visual` and `/user-settings/preferences`, `/account-sync/apply`, `/account/personalization-pin` and `/account/personalization-pin/verify`. Fields are owned by the client settings schema. | [Settings](../apps/web/src/app/pages/Settings.tsx), [settings owner](../apps/web/src/app/context/SettingsProvider.tsx) | Test live filter propagation, removing a blocked entity, PIN retry, turning personalization off mid-request and device-only defaults. |
| Interactive output is a platform capability gap where device drivers are missing. Respect policy and use existing native device integrations. | `/libraries/{libraryId}/renditions/{renditionId}/timed-actions` supplies axis data. Web uses its own integrations for vendor devices. | [Web timed actions](../apps/web/src/modules/interactive) | Validate policy denial and safe stopping on disconnect, source change and sign-out on platforms that offer output. |

## Playback progress and out-of-range seeking

- Save the current position and update viewing history when playback closes or transfers to
  another player surface. Keep both operations bound to the account that supplied the playback
  position. If the saved resume could not be read, protect it from startup and seek-only writes.
  Velvet Web waits for 15 seconds of active playback before it can replace that resume.
- For a growing transcode, compare the viewer's requested scene time with the produced playlist
  edge before the player clamps the seek. Start a replacement at the requested position when
  it falls before `startPositionMs` or more than one two-second segment beyond the produced edge.
  A direct or remux session can also start later (`startPositionMs` is then its keyframe). Restart
  one at a far seek only when its plan has `startPositionSupported: true`; older servers lack it.
  Keep buffered seeks and seeks near the edge on the current session. Show the existing loading
  stages while preparing the replacement.
- If the replacement returns `409 playback_restart_required` before positioning, use the
  requested target for the next plan. After playback starts, use the current scene position.
  Test a failure during preparation and immediately after master readiness, and test seeks on
  both sides of the produced-edge margin.
