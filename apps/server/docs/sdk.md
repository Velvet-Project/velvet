# SDK contract and versioning

`api/openapi.yaml` is the client boundary for Velvet Server. TypeScript, Swift, Kotlin, and C#
clients are generated from that one contract; request and response models must not be maintained by
hand in individual clients.

## Compatibility policy

The `api-v0.3.0` contract is the approved baseline (until `api-v0.4.0` is cut; see below). CI compares the working contract
to it with pinned oasdiff `v1.28.0` and rejects unacknowledged breaking changes. Additive,
backward-compatible fields and operations can remain in the current API version. A deliberate
breaking change requires a new versioned API path, an explicit migration plan, and a new reviewed
baseline tag.

Uploads to `/api/v1/extensions` must send `acknowledgeUnlistedSource: true`; install listed
packages with `/api/v1/plugins/install` and an explicit source ID and version. Signing fields in
legacy envelopes are ignored. The approved baseline is committed as `api/baselines/api-v0.3.0.yaml`, the 0.3.0 contract exactly as it
was approved; the check reads `api/baselines/<tag>.yaml` and falls back to the contract at a Git tag of
that name. To review against another baseline, set `API_BASELINE_TAG` when running the check.

Breaking changes accepted on purpose before their own baseline tag exists are listed,
one oasdiff error per line, in `api/acknowledged-breaking-changes.txt`. `scripts/check-api-compatibility.sh`
passes that file to oasdiff as `--err-ignore`, so exactly those errors are accepted and any other breaking
change still fails. When the next baseline (`api-v0.4.0`) is cut on the merge that carries them, its contract is committed
under `api/baselines/`, the script's default moves to it, and the file's lines are removed.

### Contract notes

**0.5.0-beta.1 client audit**. The Swift and Kotlin SDKs pinned at `e24f03a0`
already include recommendation card views and the resolved library ID. The following
additions bring that contract up to the beta.

- Administrators can pass `reason` to `retryFailedLibraryFingerprints` when a failure
  count includes `deferred`, even when it is zero. Omit the parameter for the original
  retry behavior. Older servers may ignore the filter and retry all eligible failures.
- `PreviewGenerationBacklog.oldestDueAt` and `lastAssetSuccessAt` can be missing or
  empty. Neither indicates that an encoder is available.
- Regenerate problem-report tables with the SDK to recognize `invalid_media_header`,
  `source_missing` and `source_permission_denied`.
- A successful transcode master GET can include `Velvet-Playback-Init`,
  `Velvet-Playback-Segment` and `Velvet-Playback-Vod`. These are optional hints.
  Follow the playlist when absent. Never reuse resource IDs across sessions or
  accounts. Native readiness probes use HEAD and do not receive the hints.

### Optional native route headers

Use the existing authenticated playback plan operation. The JSON schema stays the same.

- `Velvet-Playback-Route` can be `wifi`, `wired`, `cellular`, `lan` or `gateway`.
  Use `lan` only for a verified local path. This scopes the temporary bandwidth cap for
  an account and installation. A missing or unknown value keeps the original key.
  The route grants no authority and changes no device limits, codec decisions or policy.
- A client supporting local playback sends `Velvet-LAN-Version: 1` on a plan.
  A successful non-preview response can include `Velvet-Playback-LAN: v1 <ipv4> <instance>`.
  The address must be a canonical RFC 1918 literal. The instance is an ephemeral 26-character
  uppercase Base32 process identifier. Keep both out of diagnostics and persistent storage.
- Connect to that address while retaining the original HTTPS scheme, hostname, port,
  SNI and certificate validation. Send `GET /healthz` with `Velvet-LAN-Probe: 1`, no
  credentials, cookies or redirects. Require status 200 and a matching `Velvet-LAN-Instance`.
  The identifier confirms routing only. It is public and has no authorization value.
- Keep discovery outside the critical path. Reuse confirmations for new starts for at most
  60 seconds on the same network. Suppress repeat probes for 30 seconds. Use the ordinary
  path if the proof is missing. Do not rewrite URLs, trust an advertised host or forward
  login credentials to an alternate origin.
- On a local connection failure or a 421 before delivery, try the same authorized media
  GET or HEAD once over the ordinary route with the original Range. Preserve the session
  and timeline. Never retry authorization denials as route failures or splice together
  partial responses. After a partial transfer, retire the route for the next player read.

The server handles cover-art exclusion, source reads and encoder scheduling.
Browser loading, card layouts and VR controls are client behavior outside the SDK.


**Issuer for each OIDC client**. Additive. `SystemInfo.authentication.oidcClients` lists each issuer and
client ID pair Core accepts tokens from (`{ clientId, issuer }`): the primary client first, then each
`VELVET_OIDC_ADDITIONAL_CLIENTS` entry in configuration order. It is present only when OIDC is configured,
like `oidcIssuer`, and holds no secrets. Some identity providers give each application its own issuer, so a
native app runs discovery on the issuer listed with its own client ID and falls back to `oidcIssuer` when its
client ID is not listed (an older server, or one without that client). `oidcIssuer` is unchanged.

**Home and other bounded lists.** Pass `countMode=page` to `listCanonicalScenes` when
the UI only needs the returned cards. This skips the full count. In this mode `total`
equals the number of returned items, even when another page exists. Follow `nextCursor`
and `prevCursor` to navigate. Omit the parameter for exact catalog totals. Include the
mode in cache keys if a screen supports both kinds of read.

**Previous scene page**. Additive. `listCanonicalScenes` answers an optional `prevCursor`; send it as
`cursor` to read the page just before. It is null on the first page and on a page read back to the
start; if the scenes before a page have left the list since, that read returns what is left, possibly
an empty page. Clients that keep a bounded number of pages use it to read dropped pages again; older
clients ignore it.

**Scenes of any of several studios**. Additive. `listCanonicalScenes` takes `anyStudioId` (up to 50
studios, any of them), as `anyTagId` does for tags; `studioId` still requires each. More than 50 answer
400.

**Stash import**. The `version` and `sourceVersion` enums of the Stash import answers also name `v0.32.0` and
`v0.32.1` (acknowledged). Another release answers `unsupported_stash_version` (400) with a message that names
it and the accepted ones. An import that would add to an earlier one answers `stash_already_imported` (409)
and changes nothing.

**Client plugins**. Additive (the `contractRange` enum widening is acknowledged). `listClientPlugins` (`GET /api/v1/client-plugins`) lists enabled official client plugins with their files; `getClientPluginFile` (`GET /api/v1/client-plugins/{extensionId}/files/{sha256}`) reads one file by hash, immutable and cacheable. `ExtensionManifest` gains the optional `distribution` (`client-plugin`), `contractRange` also allows `webxr-player-v1`, and `executable` also allows `client.bundle`. New error codes: `client_plugin_official_only` (403), `client_plugin_slug_taken` (409), `client_plugin_api_unsupported` (409), `client_plugin_file_not_found` (404).

**Automatic version and network downshift**. Additive; no break is acknowledged. Adopt this contract in the next native build.

- Send `renditionId` only when the viewer pins a version. Omit it for automatic selection.
- Send `PlaybackPlanRequest.network` (`PlaybackNetworkShift`) as `{action, fromSessionId, measuredKbps?}`
  with `startPositionMs` set to the current position. The action is `down` or `up`. Use the caller's
  live session for the same scene and keep it open until the new plan arrives. End it and briefly
  reload the player at the same position. For `down`, include measured throughput in integer kbit/s
  when available.
- Send `down` after 3 mid-play waits within 2 minutes or 8 seconds of waiting within 1 minute.
  Exclude startup, seeks, and pauses. Stop requesting `down` once it returns a cap at or above
  the previous cap. Keep this suppression only while replacement plans use that same cap.
- `PlaybackPlan.networkCap` (`PlaybackNetworkCap`) is `{bitrate, canStepUp}`, with bitrate in
  bits/s. The field is absent on uncapped plans. With an `installationId`, new streaming plans
  start at the stored device cap for up to 2 hours after the last `down`. After 5 minutes without
  another `down`, new immersive plans retry the 4 Mbit/s VR floor if the stored cap is lower.
  Use the returned plan's cap for the current stream.
- Send `up` after 10 minutes of playing time without buffering when `canStepUp` is true.
  The server doubles the cap and removes it when it reaches the uncapped plan's bitrate. A counted
  wait within 2 minutes of requesting `up` triggers an immediate `down` and locks out further
  step-ups for that playback, including across player reloads.
- Accept the new reasons `transcode_resolution_limited` and `network_downshift`. Decoders for
  `ClientPolicyRules` and `ClientPolicyPatch` must accept `maxTranscodeHeight` and
  `maxVRTranscodeWidth` (`-1` for Auto, `0` for no limit).

**HEVC decoder limits**. `PlaybackClientCapabilities.maxHevcLevel` is the client's highest HEVC Main-tier
level times 10 (for example, `51` for 5.1). A declared level limits copies by frame size, longest
side, and pixel rate when the source frame rate is known. If a source exceeds the level, the
planner reports `hevc_level_exceeds_client` when it converts the video. Bitrate is governed separately
by `maxBitrate`. Omitted values and values below `10` keep direct play eligible at any HEVC level and
use 5.1 for HEVC conversions.

**Library-change webhook**. Additive; no break is acknowledged.

- `receiveLibraryChangeWebhook` (`POST /api/v1/libraries/{libraryId}/webhooks/library-change`) takes
  `{event, paths, idempotencyKey}`, or an *arr webhook body with `?format=arr`, and answers
  `LibraryChangeWebhookResult` with one job per path.
- `receiveWhisparrWebhook` (`…/webhooks/whisparr`) is deprecated and is removed in the next API
  release. It keeps its single-job response. Its request schema is now `ArrWebhookRequest`.
- `VELVET_WHISPARR_PATH_MAPPINGS` is deprecated in favor of `VELVET_WEBHOOK_PATH_MAPPINGS`.

**Cross-provider duplicate performers**. Accepted breaking change (acknowledged in
`api/acknowledged-breaking-changes.txt`): `OperationalJobType` gains `performer_identity_backfill`.
Clients that decode the job type as a closed enum must accept it. Everything else is additive.

- The backfill is a maintenance operation: run `velvet-performer-identity` with Core stopped, as
  [the backfill runbook](../../../docs/operations/performer-identity-backfill.md) describes.
  `POST /api/v1/libraries/{libraryId}/performer-identity-backfills` answers
  `409 performer_identity_backfill_maintenance`.
- Match Review lists a new linking kind, `performer_identity`: two performers from different providers
  that may be one person. Its decisions are `merge` and `keep_separate`; keep_separate is permanent.
- Automatic merges are ordinary entity merges, listed by `GET /entities/{id}/merges` and reversed by
  `POST /entities/{id}/unmerge`; an unmerged pair is never merged automatically again.

**Administrator sign-in compatibility**

API 0.4.0 adds `administrator` to the authentication methods in system info and
`local_admin` to audit event actor kinds. Older clients using closed enums may reject
these responses. Update generated clients before enabling administrator sign-in.
The Apple and Android SDKs include both values.

**Location defaults and video classification**

- Set `contentType` on a library source when creating or editing it. For example, use
  `film` for `/media/movies/hd` and `scene` for `/media/vr/scenes`. Set `vrLibrary` independently.
  Existing sources and new sources without a type default to `mixed`. Neither `mixed` nor
  `gallery` assigns a video type. Names and paths never change the setting automatically.
- Canonical scene detail and browse results derive `contentType` from available copies in enabled,
  user-managed locations in the same library. A disagreement yields `conflict`. No applicable
  default yields `unclassified`. Changes apply on the next read without rescanning files.
- To resolve a conflict, send the title and `contentTypeOverride` of `scene` or `film` to
  `PATCH /api/v1/scenes/{sceneId}`. Use `inherit` to clear it. Omitting the field preserves it.
- Filter `listCanonicalScenes` by `contentType` and optionally repeat `sourceId` for up to 50
  locations. Any selected location can match. Classification still considers all relevant copies.

**Reviewing existing locations**

Administrators can call `GET /api/v1/libraries/{libraryId}/source-classifications` to review
enabled mixed filesystem locations. The root and every descendant of `/media/movies` suggest
Films, `/media/scenes` suggests Scenes, and `/media/vr` suggests Scenes with a separate opt-in
for VR detection. Other layouts use whole directory names. Ambiguous matches stay mixed. Counts cover distinct available videos per location, excluding manual
overrides and merged titles. A title in multiple locations can appear in multiple counts.

POST up to 500 selected `items` to the same endpoint with each `sourceId`, `revision` and
`contentType`. Omit skipped locations. Set `enableVR` to true to enable detection. Existing VR
settings are preserved otherwise. A stale location returns 409 and rolls back the entire batch.
The review changes source settings only. Use the existing VR reclassification workflow to
revisit previously scanned video formats.

**Location organization and conflict review**

- An administrator can send `organization` when adding or editing a source. Omit it to preserve
  the current rules. Send `{}` as the organization to clear all rules. The object replaces the
  previous one in full.
- Set `folderRules` to up to 64 entries such as `{"folder":"Archive/Features","contentType":"film"}`.
  Use case-sensitive relative directories with slash separators. The most specific matching
  directory wins for each file. `mixed` and `gallery` mask the root type for videos. Existing
  titles update on read and the location review excludes copies already covered by folder rules.
- Set `defaultTagIds` to up to 32 distinct tag IDs from this library. Velvet applies them once
  when the scanner creates a title. Updating rules or scanning a known title leaves its tags alone.
- Set `preferredProviderId` to a scene discovery provider in this library. New scanner titles
  use that provider alone if it is enabled and allowed outbound discovery. Otherwise normal
  discovery settings apply. The preference never changes provider permissions or existing claims.
- Use `contentType=scene` on the Scenes page and `contentType=film` on Films. Omitting the
  filter still lists all types for clients that need the full catalog. A TMDB lookup requires
  the effective type `film`, including when the provider uses a custom plugin connection key.
  A library or folder name alone does not authorize a lookup.
- Find conflicting titles using `listCanonicalScenes` with `contentType=conflict` and inspect
  their available copies with `listSceneFileLocations`. POST a `sceneId` and `contentType`
  (`scene` or `film`) to `/api/v1/libraries/{libraryId}/source-classifications/resolve`.
  This only updates the title's type override. A 409 means the title no longer conflicts in
  this library. Clear a manual choice through `updateCanonicalScene` with `inherit`.

**VR detection: the VR library setting and VR reclassification runs**. Accepted breaking change
(acknowledged): `OperationalJobType` gains `vr_reclassification`. Clients that decode the job type
as a closed enum must accept it. Everything else is additive.

- `LibrarySource.vrLibrary` (required in responses, false by default) and the optional `vrLibrary` on
  `CreateLibrarySourceRequest` and `UpdateLibrarySourceRequest`.
- `startLibraryVRReclassification`, `getLibraryVRReclassifications`, `getLibraryVRReclassification`,
  `cancelLibraryVRReclassification`, `listLibraryVRReclassificationProposals` and
  `exportLibraryVRReclassificationProposals` (CSV) under
  `/api/v1/libraries/{libraryId}/vr-reclassifications`, administrator only. A run is also an
  `OperationalJob` of type `vr_reclassification`, so the jobs endpoints list, open and cancel it.
- A dry run stores every change it proposes; an apply names its dry run (`dryRunId`) and changes only
  those proposals, each only while the presentation still matches what the dry run saw.
- Not hooked, picked up by the next reclassification run: tag renames, alias edits, and a changed
  `VELVET_VR_TAG_NAMES`. Linking or unlinking a VR tag (by hand, Auto Tag, or metadata identify), tag
  merges and unmerges, a provider repointing its links, scene combines, and scans and inspections of
  managed files queue their scenes; the server re-evaluates them after the change commits, on its next
  recovery pass, so a layout change shows up in about five seconds, not in the response to the change.
  An apply skips a proposal as `media_changed` when the file's blob or frame changed.
- `getPresentationProjection`, `setPresentationProjection` and `resetPresentationProjection` under
  `/api/v1/libraries/{libraryId}/presentations/{presentationId}/projection`, administrator only: read,
  correct by hand (evidence origin `manual`, review accepted, held until the file's bytes change), or reset
  to detection. A read returns the projection's `revision`; both writes name it (`expectedRevision`) and
  answer 409 `projection_evidence_changed` when anything about the projection changed since. A reset of a
  presentation none of whose files is available answers 409 `presentation_offline`. A write that waits
  more than ten seconds for other VR layout changes answers 503 `vr_layout_busy`; retry it. A layout change
  resets the presentation's rendering metadata to the defaults of the new layout. No Web page shows
  presentation projections yet, so Web has no control for them.

**API 0.4.0: clear generations** (breaking, acknowledged). `info.version` is 0.4.0. Writes
without the new required `clearGeneration` are refused. Core needs the user-data plugin's `home-rails.v6` and
`release-following.v2` for every user-data operation (0.4.0 of the plugin); without them every user-data
operation, reads included, answers 503 `user_data_upgrade_required` (release following:
`release_following_unavailable`). Web's writes and the native apps must send the parameter before
they reach this Core.

**Saved searches** add `GET /api/v1/saved-searches`, `PUT` and `DELETE
/api/v1/saved-searches/{savedSearchId}` and the `saved_searches` clear-generation category, additively. They
need the user-data plugin's `home-rails.v7` (0.5.0); offer them only when
`capabilities.userData.savedSearchesAvailable` is true. A v6 plugin's maps carry the other ten categories, and
clients already ignore missing and unknown keys.

**Search page saved searches** add the page `search` (the catalog search) when
`capabilities.userData.searchSavedSearchesAvailable` is true (user-data `home-rails.v12`); otherwise save the
search as a `scenes` page, as before. Its filters are the `searchCatalog` parameters `kind` (an array),
`sort`, `direction`, `qMode` and `description`, plus `library` and `contentCategory`. `GET
/api/v1/saved-searches` answers search pages only when the client lists the pages it reopens, for example
`?page=scenes,performers,search`; without `page` it answers scenes and performers, so a client with a strict
page enum keeps working.

**Saved clips** add `GET /api/v1/clips`, `PUT` and `DELETE /api/v1/clips/{clipId}` and the `clips`
clear-generation category, additively. A clip is `{id, sceneId, startMs, endMs, name, createdAt, updatedAt}`; a
put sends `{sceneId, startMs, endMs, name}` with `0 <= startMs < endMs <= 1000000000` (milliseconds) and a name of
1 to 200 bytes, under a client-chosen `clipId` (`[A-Za-z0-9][A-Za-z0-9-]{0,63}`), at most 500 per account. Clips
need the user-data plugin's `home-rails.v8` (0.6.0); offer them only when
`capabilities.userData.clipsAvailable` is true. Core answers each clip under the scene it now reads as, so after a
scene identity merge `sceneId` is the canonical scene: a scene's own clips are the items whose `sceneId` is that
scene's ID, and a rename sends the clip back as it was answered. A clip on a scene outside the caller's Account
Scope is left out, and a put naming one answers 404 `scene_not_found`. A put of a new clip past the 500 answers 409
`clip_limit_reached` (details: `category`, `limit`), as a new saved search past 100 answers 409
`saved_search_limit_reached`, over home-rails.v8; neither means user data is unavailable. Playing a clip plays its scene from
`startMs` and loops the range. A v7 plugin's maps carry the other eleven categories.

**Timed-action choices** use `GET /api/v1/timed-action-choices/{sceneId}` and `PUT` or `DELETE` on
`/api/v1/timed-action-choices/{sceneId}/{axis}`. Send `{variant}` on PUT, using `""` for the unnamed
script. Sync only if `capabilities.userData.timedActionChoicesAvailable` is true. Writes use the
`settings` generation. Reads and puts outside Account Scope return `scene_not_found` (404).

**Scene ratings** use `GET`, `PUT` and `DELETE /api/v1/libraries/{libraryId}/scenes/{sceneId}/rating` and
`GET /api/v1/libraries/{libraryId}/ratings` (newest first, `cursor` and `limit` as for favorites), and the
`ratings` clear-generation category, additively. A rating is the caller's own, 0.5 to 5 in steps of 0.5;
a read answers `{rating, updatedAt}`, both null when unrated. A put sends `{rating}` with the `ratings`
generation; a delete clears it. At most 5,000 per account: a new one past that answers 409
`rating_limit_reached`. Ratings need the user-data plugin's `home-rails.v10` (0.8.0); offer them only when
`capabilities.userData.ratingsAvailable` is true. A v8 or v9 plugin's maps carry the other twelve categories.

**Remove from Continue Watching.** Offer this action when `SystemInfo.userData.continueHide` is
true. It requires the user-data plugin's `home-rails.v11`. `hideContinueItem` sends
`DELETE /api/v1/libraries/{libraryId}/continue/{sceneId}` with the `resume` clear generation
and the account pin as `expectedAccount`. A 204 hides the scene from both Continue lists and
preserves its resume point for the scene page. The operation also succeeds when the row is
already hidden or absent. Any later resume write, including account sync or Undo through
`putSceneResume`, makes the scene eligible for Continue again.

**Hide watched scenes.** When `SystemInfo.userData.watchedFilterAvailable` is true, `listCanonicalScenes`
takes `watched=hide` and leaves the caller's watched scenes out of the page and the total: the newest 100 of the
history, and every scene really watched, however long ago. A lasting mark needs `activeWatchSeconds` in the
history a client sends, as the running total of the entry; a position alone never sets one. The length of a short scene
comes from the catalog, not from the client. At most 45,000 scenes are left out.
Send it for a signed-in account only, and not in a private session or while personalization is off. The answer is
personal (`private, no-store`): keep it in no shared cache. When the flag is missing or false, or the read answers
503, fall back to `excludeSceneId` with the newest history entries. A server without the flag ignores the
parameter and shows every scene. `cursor` works as before when a scene becomes watched between two pages.

**Mark as unwatched.** Offer this action with the same flag. `removeViewingHistoryEntry` sends
`DELETE /api/v1/history/{sceneId}` with the `history` clear generation and the account pin as `expectedAccount`.
A 204 means the scene is in neither the history nor the watched marks, under any ID it has had. Its resume point
stays, and the next viewing counts again. A mark outlives the history entry: for a scene that is not in the history,
ask `getSceneWatched` whether to offer the action.

- Categories (`ClearGenerationCategory`, canonical order): `resume`, `scene_favorites`,
  `entity_favorites.performers`, `entity_favorites.studios`, `entity_favorites.tags`, `playlists`,
  `history`, `settings`, `recommendation_feedback`, `release_following`, `saved_searches` (home-rails.v7),
  `clips` (home-rails.v8), `ratings` (home-rails.v10). `ClearGenerations` maps each the provider serves to a
  `ClearGeneration` (integer 0 to 999,999,999,999,999); clients ignore keys they do not know.
- Required query parameter `clearGeneration` (`ClearGenerationQuery`), the generation of the write's own
  category, on `putSceneResume`, `deleteSceneResume`, `hideContinueItem`, `putSceneFavorite`, `deleteSceneFavorite`,
  `putEntityFavorite`, `deleteEntityFavorite` (category `entity_favorites.<kind>`), `putUserSettings`,
  `deleteUserSettings`, `putPlaylist`, `deletePlaylist`, `recordViewingHistory` and `removeViewingHistoryEntry`. On
  `putRecommendationFeedback` and `updateReleaseFollowing` (`ClearGenerationChangeQuery`) it is required
  for every change but optional in the schema, because the reset and the erase are clears and take none.
  `AccountSyncMutation.clearGeneration` is required: the generation of the target's category.
  `AccountSyncRead` takes none.
- Missing: 428 `clear_generation_required`. Malformed (not 1 to 15 decimal digits, given twice, or in the
  sync body not a JSON integer in range): 400. Both come before `expectedAccount` (409 `account_mismatch`),
  Account Scope (404) and the plugin.
- A write made against another generation: 409 `user_data_erased`, nothing written, with
  `error.details.category` and `error.details.clearGenerations` (new optional `ErrorDetail.details`
  properties). Operations that already answered 409 `account_mismatch` document both under
  `UserDataConflict`.
- Header `Velvet-Clear-Generations` (RFC 8941 Dictionary of Integers, all ten categories in canonical
  order) on every answer the plugin gave: successes including 204s, reads, the 404s of reads that found
  nothing, and 409 `user_data_erased`. Core's own refusals before the plugin carry none. The Web gateway
  passes it through.
- `GET /api/v1/user-data` (`getUserDataStatus`): `200 {clearGenerations}` (`UserDataStatus`),
  `Cache-Control: private, no-store`. At sign-in, first resolve the account's storage choice.
  When `consentRequired` is set and sync is offered, check `GET /api/v1/user-data/consent`.
  Read generations only if server storage is available to this account. With sync off,
  a status read returns 403. A 503 leaves the storage choice unknown.
- `DELETE /api/v1/user-data` takes an optional `categories` (`ClearCategoriesQuery`, comma separated,
  unique known categories) to clear only those; `expectedAccount` is kept. Without it everything is erased
  and every category bumped. `DELETE /api/v1/history` and `DELETE /api/v1/favorites/{kind}` are unchanged
  in shape and bump their category. Clears take no generation.
- `AccountSyncResult.clearGenerations` (required) for read, applied and conflict.
- The user-data plugin's resources (`home-rails`, `release-following` and the legacy `state`) are no
  longer reachable through `getExtensionResource`/`putExtensionResource` (400 `invalid_extension` for every
  caller); only Core's typed operations reach them. No first-party client used that path for them.
- Header `Velvet-Account` (additive): on every user-data answer to a principal with an OIDC account (an
  OIDC user or one of its devices), the authenticated principal's account pin, 64 lowercase hex, exactly
  the value `expectedAccount` is compared with and the gateway's `/auth/user` `accountPin`. It comes with
  successes including 204s, reads, `GET /api/v1/user-data`, 409 `user_data_erased`, 409
  `account_mismatch`, and the 428 and 400 of the generation checks. Other principals get none. The Web
  gateway passes it through. Clients apply an answer to an account's local state only when it names
  that account.
- Optional `expectedAccount` query parameter (`ExpectedAccountWriteQuery`, additive) on every user-data
  write that lacked one: `putSceneResume`, `putSceneFavorite`, `putEntityFavorite`, `putPlaylist`,
  `recordViewingHistory`, `putRecommendationFeedback` and `updateReleaseFollowing` (removals already had
  it; `putUserSettings` and the account-sync apply take it in the body). Another account answers 409
  `account_mismatch` and a malformed value 400, after the `clearGeneration` checks and before Account Scope
  and the plugin. Their 409 is documented as `UserDataConflict` (either code).
- After a restore of the plugin's owned data, user data answers 503 `user_data_unavailable` until Core has
  advanced every account's clear generations (see [extensions](extensions.md#user-data-and-clear-generations));
  clients then learn the new generations from the next answer and drop their pre-restore edits.
- Client rules (category mapping, header parsing and serializing, adoption, effects) are the shared fixture
  `api/fixtures/clear-generation-cases.json`, synced to Web and the native fixture suites.

**Problem reports**. Additive. A person sends one report, on purpose, to the server they are signed in to. Core
never forwards it, and only administrators read it. How reports are stored, linked, kept and backed up is in
[`problem-reports.md`](problem-reports.md).

- **Discovery.** `getProblemReportStatus` (`GET /api/v1/problem-reports/status`). Show **Report a
  problem** only while `enabled` is true. Otherwise `reason` is `turned_off`, `not_permitted` (a media
  player credential, a service token, or a device token on a server with OIDC) or `unavailable`.
  `limits` holds every fixed limit and `parts` the accepted part names, in display order.
- **Account binding.** Every answer, including errors, names the account it was made for in
  `Velvet-Account`. A client uses an answer only if it was made for the account that is signed in. A
  report belongs to the account that opened the sheet. When that account ends (sign-out, a switch here
  or in another tab or window, a re-session, or Core refusing the account), the client:
  - closes the sheet and drops the draft, the frozen parts, the screenshot and the in-memory upload;
  - clears the diagnostics rings;
  - drops every problem-report cache.

  Send is bound to the account captured when the sheet opened, and **Core enforces it**. Every send
  names that account's pin, `expectedAccount` (the hex SHA-256 of `oidc` NUL issuer NUL subject, or
  `device` NUL id):
  - in the create body, and as a query parameter on each chunk, the finish and the delete of a sent
    report;
  - it is required; without it the send is 400;
  - Core answers 409 `account_mismatch` for any other account before anything is read or written.

  Treat a mismatch like an account change: retire the draft at once (close the sheet; drop the
  draft, frozen parts, screenshot and upload, without deleting the upload under the new account) and
  check the session again.

  Diagnostics rings take output by attribution. Output from work the app started is tagged with the
  account epoch it started in, and is kept only while that epoch is current. Untagged output (console,
  uncaught errors) is kept only until an account the page knew ends, and then not again until the
  next page load (or app launch). The first sign-in of a page load doesn't count as an ending. No delay
  makes a late callback the new account's.
- **Transport.** Send every report request only to the signed-in server's own origin. Follow no
  redirects (on Web, `redirect: 'error'`, with the origin checked when each request is sent).
- **Send.** Start with `createProblemReport`. It takes:
  - the description, at most 2,000 characters;
  - `platform`, using the journey-timing platform names;
  - `appVersion`;
  - the byte size of each part the person left on: `device`, `logs`, `errors`, `playback`,
    `screenshot`. A part that is switched off is never declared or sent.

  Each size is capped before any sum, so a huge size is refused rather than wrapping. Creating a report
  replaces the account's own unfinished upload. An `appVersion` that isn't a numeric version (or
  `dev`), or that a rule would change (an address), is stored as `unknown`.

  Then send each part with `uploadProblemReportPart`, as `application/octet-stream`, uncompressed, in
  chunks of **exactly** `chunkBytes` (768 KiB). Only a part's last chunk is shorter, and it ends the
  part (otherwise 400 `problem_report_chunk_size`). Each chunk's `offset` is the number of bytes of
  that part already received. A 409 `problem_report_offset_mismatch` puts the offset to resume from in
  `error.details.receivedBytes`. Sending the same bytes again at an offset already received counts as a
  retry and is accepted.

  Finish with `finishProblemReport` before `receiveBy`, 30 minutes after create. After that, chunks and
  finish answer 410 `problem_report_expired` and the upload is deleted. Finishing claims the report
  under a two-minute lease:
  - a second finish while the first holds the lease gets 409 `problem_report_finishing` with
    `Retry-After`;
  - once the lease has run out (the finish crashed), the next finish continues the same upload;
  - a finish of a report that was already received answers the same receipt again, so a finish whose
    answer was lost is safe to repeat;
  - a 503 `problem_reports_busy` with `Retry-After` keeps the upload, so finish it again;
  - a finish that outlived its lease is answered as the report is now: the receipt if another finish
    received it, or 409 `problem_report_finishing` with `Retry-After` while it is being received
    again. Keep the upload and finish it again.
- **Resume.** When a chunk or finish answer is lost, keep the upload id, reference code and each
  part's received bytes in memory, and resume from there. Never retry a create or finish without the
  person asking. Keep the unsent report in memory until the app closes, so the person can send it
  again. Nothing is queued on disk.

  The upload belongs to exactly one submission: a fingerprint of the description, the app version,
  the parts switched on and every byte of each. If the person changes anything after a failed send,
  that's a different report:
  - delete the old upload (`deleteOwnProblemReport` with its reference code), then create a new one;
  - never resume the old upload, which would publish what they took out.

  Delete a left-behind upload when the sheet closes too.

  Start a new report on:
  - 410 (`problem_report_expired`, or `problem_report_failed` when the server failed the upload);
  - 404 `not_found`;
  - a finish answered 422 `problem_report_invalid` or 500, both of which fail the upload.
- **Parts are typed.** `device`, `logs`, `errors` and `playback` are UTF-8 JSON objects that hold
  **only typed values**, never free text. The schema is the shared fixture
  `api/fixtures/problem-report-schema.json`, which Core generates from its own declaration and which
  Web syncs; load it in the native fixture suites too. Its keys:
  - `parts`: each part as a tree of nodes. An `object` keeps only its `fields` (and is dropped when a
    `required` field doesn't survive), an `array` holds at most `maxItems` (more fails the part), a
    `string` is one of its `enum` or in its `format`, an `integer` or `number` lies between `minimum`
    and `maximum`, a `boolean` is a boolean, and `anyOf` takes the first alternative that holds.
  - `formats`: the string formats as regular expressions both Go and JavaScript read the same way
    (`time`, `uuid`, `requestId`, `code`, `version`, `locale`, `routePattern`).
  - `events`: the closed list of event codes, version `version`. Each names its `source` module, its
    `level` and the only `fields` it may carry, each with its type (a `fieldTypes` name).
  - `errorCodes`: per error source, what an error entry's `code` may be.
  - the closed lists a node names in `list`: `apiErrorCodes` (every error code Core's API answers,
    generated from Core's source), `playbackFailureReasons`, `jobFailureCodes` and
    `sessionFailureCodes` (the snapshot's), and `routes` (Core's own API routes). A code not on its
    list becomes the node's `fallback`, `other`, whatever it said.
  - `cases`: parts as a client could send them, with the exact cleaned output, the number of values
    dropped, and the session and request ids collected. Your sanitizer must give the same.

  A value the schema doesn't hold is **dropped, never rewritten** (a code off its list is the one
  exception: it becomes `other`): a field it doesn't list (a name like `alice.private.example` would
  carry a value of its own), a value of the wrong type, a number out of bounds, a string not in its
  enum or format. Every bound is operational (a console count at most 1,000, `droppedEntries` at most
  the ring's size, a position at most about 4 h 39 min), and no integer of 2^24 or more is kept
  anywhere, since every such number is an IPv4 address's shape (2130706433 is 127.0.0.1). An integer
  is any finite, mathematically integral value in bounds, whatever its JSON form: `1000`, `1000.0`
  and `1e3` are the same. A string in a format is also kept only when no
  redaction rule, the server's own names included, would change it: a request ID that is an address,
  or a version that is the server's IP, is dropped. A version field keeps a reduced browser version
  (`131.0.0.0`). Numbers go only where the schema has a number. Ask for a schema addition rather than
  sending new names. Never send a title.

  What each part holds:
  - **device**: `platform` (the journey-timing platform names), `os` and `browser` families,
    `osVersion`, `appVersion` and `browserVersion` as numeric versions, `deviceClass`,
    `presentationClass`, `capabilities` (`mediaSource` and `webxr` booleans; codecs as a boolean or
    `probably`, `maybe`, `no` or `not_collected`; `maxWidth` and `maxHeight`), `screen` (bounded
    sizes and pixel ratio), `locale` (BCP 47 language, script and region only) and `discreetMode`.
    There is no user agent and no build.
  - **logs**: `eventsVersion` (send the fixture's `version`, now 2), `windowMinutes`,
    `droppedEntries` (at most 2,000) and at most 2,000 `entries`. An entry is `time`, `level`, `source`, `event` and `fields`. The `event`
    must be in the list, and its `level` and `source` must be the ones the list gives, or the entry is
    dropped. `fields` holds only that event's typed fields.
  - **errors**: at most 50 `entries` of `time`, `source` (`server`, `player` or `app`), `code` (what
    `errorCodes` gives for the source: an API error code Core answers or a playback failure reason,
    else `other`, or `uncaught_error` / `unhandled_rejection`), and optionally `status`, `route`,
    `requestId` and `errorClass`.
  - **playback**: `current` (`sessionId`, `sceneId`, `renditionId`, `positionMs`, `playerState`,
    `lastError` as a playback failure reason or `other`) and at most 5 `recentSessions` (`sessionId`
    required, `sceneId`, `renditionId`, `intent`, `startedAt`). Core keeps `positionMs` only within
    the owned session's own media duration, as Core measured it.

  **Request ids are Core's.** Core answers every request with `Velvet-Diagnostic-ID`, its own id for
  that request, whatever `X-Request-ID` the client sent (that one is still echoed for the client's
  own correlation). A `requestId` in a report is the `Velvet-Diagnostic-ID` of an error answer. Core
  keeps one only when it is an id Core issued to the sender for an error it still remembers, and the
  snapshot names only Core's own ids. An id a client chose never reaches a report. Through the Web
  gateway, the header is forwarded.

  The event codes, version 2:

  | Event | Source, level | Fields |
  | --- | --- | --- |
  | `api.request_failed` | api, error | `status`, `code`, `route`, `requestId` |
  | `api.network_failed` | api, error | `route`, `reason` (`offline`, `timeout`, `aborted`, `dns`, `tls`, `refused`, `other`) |
  | `playback.session_started` | playback, info | `intent` |
  | `playback.start_failed` | playback, error | `reason` |
  | `player.media_error` | player, error | `mediaError`, `provider` |
  | `player.recovery_started` | player, warn | |
  | `player.recovery_failed` | player, error | |
  | `app.uncaught_error` | app, error | `errorClass` |
  | `app.unhandled_rejection` | app, error | `errorClass` |
  | `console.warning` | console, warn | `count` |
  | `console.error` | console, error | `count` |
  | `network.offline` | network, warn | |
  | `network.online` | network, info | |

  **Never copy a message.** Console output contributes only a count: one `console.warning` or
  `console.error` entry a minute, its `count` raised for each call. An unhandled error keeps only its
  class name when it is in `fieldTypes.errorClass` (`TypeError`, `NetworkError`, `AbortError`, ...),
  else `other`; never its message or stack. An API error is its code, status, route and Core's
  diagnostic id. A fetch that never got an HTTP answer is `api.network_failed` with its route and the
  closest reason the platform can tell (Web can tell only `offline`, `timeout`, `aborted` and
  `other`).

  **A route is a pattern, never a concrete path:** the method and the operation's path template as
  the OpenAPI document writes it (`GET /api/v1/scenes/{sceneId}`), which the generated SDKs know for
  every call. A route is kept only as one of the fixture's `routes`, Core's own, written as Core writes
  it (parameter names may differ), on Core and clients alike; any other is dropped.

  The screenshot is a PNG or JPEG of at most 3 MiB and at most 5,120 px on its long edge. The server
  re-encodes it at a 2,560 px long edge with no metadata, and while it is busy it answers 503.

  Logs, errors, device and playback total at most 1 MiB, and the whole report at most 4 MiB. An
  upload's chunks are stored unchecked until the finish validates them, and are deleted with an
  upload that expires (within 35 minutes of its creation) or when the finish stores the parts.

  The server checks every part against the same schema and returns how many values it dropped in
  `serverRedactions`. A non-zero count is a client bug to fix, not a refusal. A part that isn't a JSON
  object, or holds more items than the schema allows, is left out and named in `droppedParts`; the
  report is kept.
- **Sessions.** The server snapshot has a session section only for sessions the sender owns. In the
  stored playback part:
  - an owned session's scene and rendition ids are replaced by Core's own for that session, and an id
    the client left out stays out;
  - every id of any other session is removed.

  In discreet mode, clients leave out scene ids. In the snapshot, a session's GPU is its backend and
  index (`vaapi#0`), never a device path or model.
- **The description** is the only free text a report carries, at most 2,000 characters. Say under the
  box who can read it ("Don't include passwords or private details. Admins of your server can read
  this."). Clients redact it before showing what Send will send, and Core redacts it again, as best
  effort, with the rules and cases in `api/fixtures/problem-report-redaction-cases.json` (synced to
  Web; load it in the native fixture suites too):
  - `cases` are text inputs with the exact expected output, with `serverHosts` where the case names
    the server;
  - `generatedCases` is the generated property corpus of description lines: a seed, a count and the
    SHA-256 of every output. Port Core's `generated_cases_test.go` step for step (xorshift32 from the
    seed, the same picks in the same order), assert that no generated secret survives, and match the
    digest. That proves your output is byte-identical to Core's on thousands of generated lines;
  - `genericTopLevelDomains`, `fileExtensionLabels` and `codeReceiverLabels` define the only two
    code shapes a dotted name may have (see below).

  **Fail closed.** Anything the rules can't confidently classify as safe is redacted:
  - **Hostnames.** Every dotted name whose last label is letters (any script) or punycode (`xn--`)
    is a host, in any case, with or without a trailing dot or a port (`café.local`, `nas.рф`,
    `xn--e1afmkfd.xn--p1ai`, `NAS.HOMELAB.`). Only two code shapes are kept:
    - a file name, whose last label is in `fileExtensionLabels` (`main.go`, `index.html`);
    - a two-label code property with no port: a `codeReceiverLabels` first label, and a last label
      not in `genericTopLevelDomains` (`user.name`, `regex.test`; but `user.home`,
      `user.name:8080` and `app.alice.test` are hosts).
  - **Addresses** in every form inet_aton reads: hex or octal parts (`0x7f000001`, `0177.0.0.1`), a
    whole address as one number of at least 2^24 (`2130706433`), and a short decimal form
    (`127.1`, `10.0.1:8080`) that starts with 127, has a port, or follows `@` or `/`. IPv4-mapped
    IPv6 in either notation (`::ffff:127.0.0.1`, `::ffff:7f00:1`).
  - **Encoded runs.** Each token holding `%XX` or JSON escapes (`\uXXXX`, `\/`) is decoded
    completely. JSON escapes are read once, then percent-encoding while `%XX` remains, at most four
    layers. The decoded text replaces the token, and the rules then read the whole decoded text, so
    `password%3D little-secret` is caught across the space. A run that can't be read completely is
    `[redacted]` whole: an invalid byte or escape, a lone surrogate, more than four layers, more
    than 4,096 bytes, or a decoded control character (a Windows path read as JSON escapes,
    `\\nas\share\u2a2fx`).

  The order matters, so mirror it exactly:
  1. NFKC-normalize the text, fold Unicode spaces to a plain space, and remove every
     Default_Ignorable_Code_Point (zero-width characters, bidi controls such as U+200E and U+202E,
     the soft hyphen U+00AD, the combining grapheme joiner U+034F, variation selectors), so none
     splits a word.
  2. Decode each encoded token completely, as above, from the text as it came, and normalize the
     decoded form.
  3. Run the rules in their table order: cookie, folded authorization, authorization, bearer, JWT,
     URL, query, grant, resource, user info, email, device code, token value, secret value, PIN,
     home path, Windows home path, UNC path, bracketed IPv6, IPv4-mapped, IPv4, inet_aton IPv4,
     IPv6, localhost, hostname, base64, opaque.
  4. Within a rule, a match its exception rejects (a file name, a short number) must not shadow the
     secret beside it. Resume the search right after the rejected secret, with its last character
     as context: in `see a.txt xysnqh.org`, the host is still found. A match the search finds
     starting in that context character is no match: search again one character on. Find matches
     as you use them, so the work stays linear.
  5. Replace the user's own server's names with `[server]`, as **complete hosts only**: no label
     character or label-continuing dot may follow or precede. `media` is never in
     `media.alice.example`. Knowing more names must never redact less, which the shared property
     test checks on every case.

  Server names: one terminal dot is dropped first; then each must fit DNS limits (253 characters and
  labels of 1 to 63, in ASCII form) or be an IP address; at most 8, compiled once. Each is matched in
  its Unicode and its punycode form; the codec is RFC 3492, with vectors in Core's and Web's tests.
  Web uses the signed-in origin; Core uses the request host, the gateway's `Velvet-Public-Host`,
  the external playback origin and the identity provider.

  Some rules to mirror exactly:
  - an `Authorization` header folded onto continuation lines goes whole, as cookies do;
  - a secret keyword is a word of its own after any non-alphanumeric character, `_` included
    (`db_password=`, `PG_PASSWORD=`);
  - user info without a scheme goes with its host (`alice:hunter2@nas.lan` becomes
    `[secret]@[host]`, or `[secret]@[server]` for the server's own name);
  - home paths match in any case (`/Users`, `/users`, `/HOME`, `/Users//alice`, `C:\USERS`,
    `D:\Documents and Settings`), Windows ones with or without the drive, and with doubled
    (JSON-escaped) backslashes;
  - a UNC path goes whole, to its last component. Its components may hold spaces but never end in
    one, backslashes may be doubled, and it never starts right after a drive's colon;
  - emails and hosts may be Unicode or punycode.

  Core returns how many values it still replaced in the description within `serverRedactions` too.
- **Limits.** 5 reports an hour and 20 a day per account. The server holds at most three unfinished
  uploads (16 MiB in all, counting bytes still being received) and 2,000 received reports. Refusals are
  429 with `Retry-After`:
  - `problem_report_rate_limited`;
  - `problem_report_in_flight`, while this account's last report is being finished;
  - `problem_reports_busy`.

  Quotas count each report's description, parts and snapshot.
- **Sent reports.** `listOwnProblemReports` lists the caller's received reports: reference code, times
  and parts. `deleteOwnProblemReport` deletes one by reference code. Reference codes (`VLV-XXXX-XXXX`,
  Crockford Base32) are handles to quote to the administrator, never secrets.
- **Administrators.** All of these are audited on every read, download and delete:
  - `listProblemReports`, at most 200 a page, with `nextCursor` loading more. The cursor names where a
    page ended by time and id, so the next page follows even after that report was deleted;
  - `getProblemReport`, which returns the description, part sizes and the server snapshot (build and
    health, job queue, this account's error answers from the last 15 minutes or named by the report's
    request ids, and the sender's own sessions);
  - `getProblemReportPart`;
  - `downloadProblemReport`, a `velvet-report-<code>.zip` where `sections` chooses the snapshot
    sections;
  - `deleteProblemReport` and `deleteAllProblemReports`;
  - `getProblemReportSettings` and `putProblemReportSettings`. Reports are on by default. Retention is
    14 days (1 to 90), 20 reports per account (5 to 100), and 500 MiB in all (100 MiB to 5 GiB).

  A report names its account only by `account`: a 12-character label keyed with a server secret, the
  same for every report from one account, and not reversible to the account. Only a send creates the
  secret, never a read. If it goes missing while reports exist, Core answers 503 until it is restored. Session and request ids
  can still link a report to its sender in records that hold them; see
  [`problem-reports.md`](problem-reports.md).

**API 0.4.0: stereo previews — `preview_stereo` asset type**.
`GeneratedAsset.type` gains `preview_stereo`, the 3D preview of a stereo scene. Without it, one stereo row
made the generated Swift `GeneratedAsset.ModelType` and Kotlin `GeneratedAsset.Type` fail to decode the
whole admin asset list, the single read and regenerate (acknowledged). Scene lists gain, additively,
`previewSource`, `stereoPreviewState`, `stereoPreviewUrl` and `stereoPreview` (`StereoPreviewLayout`,
`crop` `centre` or `full_eye`). The public seek request does not accept the new type.

**Studio square marks — the `mark` artwork role**.
`CatalogEntity` and `CatalogEntitySummary` gain, additively, `markUrl` and `markTone` beside
`artworkUrl` and `artworkTone`: a studio's ready square mark and how a transparent one reads (the logo's
tone rule; set a `dark` one on a light plate). Both are absent when the studio has no mark, and Core never
stands an image in for one: a client shows the mark, else a monogram from the name below about 48 px, else
the letterboxed logo on a square tile of about 96 px or more, and keeps the wide logo in headers.
`ArtworkRole` gains `mark`, so a studio's mark reads, selects, uploads and resets through the artwork
operations (acknowledged enum addition). A response carries `mark`
only for a request of that role. `CatalogArtwork.cropRejected` (a studio's mark only) and the
administrator operations `PUT` and `DELETE
/api/v1/libraries/{libraryId}/artwork/studio/{studioId}/mark/crop-rejection` (`rejectStudioMarkCrop`,
`undoStudioMarkCropRejection`) reject, and undo the rejection of, the emblem Core cut from a studio's
logo; a rejection holds for the studio until it is undone.

**Personalization PIN**. Additive.

- `GET /api/v1/account/personalization-pin` (`getPersonalizationPinStatus`, catalog:read): `{required}`,
  whether the deployment-wide PIN is configured. Clients skip the prompt when it is not.
- `POST /api/v1/account/personalization-pin/verify` (`verifyPersonalizationPin`, catalog:read): body
  `{pin}` (1-64 characters) answers `200 {valid}`, `400 invalid_request`, `409
  personalization_pin_not_configured` (never `valid: true` for arbitrary input), or `429
  personalization_pin_rate_limited` with `Retry-After`. Incorrect PINs are budgeted per principal (10 per 15
  minutes) and per direct client address (30 per 15 minutes, not charged to the configured Web gateway
  peer, which limits each browser address itself); a correct PIN spends neither budget and restores
  neither. Both answers are `Cache-Control: no-store`.
- Clients validate both answers at runtime and fail closed: skip the prompt only on `required === false`,
  switch on only on `valid === true`, and treat 409 as not-configured only with the
  `personalization_pin_not_configured` code (then re-read the status). Anything else leaves
  personalization off and shows an error.
- The PIN is a client deterrent, not an access boundary; no other operation checks it. Server
  configuration: `VELVET_PERSONALIZATION_PIN` or `VELVET_PERSONALIZATION_PIN_FILE` (see
  [deployment](deployment.md#personalization-pin)).

**Content category**. Additive.

- New optional query parameter `category` (`ContentCategory`: `straight`, `gay` or `trans`; omit for
  all) on `listCanonicalScenes`, `listRecommendationCandidates`, `listAccountRecommendationCandidates`,
  `listEntityRecommendations` and `listCatalogEntityDirectory` (performers only; another kind with a
  category answers 400). Core drops what the category hides inside the query, so pages stay full. The
  scene and recommendation cursors are bound to the category; reusing one under another category
  answers 400. `listRelatedScenes` and search take no category. No response schema or enum changed.
  The rule and its fixture: [recommendations](recommendations.md#content-category).

**Featured categories**. Additive.

- `GET /api/v1/libraries/{libraryId}/featured-categories` (`listFeaturedCategories`, catalog read, optional
  `category`) returns `{items: [{tagId, name, tagIds, sceneCount, studioCount, pinned, cover: {sceneId,
  artworkUrl} | null}], limit, overlapThreshold, computedAt}` from one stored snapshot row plus the curation.
  - A background run, one library at a time, stores it per library and content type. It defers while
    playback streams or resources are short, without holding its slot, and runs anyway after 30 minutes. It
    reads in bounded pages, holding no connection between them, and pauses between pages while playback or
    pressure lasts, so a forced run makes progress without competing at full speed. It runs when a library has no result, nightly, after a large change (scene link writes since
    the snapshot, or a move in the scene count, of 5 % and at least 500) and after any curation change.
    `computedAt` is null before the first run.
  - A tile is a tag family. Tags merge only by exact normalization (case, accents, punctuation, spaces,
    bracketed age ranges), a reviewed spelling and equivalence table, and provider aliases; never by parent
    links or by dropping words.
  - Only genre-type families qualify (StashDB category, else a reviewed fallback list and word rules).
  - Families with more than one scene come first, ordered by `ln(1 + sceneCount) × ln(2 + studioCount)`
    (ties by the most-used member's folded name, then its tag ID). A family overlapping an earlier pick by at
    least `overlapThreshold` (shared ÷ smaller set) is skipped.
  - Pinned families come first as the calculation counted them. A family holding a hidden tag is never shown,
    pinned or not.
  - `sceneCount` counts distinct scenes with any of the family's tags, without the scenes the content type
    hides or merged into another, as of `computedAt`. It is not the count a viewer's own filters leave.
  - `tagIds` lists at most 50 members; `listCanonicalScenes` `featuredCategory=<tagId>` opens the whole family.
- `GET`/`PUT .../featured-categories/curation` (administrator only): `{limit (1–200, default 60),
  overlapThreshold (0.3–1, default 0.7), pinned, hidden}` as a deployment setting per library.
  - Pinned and hidden IDs must be tags of the library, never both, and pins may not exceed `limit` (400
    `invalid_featured_categories`).
  - A pin sharing a family with a hidden tag answers 400 `featured_categories_conflict`, naming both.
  - Any change starts a recalculation.
- `GET .../featured-categories/status` (`getFeaturedCategoryStatus`, administrator only): `{computedAt,
  running, lastStartedAt, lastFinishedAt, lastOutcome, lastError}`. Runs are coordinated durably: a
  two-minute lease, kept by the database's clock and renewed while the run goes, lets one server recalculate
  a library at a time, and a crashed holder frees it within one lease. Every claim advances an epoch that
  the snapshot write checks, so a run that lost its lease cannot publish. A snapshot is replaced only by one
  computed from the same or a newer catalog generation and curation revision (each save gets the next
  revision from the database, in the write itself). A write refused that way is reported as a failed run
  and one more run is queued. A run that ends while its library is still due, such as after a save on
  another server, runs once more. An installation restore clears this derived state so every library is
  recalculated.
- `listCanonicalScenes` takes `featuredCategory` (a family named by any member tag, in any content type,
  and still after a recalculation picks another name; every member) and `anyTagId` (up to 50 tags, any of
  them). A `featuredCategory` that is not a UUID, or more than a list's published bound, answers 400.
- Tag claims: a stash-box scene's `tags` entries may carry `aliases` and `category: {id, name, group}`.
  Core stores them as the tag's `aliases` and `category` claims.
- The recalculation records no operational job, because `OperationalJobType` is a published enum.

**Performer recommendations**. Additive.

- `GET /api/v1/libraries/{libraryId}/entities/{entityId}/recommendations` (`listEntityRecommendations`,
  catalog read) returns a `RecommendationPage` of scenes related to a performer. It takes the same `seed`,
  `video`, `cursor` and `limit` (1–100, default 60) as the other recommendation operations, and answers
  409 `recommendations_changed` the same way. Items use the existing `shared_performers`,
  `shared_studios` and `shared_tags` reasons and the `related` source; no enum gained a value. A scene
  that features the performer is never returned, and there is no recent or exploration padding, so the
  page can be empty. An entity that is not a performer of that library answers 404
  `catalog_entity_not_found`; a missing library answers 404 `not_found`. Core stores nothing about the
  caller; account exclusions and recommendation feedback stay with the client. See
  [recommendations](recommendations.md).

**Media player credentials**. Additive. Every answer is `Cache-Control: no-store`.

- `GET /api/v1/account/device-credentials` (`listDeviceCredentials`) returns `{items}` of
  `DeviceCredential` (`id`, `deviceName`, `purpose` `general` or `deovr`, `createdAt`, `lastUsedAt`
  or null, `expiresAt`): the account's unrevoked, unexpired credentials, newest first. Never a code.
- `POST /api/v1/account/device-credentials` (`createDeviceCredential`) takes `deviceName` (1–100),
  `purpose` (default `general`) and `expiresInDays` (general 1–365, default 180; deovr 1–30, default
  30) and answers 201 `{credential, username, code}`. The code (`xxxx-xxxx-xxxx`) is shown only
  here. 409 `device_credential_limit` past 20 general or 3 deovr credentials; 429
  `device_credential_rate_limited` past 30 creations an hour per principal.
- `DELETE /api/v1/account/device-credentials/{credentialId}` (`revokeDeviceCredential`): 204, or 404
  `device_credential_not_found`.
- `GET /api/v1/account/device-credentials/current` (`getCurrentDeviceCredential`): for the Web
  gateway's protocol adapters only (the gateway never forwards it for browsers). With the protocol
  service token and the `Velvet-Device-Credential`, `Velvet-Device-Protocol` and
  `Velvet-Device-Source` headers it answers the credential and the owner's `accountId`; the same
  headers make any catalog read, playback or user-data operation run as the owner. Failures answer
  401 `authentication_required`; repeated wrong guesses 429 `device_credential_throttled`.
- Only an OIDC user manages credentials; device tokens and device credentials get 403
  `device_credential_forbidden`. 503 `device_credentials_unavailable` without
  `VELVET_DEVICE_CREDENTIAL_KEY`. Security model: [deployment](deployment.md#media-player-credentials).
- Audit events of a device credential's requests carry `actorKind` `device_token` and `actorRole`
  `device` under the owner's subject digest (the published enum has no new value).
- Additive: `POST /api/v1/admin/device-credentials/revoke`
  (`revokeAccountDeviceCredentials`, administrators and the protocol service) revokes every
  credential of `{accountId}` and answers `{revoked}`. For the protocol service only,
  `getCurrentDeviceCredential` and every request presenting a credential now answer `401
  device_credential_unusable` for a credential that exists but cannot be used, and `503
  device_credentials_unavailable` for a store outage or missing key; a wrong guess stays `401
  authentication_required`. `Velvet-Device-Source` may be an IPv6 /64 prefix.
- Additive: `revokeAccountDeviceCredentials` is for administrators only.
  `POST /api/v1/device-credentials/logout-revocations` (`revokeDeviceCredentialsOnLogout`, protocol
  service token only) takes `{logoutToken}`, the identity provider's back-channel logout token,
  verifies it in Core and revokes the credentials of the account its issuer and subject name;
  `{revoked}`, `400 invalid_logout_token`, `409 logout_token_replayed`, `503
  logout_revocation_unavailable`. New optional server setting `VELVET_OIDC_LOGOUT_CLIENT_ID`.

**Paired media players**. Additive. Every answer is
`Cache-Control: no-store`; OIDC users only (`403 device_credential_forbidden` for devices) unless
noted.

- `DeviceCredential` gains optional `paired` (a player paired by code or QuickConnect, which holds its
  own token), `clientName` and `clientVersion`. A paired player's `expiresAt` moves to 90 days after
  each use.
- `POST /api/v1/account/device-pairings` (`createDevicePairingCode`): 201 `{code, expiresAt}`, a
  one-time `xxxx-xxxx-xxxx` code valid for 15 minutes. 409 `device_pairing_limit` past five unused
  codes; 429 `device_credential_rate_limited` (shared with `createDeviceCredential`).
- `POST /api/v1/account/device-pairings/quick-connect/approve` (`approveQuickConnect`): `{code}`, the
  six digits a player shows; 200 `{clientName, deviceName}`; 404 `quick_connect_code_not_found`; 429
  `quick_connect_rate_limited` (per user, and per client address).
- `POST /api/v1/account/device-credentials/revoke-all` (`revokeAllDeviceCredentials`): `{revoked}`.
- `GET /api/v1/admin/device-credentials` (`listAllDeviceCredentials`, administrators): `{items}` of
  `AdminDeviceCredential` (`DeviceCredential` plus `accountId`).
  `DELETE /api/v1/admin/device-credentials/{credentialId}` (`adminRevokeDeviceCredential`): 204 or
  404 `device_credential_not_found`.
- `downloadRenditionOriginal`: a player acting for its owner may download only while the owner's
  effective client policy allows downloads and original media. Offline grants refuse players.

**Offline playback grants and the policy account id**. Additive.

- `EffectiveClientPolicy.accountId` (optional): the caller's account, the same value as the offline
  authorization context `subject`. Absent from the administrator preview.
- `POST /api/v1/offline-playback-grants` (`issueOfflinePlaybackGrant`, media:download): issues or
  refreshes the ES256 offline playback grant (`typ: velvet-offline-grant+jwt`, same key and `kid` as
  the download authorization) for one downloaded rendition on one installation. Needs an unexpired
  download authorization for the exact content. Lifetime: the smallest of 7 days, the download
  authorization, policy retention and 30 days; `refreshAfter` is halfway.
- A client that supports local progress sends `Velvet-Offline-Progress: v1` when issuing or
  renewing the grant. If the account supports sync and Core confirms the clear generations,
  the signed payload includes `progress` with integer `resume` and `history` generations.
  Without that claim the playback grant gives no progress permission.
- `POST /api/v1/offline-playback-grants/status` (`checkOfflinePlaybackGrants`): `active`, `revoked`
  (reason `revoked`, `authority` or `policy`), `expired` or `unknown` per grant id. A grant is revoked
  when it, or a later grant for the same installation and rendition, was revoked.
- `POST /api/v1/offline-playback-grants/revoke` (`revokeOfflinePlaybackGrants`): the account revokes
  listed grants, one installation's, or all of its own. `POST /api/v1/admin/offline-playback-grants/revoke`
  (`adminRevokeOfflinePlaybackGrants`): an administrator revokes an account's grants. Issue (300 an
  hour) and revocation (30 an hour) are rate limited per principal (`429 offline_grant_rate_limited`).
- `AuthorizationAuditEvent.target` (optional): what an audited action applied to, as opaque ids and
  a count (grant revocations record the account, installation and number revoked).

**Device downloads**. Additive. A converted copy for a device that cannot play the original.

- `POST /api/v1/scenes/{sceneId}/renditions/{renditionId}/device-downloads` (`createDeviceDownload`,
  media:download) takes `{installationId, capabilities, xrMode?, flatEyeMode?}`. The server plans it like
  a playback session (always remuxed or converted) and packages the whole title as fMP4 VOD HLS with an
  I-frame playlist. Policy: downloads, offline storage and the `offline` class; original media is not
  needed. It counts against the download quota. 202 new, 200 the same download with a new link (the
  old link stops). `masterPlaylistUrl` comes only in this answer.
- `GET /api/v1/device-downloads/{downloadId}` (`getDeviceDownload`): `state` (`preparing`, `ready`,
  `failed`, `ended`), `progress`, `expiresAt`, and `contentSha256`/`sizeBytes` once ready.
  `DELETE` (`deleteDeviceDownload`) ends the link and removes the server copy; call it when done.
- `GET|HEAD /api/v1/device-download-files/{token}/{file}`: no account credential. The 43-character link
  secret is in the path because a system download task cannot add headers or run a resource loader
  for every request, and must resume after the app restarts. It is random, stored only as a digest,
  scoped to one package, expires with it (at most 72 hours, never past retention), and every fetch
  re-checks revocation and the current policy. Playlists use relative URIs; segments take byte ranges.
  425 `download_preparing`, 409 `download_failed`, 403 `download_revoked_by_policy`, 404 otherwise.
- Bounds: 2 preparing and 8 held per account, 8 preparing per server (429 `device_download_limit`).
  Download conversions use at most half the encoder slots and may run two hours. The same rendition and
  capabilities reuse the account's download, and finished packages share the package cache.
- Revoking an installation's or the account's offline playback grants also ends their downloads.
- `issueOfflinePlaybackGrant` takes optional `deviceDownloadId`: the grant binds the copy's
  `contentSha256` and `sizeBytes` and needs no original media; status checks apply the same rule.
  A converted and an original download of one rendition on one installation share a grant.

**API 0.3.0: Account Scope for account sync, and the 0.2.x behavior changes**.
Behavior changes existing clients can observe; no breaking schema change, still `/api/v1`.

- `/account-sync` and `/account-sync/apply` are Account Scope checked. A `resume`, `scene_favorite`,
  `history` or `entity_favorite` value for an item the caller can no longer see comes back as
  `{"id": "<target id>", "unavailable": true}` plus the one timestamp the stored record carries, so clients can
  still order and reconcile it: `updatedAt` for a resume, `createdAt` for a scene or entity favorite and
  `viewedAt` for history. No title, artwork or library detail is kept. Playlist values carry the same Unavailable Entries as a
  playlist read. An apply that newly names an out-of-scope item is refused with the same 404 a missing id
  gets. A playlist item may omit `sceneId` when it echoes an Unavailable Entry the playlist already holds.
- The 0.2.1 refusals of claims under a configured provider's key and the 0.2.2 match-evidence hints
  are part of this version. Clients that target 0.3.0 should expect all three.
- A stash-box studio search no longer applies its claims unless the match is exact. The run ends
  `match_review_required` instead. No schema changes.
- `SceneMetadataMatchEvidence.folderPaths` is documented correctly: it holds source-relative file paths,
  including filenames. The endpoint has always returned them.

**API 0.3.0 addition: the operator chooses when existing scenes are searched**.
Additive.

- Discovery follows the provider's declared scene discovery, reported as `MetadataProvider.sceneDiscovery`,
  including connections under custom keys. TMDB requires an effective `contentType` of `film` for
  every discovery, refresh and manual lookup. Direct runs for non-film titles return 400
  `invalid_job_request`. Queued work checks the current type again before contacting the provider.
- Setup, enabling, reconnecting and inheriting a provider no longer search the library's existing scenes,
  presets included. `searchExisting` (default `false`) on `setupMetadataProvider` and
  `updateMetadataProviderPolicy` asks for that search; a provider without scene discovery answers 422
  `metadata_discovery_unsupported`. Newly scanned titles use eligible providers and location preferences.
- `searchMetadataProviderExistingScenes` (`POST .../metadata/providers/{providerId}/discoveries`, 202
  `MetadataDiscoveryQueue`) queues the same search later. It answers 409 `metadata_provider_not_enabled`
  for a disabled or outbound-off provider and 422 `metadata_discovery_unsupported` without scene discovery.
- Portable catalog import from another Velvet keeps the source's discovery state. `enrichMissingProviderAliases`
  is deprecated and ignored, and `metadataLookupCount` is always 0 there.
- Stash imports (`applyStashImport`, `applyStashConnection`) have no discovery state to keep. They enroll each
  imported title with every eligible, enabled, outbound provider that declares scene discovery,
  unless the scene already carries that provider's alias (its key, or the `stash-box:<endpoint host>:scene`
  namespace of its endpoint). `metadataLookupCount` reports the new enrollments.
- A provider whose refresh policy is `on_interest` still runs its discovery searches.

**API 0.3.0 addition: scene-data linking in Match Review**. Additive.

- Applying a scene's provider claims no longer drops a provider studio that differs from the scene's
  studio, or a studio or performer whose name two or more local entities share. Each becomes a Match
  Review item on the scene: `MetadataMatchCandidate.kind` is `studio_conflict`, `studio_tie` or
  `performer_tie` (search candidates are `identity`), and `localEntities` (`id`, `kind`, `name`,
  `sceneCount`) names the scene's current studio or the tied local entities. `externalId` (the whole
  provider ID, up to 191 bytes) and `displayName` are the provider's studio or performer. A combined
  scene's items move to its canonical scene.
- `listMetadataMatchCandidates` takes `kind` (`identity`, the default, or `linking`). A client that omits
  it sees only search candidates, as before.
- `reviewMetadataMatchCandidate` takes `replace` and `keep` for a studio conflict (stored as `matched` and
  `keep_separate`), and `entityId` with `matched` to resolve a tie to one of its local entities. A tie's
  `keep_separate` creates the provider's own entity; its `unmatched` links nothing. A conflict's `keep`
  and a tie's `unmatched` hold for that scene and provider identity from then on, whatever the identity
  later resolves to. A matched tie also settles another scene's pending tie that offered the same entity,
  where that scene can take it. A replace answers 409 `metadata_match_ambiguous` when several local
  studios share the provider studio's name, and 409 `metadata_match_stale` when the scene's studio
  changed since the conflict was recorded (the item then lists the current studio).
- `listCanonicalScenes` takes `review=linking` for scenes with a pending linking item.
- Behavior changes with no schema change: names and local AKAs match on one shared match key (
  NFKC, a full Unicode case fold, one quote and one dash style, collapsed spaces, no trailing
  `. , ! ? ; :`, then a standalone `&` reads `and`; apostrophes, inner dots and accents count), for
  studios, performers and tags, in the website match, and in the exact studio search, which no
  longer drops apostrophes or treats punctuation as spaces; a studio tie decided on a scene that holds
  one of the tied studios replaces it, and answers 409 `metadata_match_stale` when the scene has since
  gained a studio the tie did not offer; a studio with websites but no website match is matched by one exact name or local AKA before
  a new studio is created; performers also match on local AKAs; a stash-box studio a Stash import
  linked under `stash-box:<endpoint host>:studio` counts as linked for the provider on that endpoint
  (its studio search is then exact); and accepting a scene candidate always queues the run that
  applies its claims, not only with `autoGalleryPull`.

**API 0.3.0 addition: link provenance**. Additive.

- `CatalogEntity.linkSource` (`SceneLinkSource`: `kind` `manual` or `provider`, `providerId`,
  `providerKey`, `providerName`, `noLongerReturned`) is set on each performer, studio and tag that
  `listSceneCatalogEntities` returns to an administrator. Users and device tokens never receive it, and no
  other operation sets it. `manual` also covers links whose source is unknown: Stash and portable imports,
  and existing links whose source could not be inferred (see below).
- `MetadataMatchLocalEntity.linkSource` gives the same for a scene item's local entity that the scene
  links, such as the current studio of a `studio_conflict`.
- `MetadataMatchKind` adds `entity_merge`: the provider merged two of its entities upstream, and the item
  proposes merging its `entityId` into `matchedEntityId`, the local entity that holds the provider's
  current ID (`externalId`). It is listed with `kind=linking` on the entity being merged away.
  `reviewMetadataMatchCandidate` takes `merge` (runs the local entity merge, stored as `matched`) or
  `keep_separate` (remembered). Core never merges entities by itself.
- `PortableCatalogSnapshot.relationshipRemovals` (omitted when empty) lists manual removals, and
  relationship records may carry `sourceProviderKey` and `noLongerReturned`.
- Behavior changes with no schema change: links are never removed automatically. A link a provider no
  longer returns is kept and marked `noLongerReturned`. A link removed through `setSceneCatalogEntities`
  is remembered, and no apply, refresh, import or scene combine adds it again until it is added back
  through `setSceneCatalogEntities`. A provider's new studio replaces the scene's studio when that same
  provider set it. Any other studio still goes to Match Review as a `studio_conflict`, and its `replace`
  records the displaced studio as removed by hand. An entity apply
  whose `external_alias` names an ID another local entity of the same kind holds (under the provider's
  key or a Stash import's `stash-box:<endpoint host>` alias) no longer fails, and the ID is not put on
  a second entity. An `entity_merge` item is recorded. Only when the claims' evidence states the merge
  (`externalId` differs from `mergedIntoId`) do the provider's scene links move to the entity holding
  the surviving ID, with manual removals carried over; a pair kept separate moves nothing again. Existing links get their source inferred in the background after the upgrade; until that
  finishes they read as `manual`.

**API 0.2.2: match evidence is the run's request**. No schema change.

- `getSceneMetadataMatchEvidence` now returns the title and studio hints a stash-box run would send.
  A scene with a linked studio lists that studio as its studio hint instead of its folder name, and
  filename hints are parsed with the scene's duration instead of none.

**API 0.2.1: manual claim provenance**. No breaking schema change.

- `createCatalogEntity` and `bulkCreateCatalogEntities` now answer 400 `invalid_catalog_request`
  when a `metadataClaims` entry names the key of a metadata provider configured in the library.
  Such a claim used to resolve as that provider's. Write a manual value as a metadata override
  instead. In a bulk request, one refused claim creates nothing.
- `metadataClaims[].observedAt` is no longer required, is deprecated, and is ignored. Core stamps
  the observation time when it stores the claim. Older clients that still send it keep working.
- Portable catalog restore and Stash import do not go through these operations and keep the
  provenance they carry.

The server and generated clients use independent semantic versions. Clients declare the API
versions they support; generating a new client does not itself change the server contract.

## Generation

The TypeScript reference SDK is committed because the web frontend consumes it directly. Its
generated directory is overwritten by `npm --prefix sdk/typescript run generate`; CI fails if that
command changes committed output. Swift, Kotlin, and C# clients are generated into temporary
directories with OpenAPI Generator `v7.27.0` using committed configuration in `sdk/generators`.
CI generates each client twice and compares the trees to catch nondeterministic output.

```sh
make api-compatibility
make sdk-generated-check
```

Generated files are outputs, not editing surfaces. Change the OpenAPI document or generator
configuration and regenerate instead of patching generated models manually. The native check also
compiles Swift and Kotlin and decodes `api/fixtures/canonical-scene.json` in both runtimes; the
TypeScript E2E consumes that same fixture contract.

## Media boundary

SDKs model control-plane API calls: discovery, metadata, library management, authentication, and
playback negotiation. They do not download, buffer, or wrap full media payloads. Native players use
the server-provided playback URL, headers, and projection metadata with platform streaming APIs.
This keeps large 2D and VR media bytes out of SDK memory and lets each client use its native player.

## Native offline helpers

`sdk/native/swift` and `sdk/native/kotlin` hold handwritten helpers (offline cache, account sync
outbox, managed downloads) that the Apple and Android apps copy verbatim through their SDK drift
scripts. Both languages behave the same and are tested by the fixtures in `sdk/fixtures/{swift,kotlin}`.
`sdk/OFFLINE.md` describes the runtime; the rules below are the server-authority contract the apps
rely on.

**Effective client policy is server authority; downloads play under an offline playback grant.**
A missing or expired policy fails closed for caches, sync and transfers.

A verified progress claim permits only local resume and history for that admitted download
on the bound installation and account. While online, observe both targets in the account
journal and call `offlineResume` with the verified permit to retain the position. Only that
scalar survives server cache expiry under the claim. During playback, check the device's
personalization setting and lock before reading or saving. Use `recordOfflineProgress` once
without a session ID for resume and once with the stable playback session ID for history.
Each category requires its own observed revision and matching signed clear generation.
Stop on revocation, account change or expiry. Reconcile clears before replay through the
usual authenticated sync path under a fresh policy. Never rebase old edits onto a later clear.

- Downloads: a completed download is readable only under a valid offline playback grant:
  signature against the pinned key, `typ`, the pinned account, this installation, the exact media
  and content, not expired, not before the durable clock high-water mark, and not reported revoked.
  `open` and every `read` check it; when it expires the reader stops (its invalidation callback
  fires) and `open` throws `authorization`; the files stay for a new grant. A fresh policy for the
  library also applies when there is one; a missing or expired policy no longer blocks a granted
  download (this replaces the five-minute rule). A fresh policy that disallows downloads or originals
  deletes the files and keeps a `denied` row; one that disallows offline storage removes the job
  entirely, with its grants and catalog snapshot, and when it is the account's policy
  (`enforcePolicy`) also the pinned authorization context, so `pinContext` is needed again. Under a
  missing or expired policy a job keeps its catalog snapshot only while it holds an unexpired playback
  grant (the player needs the rendition's geometry offline); otherwise the snapshot is dropped and the
  app passes the scene to `add` again under a fresh policy. `list(authority:)` returns ids, state,
  progress and `playbackGrantExpiresAt`; it includes the snapshot while the library's policy is fresh
  and allows offline storage or the job holds an unexpired grant; a `list()` without an authority is
  no fresh policy, so it drops the snapshot of a job without a grant.
- Grants: `installationId()` is the random id grants are bound to (or the app passes its own to
  `OfflineAccountSession(installationId:)`). `attachPlaybackGrant(id, token)` verifies and keeps a
  token from `issueOfflinePlaybackGrant`. `refreshPlaybackGrants(status, issue, authority)` runs when
  online: it first durably adds the grants it is about to ask about to a validation fence (no
  fence, no request), then sends them, and any fenced grant no job holds any more, to
  `checkOfflinePlaybackGrants`, in batches of at most 1000 ids (the server's limit), each batch
  written before the next is sent. A fence entry is removed only by the write that records its
  grant's answer, by a failed request of the manager that wrote it, or when the grant expires; an
  entry another manager instance left (it exited or its write failed) keeps the grant unplayable
  and refused for attaching until an answer about it is written. `revoked` is
  terminal for the download job and follows the grant: every reader of that grant, in any job,
  stops in memory the moment the answer returns, before any lock or storage call; then a tombstone
  for the grant (kept until it expires; every document write prunes expired ones) and the deletion
  of the bytes of every job holding it (state `denied`, failure `authorization`) are written,
  retried by every later refresh, reconcile and list while the write fails. A revoked job never takes a grant again
  and refuses `renew` and `retry` (`denied`); `add` for the same media makes a new job, and the
  revoked grant stays refused for every job, also after a restart. `expired`, `unknown` and an id
  the answer leaves out drop that grant (its readers stop at once; the bytes stay). Then it asks for
  a new grant for every download that is not revoked and has none, or is past its refresh time,
  while a fresh policy allows it. A grant minted before a server-side revocation but first attached
  after it plays until the next successful status check. No lock is held across the status or
  issue call, so `open`, `list` and `attachPlaybackGrant` never wait for the network; refreshes do
  not overlap. The callbacks must not call back into the manager or session: from the callback's
  own task or thread any operation throws `reentrantOperation`, and a refresh started from any task
  or thread while a callback runs throws it too (covering hops the marker cannot see). One download
  manager owns a storage namespace and scope per process (file storage: the directory's real path,
  so symlink, `/private` and case aliases are one namespace): a second construction throws
  `alreadyOpen` until the first is retired; a Kotlin manager the app drops is collected even with a
  reader open. An open reader's timer takes no lock, ticks at least once a second, and stops the
  reader at expiry, on revocation or a dropped grant, or when the clock goes back behind the highest
  time seen; the app's callback for a timer stop runs on a shared pool of four (queued in order
  beyond that, never dropped unless the manager is retired first), so a blocking callback delays no
  other reader and threads stay bounded. Callbacks for stops made by an answer, read or sweep run
  inline; in Kotlin a manager call from them throws `reentrantOperation`. Closing the session or
  manager from inside any callback throws `reentrantOperation` too (Kotlin also for `retire`; the
  Swift session's non-throwing `retire` is exempt and only invalidates memory). `list` reports `playbackGrantExpiresAt` only for a job that can play now. A thrown
  status call changes no grant.
- `OfflineAccountSession.enforcePolicy(policy, now, libraries)` purges everything the current policy
  no longer allows. Apps call it on every policy change and when the held policy expires, passing null
  when none is known. It stops readers and deletes disallowed downloads, deletes cache entries the
  policy doesn't allow (all of them when it is missing or expired), and purges the sync journal.
  - Missing or expired policy: values read from the server are removed (canonical favorites, resume,
    history, playlists and settings, and the server value on any record, expired ones included).
    The user's own data stays sealed: unsent edits, applied writes not yet read back (so a failed read
    after the policy returns still finds the last synced value), and counted playback sessions (scene
    ID plus playback session ID).
  - Fresh policy with `offlineStorageAllowed` false: the whole journal goes, counted sessions included.

  `OfflineCache.purge`, `AccountSyncOutbox.purge` and `OfflineDownloadManager.reconcile` are the
  per-store calls.
- Sealed data is protected by admission, not encryption: it is plaintext in the app's protected
  storage (complete file protection on Apple platforms, the app-private directory on Android), and
  every read refuses it without a fresh policy. Keeping it through a lapsed policy is by design.
  The switch stays: `enforcePolicy(keepUnsentEdits:)` defaults to the session constant
  (`keepsUnsentEditsWhenPolicyLapses` in Swift, `KEEPS_UNSENT_EDITS_WHEN_POLICY_LAPSES` in Kotlin, both
  `true`); false makes a lapsed policy purge the whole journal.
- Account boundary: an outbox, and the storage key derived from its `OfflineScope`, belongs to one
  server, environment and account. On sign-out or account change apps retire it (`close()`, or
  `OfflineAccountSession.close()`) and open a new one for the new account; they never flush it through
  another account's HTTP client or token. The policy now names its account (`accountId`), and the
  session holds one `OfflineAccountPin`, bound only from an authenticated source: the `accountId`
  passed to `OfflineAccountSession` or the offline context pinned with `pinContext`. A policy never
  binds it. The session persists the binding in its own document (retrying a failed write at the
  next `pinContext` or `enforcePolicy`) and restores it (with any context an earlier session pinned)
  before returning any store; the Swift initializer is therefore `async`.
  A stored binding for another account is `accountMismatch`. A session with no `accountId` and nothing
  stored is unbound and fails closed: `admit` throws `unbound`, and the cache, outbox and downloads
  refuse every policy until `pinContext` binds it. `OfflineAccountSession.admit(policy, now)` returns a
  fresh policy for this environment and account and throws `accountMismatch` for another account's
  policy or one naming no account. `enforcePolicy` enforces only a policy `admit` returned: any other
  (stale, another environment, malformed, another account's) is no policy, so it never deletes
  downloads or the pinned context; another account's policy also throws `accountMismatch` afterwards.
  Stores constructed on their own (tests) keep the lenient behavior.

**Settings documents (`/user-settings/{document}`, account-sync `setting` targets).**

- Clients write settings as field patches (`AccountSyncSettingPatch`): only the fields a user
  changed, plus `updatedAt`, applied over the document Core holds for that account. A document
  written this way can be sparse. A new `preferences` document may hold only the changed fields
  and `updatedAt`.
- Readers treat a missing field as its default, never as an error or as "off", and keep fields
  they do not know. A writer never fills in defaults for fields it did not change, because that
  would overwrite another device's values.
- An empty or missing document means the account holds no settings of that kind yet.

**Account sync replay.**

- `flush` checks authority before claiming an operation and again immediately before each transport
  call, so a policy that expires or stops allowing offline storage while the outbox waits on storage
  sends nothing. The claimed operation goes back to the queue unsent. Authority lost while the request
  is out (the policy expires, or server storage becomes unavailable) puts the operation back as
  `pending` under the same operation ID, its attempt counted, for a later replay.
- Cancellation reaches the request. Swift: canceling the flushing task cancels the URLSession task.
  Kotlin: pass an `AccountSyncCancellation` to `flush` and cancel it when the job or worker stops
  (`coroutineContext.job.invokeOnCompletion { signal.cancel() }`), or interrupt the flushing thread
  (`runInterruptible`); either cancels the OkHttp call. The replay stops before the next operation and
  throws a cancellation error; the interrupted operation stays queued under the same operation ID.
- Account pin on the wire. `AccountSyncHttpTransport.read` and `apply` (Swift
  `AccountSyncHTTPTransport`) take an optional `expectedAccount`, absent by default. It is the account
  Core names for the signed-in user, `expectedAccount(issuer:subject:)` (the hex SHA-256 of "oidc" NUL
  issuer NUL subject; not `EffectiveClientPolicy.accountId`). Core compares it with the token's
  principal before the user-data provider runs. Apps pass it to every read (`refresh`'s transport) and
  write (`flush`'s transport), so a request queued for one account is never applied to another.
  The helper follows Core exactly: it returns null/nil for an empty issuer or a subject of only white
  space as Go's `strings.TrimSpace` counts it, and an unpaired surrogate counts as U+FFFD. Both
  helpers pass every case in `api/fixtures/account-pin-cases.json`. Foundation's JSON decoders
  reject an unpaired surrogate escape, so a Swift app that can't decode the claims sends nothing.
- Failures. A 401, 403 or 426 is `authentication`, `permission` or `upgrade`; a 429 or 5xx is
  `server`. A 409 is read from its error body, at most 64 KiB: `account_mismatch` is
  `accountMismatch`, and any other 409, or a larger body, is `invalid`. A 409 whose body never
  arrives is a network failure.
- Account refusal. An `accountMismatch` in `flush` leaves the operation `pending` (not `blocked`, its
  backoff not re-armed) and throws it (Swift `AccountSyncTransportError(.accountMismatch)`, Kotlin
  `AccountSyncTransportException("accountMismatch")`). The app ends the sign-in. From then on every
  `flush` of that outbox throws the same error before sending anything, until the app calls
  `resume(authority:now:)` once that account is signed in again, or `retry` on the refused operation.
  The refusal is the operation's `failure`, so it survives restarts. Swift: `AccountSyncFailure` gained
  the case `accountMismatch`, so an exhaustive `switch` over it needs one more arm. The Swift journal
  stores it as `"failure": "authentication"` with `"refusal": "accountMismatch"`, so an earlier build
  of the helpers still reads the journal; Kotlin stores the `failure` string, which earlier builds read
  as is.
- `flush(onAcknowledged:)` reports each applied write after it is committed (target, operation ID,
  revision, applied value). The outbox owns no list projections: an app that caches a playlist list,
  favorites shelf or continue-watching row updates or invalidates it there (`OfflineCache.remove`).
  The callback is not durable: a process that dies after the journal commit and before the callback
  never sees it. Recommended pattern: whenever the app updates a projection, store the operation IDs
  from `pending()` that the projection already reflects. On startup, before showing projections, call
  `pending()` again; for every stored ID that is no longer pending, invalidate the projections of that
  ID's target (or all of them if the stored set is missing), then store the new set.
- After an applied write the snapshot keeps the written value as `localValue` with `hasLocalIntent`
  true, `hasPendingIntent` false and `needsRefresh` true, until the target is read again. `value`
  stays the last canonical read. A read that fails during an outage therefore still finds the last
  value this device synced. History is an increment, so an applied history write leaves no local value.
- Resume and history coalesce per target: a new value replaces the target's queued, never-sent
  operation (history adds the queued `plays`). An operation sent at least once may have been
  applied, so it is kept and the new value queues behind it; a target holds at most two operations.
  At the 1000-operation cap a resume replaces its target's queued operation instead of being dropped,
  and behind an in-flight operation it always keeps exactly one successor, newer positions replacing
  it. Such successors may take the journal past 1000, by at most one per observed target (500).
  Replacing a queued resume or history operation adds no entry, so the cap never refuses it; only an
  operation that adds a net new entry can be refused.
- `enqueue(playbackSession:)` (history only) records each counted session for seven days: a later
  enqueue for the same scene and session is queued with `plays` 0, so a restarted process can't count
  one viewing twice. The record is bounded by age and count: it is kept for seven days (at exactly
  seven days the session counts again) and the journal keeps at most 1000 sessions, dropping the
  oldest first.
- An operation older than seven days becomes an `expired` record. It is detached: the operations
  behind it are sent (the next one takes its expected revision) and new edits don't queue behind it.
  `discard` removes the record without touching the item's observation, so a newer applied value
  stays. Older journals, which kept expired records chained, are migrated the same way
  when they are loaded.
- Kotlin: a flush canceled by thread interruption releases its operation with the interrupt flag
  cleared (the file storage lock is interruptible) and restores the flag afterwards.
- When releasing an operation fails, nothing is hidden. After an authority refusal (before or after
  the send) the refusal is thrown; Kotlin attaches the release failure as a suppressed exception and
  Swift logs it (`NSLog`, operation ID only). After a cancellation the release failure is thrown. An
  operation that could not be released is reclaimed when its 30 s lease ends.

**Clear generations in the native helpers** (the rules are
`api/fixtures/clear-generation-cases.json`, which both fixture suites run).

- `AccountSyncCategory` (Swift `resume`, `sceneFavorites`, …; Kotlin `RESUME`, `SCENE_FAVORITES`, …
  with `key`) lists the thirteen categories in canonical order, including `saved_searches`, `clips` and `ratings`;
  provider capabilities decide which are available. `AccountSyncCategory(target:)` / `.of(target)`
  maps a sync target (an entity favorite by its `entityKind`); `(operationId:kind:action:operation:)` /
  `.ofOperation(...)` maps a direct REST write, nil/null for reads and clears.
- `AccountSyncClearGenerations`: `parse` and `serialize` for `Velvet-Clear-Generations` (nil/null is an
  invalid header that teaches nothing), `categories` for a body map, and the pure `adopt` rule.
- One document. The journal (`outbox` collection, version 3) holds the queued operations, observations,
  counted sessions, all clear-generation state: `generations` (the generation of each category it
  holds; every live entry of a category was queued under it), `epochs`, `suspended` (the account refusal)
  and `lowerRefusals`, and its `revision` (below). Every operation reads it, decides and writes it with one compare-and-set, retried on
  a conflict: enqueue, claim, the commit of a send's answer, a read's answer, forget, adoption, a lower
  refusal and its drop, confirm-lower. No check is ever separated from the write it guards, and no change
  is ever half made, across outbox instances and processes alike (the storage's compare-and-replace is the
  only lock). An unfinished adoption or drop can't exist, so there is nothing to finish on open.
- Epochs. Each category has an epoch, 0 when absent, raised by `forgetClearGeneration`, a lower refusal and
  `adoptConfirmedLowerGeneration` in the same write as the change, never lowered or removed. Every request
  records the epochs it read (a claim, a read ticket; for the app's own requests, `clearEpochs()` read
  immediately before sending); its answer teaches a category, or stores anything of it (a read value, a
  conflict copy, a write receipt or acknowledgment), only while that category's epoch is exactly the
  recorded one. A send answered under a moved epoch goes back to the queue under its identity,
  unacknowledged, and its target's read value goes. So an answer to a request made before a forget or a
  lowering can never raise the category back or store pre-clear data, also after it was learned again.
  `adoptClearGenerations(_:refused:epochs:)` requires the epochs (there is no unfenced adoption).
- Revision and snapshot. The journal's `revision` (Swift `UInt64`, Kotlin `Long`) rises by
  exactly one in the same compare-and-set as every committed change: an adoption, a lower refusal (recorded
  or replacing one), a settlement, a forget, a confirmed lowering, a `clear()` that removes anything,
  `close()`, an enqueue, a claim, a send's or a read's answer, a fold, and observations the 8 MiB cap trims.
  A read, a write that changes nothing (an adoption teaching nothing, a confirmation that does not lower, a
  `clear()` of an empty journal, a `pending()`, an idle `flush` or a `snapshot` that only moves the clock)
  and a failed or lost compare-and-set raise nothing; a lost one raises it once, in its retry. It never goes down, also
  across `clear()` and `close()` (the retired journal goes on from the revision it replaces); a new scope
  starts at 0. `clearStateSnapshot()` returns `AccountSyncClearState(revision, generations, epochs,
  pendingRefusals)` from one read of one document: the generations held (a forgotten or unknown category is
  absent), every category's epoch, and the pending lower refusals (`AccountSyncLowerRefusal(category,
  generation, expectedHeld, epoch)`, canonical order). Every change returns the state its own write
  committed: `AccountSyncClearAdoption.state` from `adoptClearGenerations` (settlements and replacing
  refusals included), `forgetClearGenerationWithState(category)` (`AccountSyncClearForget(dropped, state)`),
  `adoptConfirmedLowerGenerationWithState(...)` (`AccountSyncLowerConfirmation(lowered, state)`; when it
  does not lower, the state it read, at the same revision) and `clearWithState()`. `flush` and `refresh` have
  a second overload that ends with a required `onClearState(state)`, after `onCleared`: it is called with
  the state a write of theirs committed whenever that write changed the clear state (an adoption, a lower
  refusal, a settlement), before `onLowerRefusal` and `onCleared`. The earlier signatures stay as they were,
  exactly, so calls written for them bind as before: Kotlin positional and trailing-lambda calls (the
  lambda is `onCleared`), Swift labeled calls and `refresh`'s trailing closure. Pass `onClearState` by name
  (Kotlin: or as the trailing lambda of the new overload).
  How apps mirror it:
  - Mirror by revision. Keep the last published revision and publish a state only when its revision is
    strictly greater; drop any other. States can reach the app out of order (two helpers, a callback and a
    snapshot racing), and the revision orders them.
  - Use the snapshot, or the state a change returned, instead of reading `clearGenerations()`,
    `clearEpochs()` and `pendingLowerRefusals()` one after the other, and instead of re-read loops that
    compare fields. Between separate reads the journal can move and come back (a forget, a relearn at the
    same value, a refusal and its settlement), and the fields read can match while the combination never
    existed; the revision differs.
  - The epochs to fence a request with still come from immediately before it is sent:
    `clearStateSnapshot().epochs` serves as well as `clearEpochs()`.
- Migration and versioning. The first operation on a version 1 journal (or with no journal) folds the
  `outbox-clear` sidecar of the helpers before (versions 1 and 2) into the journal in the same write: the
  larger of each generation and epoch (including `epochs` a round-3 journal wrote), the account refusal,
  the union of the pending lower refusals, an unfinished adoption (`adopting`: those categories are
  dropped) and an unfinished drop (`dropping`). A version 1 journal with no sidecar carries no generations:
  its entries are dropped, as the first open always did. After that write the sidecar is replaced by a
  tombstone, `{"version":3,"movedTo":"outbox"}` (best effort: a crash before it leaves the old sidecar,
  which is never read again). A version 2 journal (written by older SDKs, no `revision`)
  reads as revision 0; a read, a write that changes nothing and a clock-only move leave it version 2 (a
  write of it keeps version 2 and no `revision`), and its first committed change writes revision 1 and
  version 3. Any other journal version is `corrupt`. Version 3 is what keeps the revision from going
  back: the version 2 helpers decode a journal leniently and would rewrite it without its revision, so they
  must refuse it, and they do (they accept only version 2; Kotlin also decodes strictly). Their `close()`
  writes a fresh retired version 2 journal, which this helper reads as closed, as below.
- Downgrade fails closed, with one exception: `close()`. Earlier helpers (up to `ee8e33fb`) accept only
  journal version 1, so every entry point but
  `close()` refuses a version 2 journal as `corrupt` before writing anything (and the Kotlin ones also
  decode strictly); they refuse the tombstone sidecar too. Their `close()` (a downgraded app signing out)
  does not read the journal: it writes an empty, retired version 1 journal over it, so the scope's queued
  edits, generations, epochs and pending lower refusals are gone. That is accepted, because a closed scope
  is retired for good (apps open a new outbox, with a new `scope.account`, at the next sign-in). This
  helper folds that journal, finds it retired and throws `closed` from every entry point before writing,
  also from a new instance: nothing queued is replayed, an answer to a request made before (a read or a
  send in flight) is not stored and throws `closed`, and the bytes stay as the earlier helper wrote them.
  The next sign-in's scope starts empty (no generations, epochs 0, no refusals) and learns its generations
  from a fresh status read, as a first learn at any value. Losing the epochs and refusals lets nothing stale
  through: they only fence answers and confirmations for the closed scope, and every write to it throws
  `closed`. A probe built from the `ee8e33fb` helpers runs every public entry point in both languages
  against a version 2 journal, with the tombstone, a version 1 or 2 sidecar left by a crash before the
  tombstone, and no sidecar: all but `close()` leave the journal unchanged, and `close()` writes exactly
  the empty retired version 1 journal.
- `enqueue(…, clearGeneration:, …, admission:)`: the token is the generation the app holds for the
  target's category. In its one write, a token that is not the journal's throws `cleared`; then the optional
  synchronous admission runs (phase enqueue) immediately before the append, and a refusal throws `refused`.
  A category the journal does not hold learns the token in the same write, except a forgotten one (no
  generation and an epoch above 0), which throws `cleared` at every token.
- `flush(…, admission:, onAcknowledged:, onLowerRefusal:, onCleared:)` (`onCleared` stays the last parameter
  of this signature in both languages; the overload with `onClearState` adds it after `onCleared`): each claim (one write) skips operations the admission refuses (phase
  claim; they stay pending) and records the category's generation and epoch; the mutation is sent with
  that `clearGeneration`.
- `AccountSyncSendGate` decides, immediately before a request goes on the wire, from a fresh read of the
  journal: the operation is still claimed under its lease (a forget, an adoption or a purge drops it), its
  category still holds the claimed generation at exactly the claimed epoch (a forget and a relearn of the
  same value move the epoch), the outbox is not retired, and the admission (phase send) agrees. The gate
  re-reads the journal's storage revision each time and decodes its clear view only when it changed.
  `flush` checks it before calling the transport. A send that passed the gate before a forget, a lower
  refusal or an adoption landed may still reach Core (no client can recall bytes already on the way); its
  answer is never stored, because the write that would store it checks the epoch and the claim.
  - Swift: `AccountSyncHTTPTransport` calls `prepare()` (reads the journal) after `authorize` resolves and
    `admitsSend()` under its task lock immediately before `resume()`. The gate reaches `apply` through
    `AccountSyncSendGate.current` (`apply`'s default `gate:`).
  - Kotlin: the gate reaches `apply` on the request's `AccountSyncCancellation.sendGate` and tags the
    call. For an OkHttp client a network interceptor checks the gate of the call's original request
    before every exchange, so it runs after authorization and before an `Authenticator`'s re-send; a
    follow-up that lost the tag (an `Authenticator` that builds a new `Request` instead of
    `response.request.newBuilder()`) is refused. The transport disables redirects and
    `retryOnConnectionFailure`. A client other than OkHttp gets the check after `newCall`, immediately
    before `call.enqueue`.
  - A custom transport calls the gate (Swift `prepare()` then `admitsSend()`; Kotlin `admitsSend()`) right
    before its request.
  - A refusal before anything was sent is `withheld`: the operation goes back as pending, its attempt
    returned, no backoff, skipped for the rest of that flush, and no failure is stored. Once a request of
    the mutation passed the gate (`sent`), a later refusal (an `Authenticator`'s follow-up, a retry inside
    the transport) is an uncertain send: it is handled as `network` (attempt kept, backoff).
- A 409 `user_data_erased` is `cleared` with `AccountSyncCleared(category, generations)` (malformed
  details are `invalid`). In one write, `flush` adopts its greater values (and categories not held yet, for
  categories whose epoch is still the claim's), drops the refused write too (also when its generation is
  the one held), then calls `onCleared(changes, dropped)` and carries on. Nothing is ever lowered
  automatically: a refusal naming a generation of its own category lower than the journal's is not
  adopted. In the same write the category's epoch rises, the refusal is kept as pending
  (`AccountSyncLowerRefusal(category, generation, expectedHeld, epoch)`, `pendingLowerRefusals()`, which
  survives a restart and is retired once the journal's generation or epoch for the category changes, or
  settled by a fresh answer naming at least `expectedHeld`, as below), and
  the category's server values, read tickets and conflict copies go (a `conflict` entry goes back to
  `pending` against its old revision, so `resolve` and `discard` can't restore the old copy). Queued edits
  and applied values stay: the refusal may be late. `flush` reports it through
  `onLowerRefusal(lowerRefusals)`, and `adoptClearGenerations(_:refused:epochs:)` in
  `AccountSyncClearAdoption.lowerRefusals`. The app checks it with a fresh `GET /api/v1/user-data`, sent
  after reading `clearEpochs()`. When that status read names `expectedHeld` or more, Core does not hold the
  lower value (the refusal was late): adopting it (`adoptClearGenerations(_:epochs:)` with those epochs)
  settles the pending refusal in the same write, raising the category when it names more. Any fresh answer
  does the same (a `refresh` or a send's answer whose recorded epoch is still current); one from a request
  sent before the refusal is fenced and settles nothing. When the status read names the lower value, the
  app applies it with `adoptConfirmedLowerGeneration(category, value, expectedHeld:, expectedEpoch:)`, a
  compare-and-set on the refusal itself, which must still be pending exactly (`value`, `expectedHeld` and
  its epoch all the same), on the generation held when the refusal came and on the category's epoch, which
  must be exactly `expectedEpoch` (the epoch read when the confirming status read was sent; a lower or a
  higher one is refused): when the journal holds anything else (a fresh answer settled the refusal, a newer
  refusal replaced it, a newer clear was learned meanwhile, the category is unknown, or it was forgotten and
  learned again, even at the same value) it returns false and changes nothing, and there is nothing to do;
  otherwise it lowers, raises the epoch and drops the category as an adoption does. So a confirmation
  delayed past a later status read that settled its refusal can't lower the category and drop edits made
  since. `value` must be a valid generation lower than `expectedHeld` (`invalid` otherwise). When the
  confirming status read names a lower value that is not the pending refusal's (Core moved again), the app
  adopts that read as a refusal instead (`adoptClearGenerations(_:refused:epochs:)` with the epochs read
  before it was sent): it replaces the pending refusal, nothing is lowered, and the next fresh status read
  confirms the new one. Confirming only refusals `pendingLowerRefusals()` still lists keeps this from
  lowering on a single observation.
  Applied and conflict answers, and `refresh` answers, adopt greater values from `clearGenerations` in the
  write that stores them. `refresh` keeps a read's value only when the answer names the target's category,
  that value equals the journal's generation after adoption, the category's epoch is still the one the read
  recorded and the read still holds its ticket (an adoption of its category drops it).
- `forgetClearGeneration(category)` records a clear whose new generation the app could not learn (a 409
  without a generation map, a status read that failed). In one write it drops the category's queued edits
  in every state (a sending one's answer is ignored), its observations' server values, applied values and
  reads in flight and, for history, the counted sessions, removes the category's generation, so it is
  unknown, and raises its epoch. Until a generation is learned, `enqueue` throws `cleared` and `flush`
  claims nothing of it. The next adoption naming it is a first learn at Core's value, lower or higher than
  before, and drops nothing. An answer to a request made before the forget never teaches the category, also
  after it was learned again; one made after it does. Other categories are untouched. It returns the dropped
  entries.
- `adoptClearGenerations(_:refused:epochs:)` adopts what the app learned elsewhere (`GET /api/v1/user-data` at
  sign-in, any `Velvet-Clear-Generations` header, a direct write's 409 with `refused:` its category), with
  the required `epochs:` read just before that request was sent, and returns
  `AccountSyncClearAdoption(changes, dropped, lowerRefusals)`; it needs no authority, and neither do
  `forgetClearGeneration` and `adoptConfirmedLowerGeneration`. `clearGenerations()` returns what the journal
  holds (a forgotten category is absent), `clearEpochs()` every category's epoch. The pure
  `AccountSyncClearGenerations.adopt` returns `lowerRefusals` as a third result (Swift: a 3-tuple
  `(generations, changed, lowerRefusals)`, so `let (a, b) = adopt(...)` no longer compiles; Kotlin:
  `Adopted.lowerRefusals`, `component3`).
- Swift: `AccountSyncFailure` gained `withheld` and `cleared`, and `AccountSyncError` gained `cleared` and
  `refused`; exhaustive `switch`es need the new arms. None of them is ever stored in the journal.

**Conflict and recovery semantics** (what the apps' sync UI offers):

- *Use server version* (`resolve(keepLocal: false)`): drops only the conflicting edit and adopts the
  server value. Later edits for the same item are newer intent: they rebase on the server revision
  and still apply.
- *Keep mine* (`resolve(keepLocal: true)`): sends the edit again as a new operation against the
  server revision.
- *Discard* (`discard`): drops only that operation. Later edits stay queued and the next one takes its
  place. Discarding a conflict is the same as *use server version*. An app that wants to drop every
  queued edit for an item discards each one.
- *Retry* (`retry`): sends a blocked or backed-off operation now.
