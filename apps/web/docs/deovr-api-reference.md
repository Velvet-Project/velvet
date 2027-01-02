# DeoVR adapter reference

What the Web gateway's DeoVR adapter (`/deovr`) serves, and which DeoVR JSON fields it sends.
Written from the code in `src/modules/webxr/server/deovr-*.js` and `immersive-playback.js`
(2026-11-13).

Route naming: `/deovr` is the DeoVR JSON adapter, used by the DeoVR app. It is off unless Web has
`VR_ENABLED=true` and `VELVET_SERVER_CATALOG_TOKEN`.
See [`vr-route-surfaces.md`](./vr-route-surfaces.md).

## Where the field names come from

DeoVR's JSON format is checked against two sources. Nothing that neither of them shows is sent.

1. **DeoVR's published documentation**, <https://deovr.com/app/doc> ("DeoVR Classic App
   documentation", read 2026-11-13). It documents `title`, `id`, `encodings` (`name`,
   `videoSources` with `resolution` and `url`), `encodings_spatial`, `path`, `videoLength`,
   `is3d`, `screenType` (`flat`, `dome`, `sphere`, `fisheye`, `mkx200`, `rf52`), `stereoMode`
   (`sbs`, `tb`, `cuv`, `off`), `skipIntro`, `videoThumbnail` (a low-resolution, low-fps seek
   video), `videoPreview`, `thumbnailUrl`, `timeStamps` (`ts`, `name`), `corrections`, the
   multi-list `scenes` (`name`, `list`) and `authorized` (`"1"`, `"0"`, `"-1"`), the short list
   entry (`thumbnailUrl`, `title`, `videoLength`, `video_url`), the POST login (`login`,
   `password`), the Quest/Pico file formats and codecs, and the filename flags (`_mkx220` is not
   one; `_vrca220` and `_fisheye190` are). It documents no paging, no search URL, no subtitle
   field and no passthrough field (passthrough is set in the app, or by a `#passthrough settings#`
   tag in the description).
2. **The JSON XBVR serves DeoVR**, `xbapps/xbvr` `pkg/api/deovr.go` (read 2026-11-13). DeoVR's
   app reads it, so it shows the fields the documentation leaves out: `description`, `date`
   (Unix seconds), `paysite` (`id`, `name`, `is3rdParty`), `isFavorite`, `isScripted`,
   `actors` (`id`, `name`), `categories` (`tag`: `id`, `name`), `fleshlight` (`title`, `url`, the
   funscripts), `fullVideoReady`, `fullAccess`, `videoSources` `height` and `width`, and the
   lens names `mkx220` and `vrca220` as `screenType`. The `deovr-json-schema` package
   (`hzrd149/deovr-json-schema`) agrees on `date` and on `skipIntro` being the intro length in
   seconds.

## Authentication

- DeoVR's login form POSTs `login` and `password`; Velvet takes a device credential
  (`username` and code) created under Account, Media players.
- A `?token=username:code` deep link, or an `X-DeoVR-Token` header, also works. Only navigation
  links (`video_url`) repeat a query token.
- Every JSON answer carries `authorized`: `"1"` signed in, `"0"` no credential, `"-1"` rejected.
  Failed credentials are rate limited (429 with `Retry-After`).
- Media URLs never carry the credential. Each carries a short-lived grant bound to the user and
  the scene or resource, with the credential sealed inside. Every scene media URL has a grant of
  its own (grant format 2) that seals what it opens: the original of one rendition; one HLS rung
  (rendition, height, width cap, bitrate cap, projection, mode and headset); or one script
  (rendition, axis, projection and mode). Editing the URL (another rendition or axis, an HLS
  grant on the original route, another headset, mode or height, a `maxBitrate` query) opens
  nothing (404) or changes nothing; the routes use the sealed values, not the URL's.
  A playback session's handle (`playSessionId`) is bound to the grant whose request created it:
  its scene and sealed delivery. A playlist or segment request presenting another session's
  handle (a larger rung's, another scene's) is refused (404) and starts no session.
  A format 1 grant (an older video JSON) opens nothing (404): DeoVR fetches a
  scene's video JSON again when the scene is opened, and the library JSON when the library is,
  so every grant it holds is reissued as format 2 on its next use; deep links carry the
  navigation token, not a grant. The older `stream` route, with its query-sized plans, is gone.
  A signed-in browser session's grants seal its session id, and every media request checks the
  session store for it: signing out (or the session expiring) revokes them at once. Its media go
  to Core with that session's own access token, renewed once when it has expired. With
  authentication on, a grant bound to neither a player credential nor a session (one issued while
  authentication was off, or a browser grant from before sessions were sealed) opens nothing;
  such grants work only while authentication is off.
  Artwork, preview and seek video responses are `Cache-Control: private, max-age=300`, so a copy
  the headset or browser already cached stays usable for up to 5 minutes after signing out or a
  revoked credential; nothing new is served.
- Every DeoVR response (the JSON and the media) sends `Referrer-Policy: no-referrer`, so a
  Referer header never carries a grant or a query credential elsewhere. Logs never show a grant:
  the gateway logger redacts every bearer path segment listed in
  `src/server/bearer-path-segments.js` (`/deovr/m/<grant>/`, Core's
  `/api/v1/playback-grants/<grant>/`, `/api/v1/external-playback/<grantId>` and
  `/api/v1/timed-action-links/<token>/`), and query
  credentials (`token`, `playSessionId`, `grant`); the Hub writes no request query to the console. Scene media
  (the original, HLS, scripts) lasts the scene's duration plus 30 minutes, at most 6 hours; artwork and preview
  grants last 6 hours. Every media request checks the credential with Velvet Server again and
  plays as its owner, so revoking the credential stops the media at once.
- The grant key comes from `VELVET_DEVICE_TOKEN_SECRET`. In production (`NODE_ENV=production`)
  the adapter is not mounted without it, and the gateway logs
  `DeoVR adapter disabled: set VELVET_DEVICE_TOKEN_SECRET ...`. Elsewhere a random key is used,
  with a warning, and media URLs stop working when the gateway restarts.

## Routes

Navigation (JSON; GET, or POST with the login form). Every one also takes `?video=vr|flat`, which
narrows its lists to that video type and is kept on the links it sends.

| Route                                                                                      | Answer                                                                                                                                                                                                                                                                                                  |
| ------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `/deovr`                                                                                   | The library (below)                                                                                                                                                                                                                                                                                     |
| `/deovr/video/:sceneId`                                                                    | One scene's full video JSON; 404 for a scene DeoVR cannot show (a cubemap)                                                                                                                                                                                                                              |
| `/deovr/number/:numericId`                                                                 | The same, by DeoVR's numeric `id` (Core resolves the number to the scene)                                                                                                                                                                                                                               |
| `/deovr/browse/:list/:page`                                                                | Page `:page` (1 to 500, 100 scenes each; later pages are empty) of `recent`, `latest` or `flat`; of the owner's `favorites` or `continue` (by their cursors, up to page 50; later pages are empty, never a repeat); or `history` and `mostplayed` (one page: Core keeps the newest 100 history entries) |
| `/deovr/studio/:id/:page`, `/deovr/performer/:id/:page`, `/deovr/tag/:id/:page` (`?name=`) | A page of every scene of that studio, performer or tag, newest first                                                                                                                                                                                                                                    |
| `/deovr/playlist/:id/:page` (`?name=`)                                                     | A page of one of the owner's playlists, in order                                                                                                                                                                                                                                                        |
| `/deovr/Icon`                                                                              | The adapter's icon (public)                                                                                                                                                                                                                                                                             |

The page number may be left out for page 1.

Media (grant-signed; GET and HEAD):

| Route                                                                                     | Answer                                                                                                              |
| ----------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| `/deovr/m/:grant/original/:sceneId/:renditionId/video.{mp4,mkv,webm}`                     | The original file, with byte ranges (Core `GET /api/v1/scenes/{sceneId}/renditions/{renditionId}/media`)            |
| `/deovr/m/:grant/hls/:sceneId/:renditionId/:height/:projection/:mode/:device/master.m3u8` | Core's HLS for the rung the grant seals, capped at its height and width, with the scene's projection passed through |
| `/deovr/m/:grant/Playback/:session/resources/:resource`                                   | HLS playlists and segments                                                                                          |
| `/deovr/m/:grant/funscript/:sceneId?renditionId=&axis=`                                   | One funscript                                                                                                       |
| `/deovr/m/:grant/resource/:file`                                                          | Artwork, the preview video or the seek video, with byte ranges                                                      |
| `/deovr/funscript/:sceneId?axis=`                                                         | In-app funscript for a signed-in browser session                                                                    |

## The library

`GET /deovr` answers `{ "authorized": "1", "scenes": [ { "name", "list" }, ... ] }`. DeoVR shows
each group as a tab. A group with nothing in it is left out, except Recently Added.

DeoVR documents one kind of list entry: a video, whose `video_url` returns that video's JSON. It
documents no paging, no "next" link and no entry that opens another list (deovr.com/app/doc,
"Multiple videos selection deeplink"). So every entry here is a video, and the library is flat:

| Group             | Source                                                                                 | Size      |
| ----------------- | -------------------------------------------------------------------------------------- | --------- |
| Recently Added    | VR scenes, newest first (`video=vr&sort=created_at`)                                   | 100       |
| Latest Releases   | VR scenes, newest release date first (`video=vr&sort=release_date`)                    | 100       |
| 2D                | Flat scenes, newest first (`video=flat`)                                               | 100       |
| Favorites         | The owner's favorites (`/libraries/{id}/favorites`, player credential)                 | 100       |
| Continue Watching | The owner's unfinished scenes, while personalization is on                             | 100       |
| Recently Watched  | The owner's newest 100 history entries (`/history`), while personalization is on       | up to 100 |
| Most Played       | The same history by play count                                                         | up to 100 |
| Studio: _name_    | The 8 studios with the most scenes (`entity-directory?sort=sceneCount`), newest scenes | 40 each   |
| Performer: _name_ | The 8 performers with the most scenes                                                  | 40 each   |
| Category: _name_  | The first 8 featured categories (`featuredCategory=`), else the 8 most-used tags  | 40 each   |
| Playlist: _name_  | The owner's first 10 playlists, in order                                               | 40 each   |

- **VR first.** DeoVR is a VR player, so its main lists hold VR scenes (Core's `video=vr` filter,
  from the scene's presentations); flat scenes have the 2D group. With `?video=vr|flat` every
  list, directory and group is narrowed to that type instead, and there is no 2D group.
- **Short entries.** Each scene is DeoVR's short list entry, the four documented fields:
  `title`, `videoLength` (seconds), `thumbnailUrl` (the scene cover, or the icon) and `video_url`
  (the full video JSON, fetched when the scene is opened).
- **Only what DeoVR can show.** Core's browse pages carry each scene's presentation frame
  formats (`presentationFormats`: projection, stereo layout, eye order, lens profile), and a
  scene whose every presentation DeoVR cannot show (a cubemap, or a right-eye-first fisheye) is
  left out of every list, so no list offers a scene whose video JSON answers 404. Owner lists
  (favorites, continue) embed summaries without formats, so their scenes are read again through
  the batched browse read (`ids=`, up to 50 a read) and filtered the same way. That read (also
  used by history and playlists) is tried twice; when it still fails the list holds nothing rather
  than unclassified scenes, and the page still answers. A server without
  `presentationFormats` is judged by `projections` (cubemaps only).
- **The whole library.** Every list beyond its first page, and every studio, performer, tag and
  playlist, is a selection of its own at the numbered URLs above. DeoVR documents two ways to
  open a selection by URL: a `deovr://https://<host>/deovr/browse/recent/2` deep link from a web
  page, or the URL typed into DeoVR's browser. A page reads one Core list once the page before it
  was read (the gateway remembers each page's Core cursor); a deep page read cold walks the
  pages before it.
- **No search.** DeoVR's JSON has no search URL for a site library, so there is none.
- **Core reads.** A fixed number per library load, never one per scene: three scene lists, two
  directories, the featured categories, one list per studio, performer and category group (24 at
  most, 8 at a time), and for a player credential the preferences, favorites, continue, history
  and playlists reads, one read per playlist group, and the scenes of history and playlists by
  ID. Only the newest 100 history entries are used, and Core answers at most 50 IDs per read, so
  the history is at most two ID reads and each playlist group (40) one: up to 12 ID reads.
- **Personal groups.** Favorites, Continue Watching, Recently Watched, Most Played and the
  playlists come from the user-data plugin through Core, read with the player credential, so only
  a device credential sees them. The history-based groups (Continue Watching, Recently Watched,
  Most Played) appear only while the owner's personalization is on (the `preferences` setting
  `recommendationMode` is not `off`). A Core without user data shows none of them.

## The video JSON

`GET /deovr/video/:sceneId` reads three things from Core in parallel: the scene
(`GET /scenes/{id}`), its list summary (`GET /libraries/{id}/scenes?ids={id}`: description,
release date, performers, studios, tags) and its markers. It plays the first available VR
presentation, else the first available one, and its largest available rendition. Presentations
DeoVR cannot be given are never offered, and a scene with nothing else answers 404: a cubemap
(DeoVR has no cubemap mesh and Core cannot convert one), and a right-eye-first fisheye (Core
cannot make the one-eye picture below from a fisheye lens).

| Field                              | Value                                                                                                        | Source of the name |
| ---------------------------------- | ------------------------------------------------------------------------------------------------------------ | ------------------ |
| `id`                               | Core's stable scene number (`numericId` on a scene read): assigned on first read, never reused, never shared | docs               |
| `title`                            | Scene title                                                                                                  | docs               |
| `description`                      | Scene description, when there is one                                                                         | XBVR               |
| `date`                             | Release date, Unix seconds, when known                                                                       | XBVR, schema       |
| `videoLength`                      | Rendition duration, seconds                                                                                  | docs               |
| `thumbnailUrl`                     | Scene cover, or the adapter icon                                                                             | docs               |
| `videoPreview`                     | The generated preview video, when ready                                                                      | docs               |
| `videoThumbnail`                   | The generated seek video (below), only when ready. The sprite image is never sent here                       | docs               |
| `screenType`, `stereoMode`, `is3d` | From the presentation (below)                                                                                | docs, XBVR         |
| `encodings`                        | The original file, then the HLS ladder (below)                                                               | docs               |
| `timeStamps`                       | Markers by start time: `{ ts, name }`                                                                        | docs               |
| `skipIntro`                        | Seconds to skip: the end of a marker titled "Intro", or the start of the next marker                         | docs, schema       |
| `paysite`                          | The scene's studio: `{ id, name, is3rdParty: true }`                                                         | XBVR               |
| `actors`                           | Performers: `{ id, name }`                                                                                   | XBVR               |
| `categories`                       | Tags: `{ tag: { id, name } }`                                                                                | XBVR               |
| `isFavorite`                       | Whether the owner favorited it (every page of the owner's favorites is checked)                              | XBVR               |
| `isScripted`, `fleshlight`         | Every playable funscript (below): `{ title, url }`                                                           | XBVR               |
| `fullVideoReady`, `fullAccess`     | Always `true` (the whole video, not a trailer)                                                               | XBVR               |

`actors`, `categories` and `paysite` ids are derived from the entity UUID (first 4 bytes of its
SHA-256, 31 bits), since DeoVR keeps no state by them; two entities can share one.

Not sent: `rating` (Core keeps no scene rating), subtitles (DeoVR's JSON has no subtitle field;
DeoVR loads `.srt` files by name), the `#passthrough settings#` description block and `_ALPHA`
sources (Core keeps no passthrough or alpha metadata yet), `encodings_spatial` (Core's
inspection does not report Opus ambisonic tracks), `corrections`, and the fields earlier
versions sent that DeoVR does not read (`siteUrl`, `releaseDate`, `scripts`, `eyeOrder`,
`lensProfile`, `horizontalFov`, `verticalFov`).

### Projection

From Core's presentation. Projection and stereo layout map independently.

| Core `projection`              | `screenType`                                                                                                    |
| ------------------------------ | --------------------------------------------------------------------------------------------------------------- |
| `rectilinear`                  | `flat`                                                                                                          |
| `equirectangular_180`          | `dome`                                                                                                          |
| `equirectangular_360`          | `sphere`                                                                                                        |
| `fisheye_*`                    | `fisheye`, or the lens name for MKX200, MKX220, RF52 and VRCA220 lenses (`mkx200`, `mkx220`, `rf52`, `vrca220`) |
| `equirectangular` (older rows) | `sphere` from 300° horizontal FOV, else `dome`                                                                  |
| `cubemap_360`                  | not offered (see above)                                                                                         |

`stereoMode` is `sbs` for `side_by_side`, `tb` for `top_bottom` and `off` for mono, flat films
included: a flat 3D film is `screenType: flat` with `sbs` or `tb`. `is3d` is true for stereo.

What Core delivers always matches the JSON. Each HLS rung and script session names one of three
modes:

| Mode        | For                              | Core is asked for                                                   | JSON                                 |
| ----------- | -------------------------------- | ------------------------------------------------------------------- | ------------------------------------ |
| `immersive` | VR, and packed-stereo flat films | the whole frame, immersive, as a spatial VR player (never cropped)  | as mapped above                      |
| `flat`      | a flat mono film                 | the film natively                                                   | `flat`, `off`                        |
| `mono`      | right-eye-first stereo           | a derived 2D picture of one eye (`derived_2d`, `flatEyeMode: left`) | `flat`, `stereoMode: off`, no `is3d` |

DeoVR has no eye-order field, so a right-eye-first scene plays one eye, never swapped. It has no direct original, since
the packed original would show both eyes side by side. Core's 2D picture crops the eye asked
for from the presentation's stored eye regions, so `flatEyeMode: left` shows the viewer's left
eye whichever half it is stored in (the right half of a right-eye-first side-by-side frame), the
same eye as the seek video. Its ladder is fitted to the eye Core crops (the presentation's stored
`rendering.leftEyeRegion`, which need not be an exact half), and each source advertises exactly
the picture Core produces: Core's eye crop and its FFmpeg scale (aspect kept, sides divisible by
2, sizes rounded as FFmpeg rounds them), computed by a port of Core's arithmetic
(`derived-2d-size.js`) that is tested against Core's own table, which Core checks with real FFmpeg.
A right-eye-first 4096 × 8192 top-bottom frame at 60 fps plays as a 2960 × 2960 eye; a 7680 × 4320
side-by-side frame at 30 fps is boxed at 2886 × 3248 and plays as 2886 × 3246. Core expects that
exact size and its delivery checks it.

### Video sources

DeoVR shows the sources by resolution and the viewer picks one. `resolution` is the height;
`height` and `width` are sent too. What is offered depends on the headset, read from
DeoVR's User-Agent (`deovr-devices.js`). DeoVR documents codecs per platform (Quest/Pico: H.264,
HEVC, VP9, and AV1 on Quest 3/3S only; Windows: H.264 and HEVC, no AV1 yet) but no resolution
limits and no User-Agent format; the limits below are the decoders' published ceilings.

| Profile    | Matched by                          | Codecs                | Largest frame |
| ---------- | ----------------------------------- | --------------------- | ------------- |
| `quest3`   | Quest 3, Quest 3S (eureka, panther) | H.264, HEVC, VP9, AV1 | 8192 × 8192   |
| `quest2`   | Quest 2 (hollywood)                 | H.264, HEVC, VP9      | 8192 × 4096   |
| `questpro` | Quest Pro (seacliff)                | H.264, HEVC, VP9      | 8192 × 4096   |
| `pico4`    | Pico 4                              | H.264, HEVC, VP9      | 8192 × 4096   |
| `visionos` | Vision Pro, visionOS                | H.264, HEVC           | 8192 × 8192   |
| `windows`  | Windows NT                          | H.264, HEVC           | 8192 × 8192   |
| `unknown`  | anything else                       | H.264, HEVC           | 5760 × 5760   |

H.264 is held to level 5.2 on every headset: a long side of at most 4096 (landscape or portrait),
at most 36,864 macroblocks a frame (16 × 16 blocks, so a square stops at 3072 × 3072; 4096 × 4096
is 65,536, level 6), and at most 2,073,600 macroblocks a second. No headset decodes H.264 past
that. Core keeps the source's frame rate, so the gateway keeps it too and shrinks the picture
instead (smooth VR matters more than size): 4096 × 2160 at 60 fps is exactly at the limit, a
square at 60 fps stops at 2960 × 2960, at 90 fps at 2416 × 2416, at 120 fps at 2096 × 2096, and
8192 × 4096 at 90 fps converts to 3426 × 1712. The frame rate is never below the rate frames really
arrive at, since Core keeps the file's own rate:

- Core records two rates for a rendition: `frameRate` (the average, FFprobe `avg_frame_rate`) and
  `nominalFrameRate` (FFprobe `r_frame_rate`). A variable frame rate file's average is below the
  rate its frames reach, so the higher of the two is used.
- A rendition inspected before the nominal rate was recorded has only its average, which is
  used only when it is a standard constant rate (23.976 to 120 fps); a variable file's average
  (45.25) is not.
- A rate that is not a video frame rate (a timebase such as `90000/1`, anything past 240 fps) is
  unknown. An unknown rate is taken as 120 fps for VR and one-eye pictures and 60 fps for flat
  films. That costs picture size only for sources without a usable rate.
- The direct H.264 original has no Core frame rate cap behind it, so a rendition without a recorded
  nominal rate (inspected before it was recorded) is checked at the unknown rate (120 fps VR, 60
  flat) whatever its average says: a variable file can average 30 fps and run at 90. A recorded
  nominal rate is used as the ladder uses it.
- An H.264 source's rungs are fitted at that same rate, since Core copies an H.264 source into a
  rung unchanged when the box holds it, which for its level is the same as offering the original.
  So an older H.264 source that may be past level 5.2 gets a smaller box, and Core scales and
  re-encodes it rather than copying a level 6 stream. Other sources (HEVC, AV1, VP9, always
  encoded to H.264) and one-eye pictures keep the ladder rule above.
- **On open.** When Core serves a scene, each H.264 rendition without a recorded nominal rate gets
  a one-file probe of that rate (a header read): deduplicated per file, at most 30 per account and
  300 overall in 10 minutes, on a small lane that waits for resource admission but not for the
  background pause, and never holding up the read. The first open is fitted at the conservative
  rate; once the probe has stored the rate, the next video JSON is fitted at it, so a constant-rate
  file copies again at its full size. The account is the DeoVR viewer's owner: the gateway reads
  the scene with `Velvet-Acting-Account` (the owner's `accountId`, sent unchanged), and Core believes that
  header only from the gateway's own service tokens (the bootstrap device token it reads the
  catalog with, and the protocol service token). From anyone else it is ignored and the caller's
  own account is used, so a viewer cannot spend another's share. The 300 overall holds either way.
- **One probe per file.** The on-open lane and the backfill share one in-process claim per file:
  while either probes a file, the other skips it.
- **Backfill.** A low-priority pass probes the rest of the older inspections for the nominal rate
  only, immersive renditions first. Before every file it waits while anyone is streaming, while
  background processing is paused, and for resource admission, then holds a Backfill permit for
  that one file and asks admission once more. Its pages read a partial index of the inspections
  still without a nominal rate (its own migration; without it the pages still read, more slowly).
- **Stalled mounts.** Finding a file on its mount runs on four lookup slots that a lookup frees
  only when it returns, at most two per mount. Which mount a lookup counts against is worked out in
  one step. The locator as written (never cleaned first) is placed by the mount table alone (read
  afresh on every lookup without touching any mount: `/proc/self/mountinfo` on Linux, split on
  ASCII spaces only; `getfsstat` without waiting on macOS): the longest listed mount point other than
  `/` that holds it, or the locator itself. Then where the locator leads is worked out on a slot of
  that as-written mount, under the caller's own deadline and at most 2 seconds: a walk that reads
  the components on the root file system and, inside a listed mount, only links a healthy lookup
  found there (never on a stalled mount), resolving `..` and link text as the kernel does, in the
  locator itself as in link targets. If that does not finish, the lookup counts against the
  as-written mount, never a guessed healthy one; if a component fails the way a network mount fails,
  that mount also cools down, as it does when learning the links after a healthy lookup fails that
  way. Only where learned links are is kept (at most 4,096 sources, least
  recently used first out, dropped for the sources a library or source deletion actually removed,
  or when a locator changes), never where they lead. A locator that is not an absolute local path is
  its own mount and is never resolved against the server's working directory; new filesystem
  locators must be absolute paths or URLs. A filesystem source whose locator is not an absolute
  local path (relative, saved earlier, or a URL) is never guessed at: startup disables it, with the
  reason `unresolved_locator`, and a warning names it, so every reader treats it as any disabled
  source (nothing scanned, inspected, played, hashed, probed or generated; its work waits, and a
  generated asset claimed meanwhile is recorded as `source_disabled`, without spending an attempt,
  and queued at once when its source is enabled again, however it was disabled; one with no
  readable copy at all waits as `no_readable_copy`; a sweep at startup and every five minutes,
  repeated until drained, queues any waiting asset readable again, so resuming is eventually
  consistent).
  It can be enabled again only with an absolute locator, which queues again at once the inspections
  and generated assets of every kind that failed for it, archive members included. With
  `VELVET_LEGACY_SOURCE_BASE` set to the directory relative ones were relative to, each one Velvet
  disabled (never one an administrator disabled) is made absolute once at startup, every component
  kept as written, enabled again and its work queued, in one transaction, with a warning (one whose
  absolute form is another source's is left disabled, with a warning). Every reader of a
  source locator goes through one resolver (`internal/sourceroot`), file moves included, and a
  test fails if production code hands a locator to a filesystem call directly. An
  update that keeps a source's locator is accepted as it is. The inspector opens absolute local paths
  only, so a URL locator such as `smb://` is not inspected. A locator that leads under no listed
  mount but `/`, or with no mount table, is its own mount. A mount is stalled while any lookup on it
  has outlived its caller and is still blocked, and for three minutes after a stuck lookup returns
  with an error or any operation on it fails the way a network mount fails (timed out, I/O error,
  stale handle; on Windows also `ERROR_SEM_TIMEOUT`, `ERROR_NETNAME_DELETED`, `ERROR_UNEXP_NET_ERR`
  and `ERROR_BAD_NETPATH`). A lookup that finishes as its caller gives up counts as finished. A
  healthy mount busier than its share waits for a slot; only a pool held entirely by stuck lookups
  fails at once.
- **Stalled is not failed.** An inspection whose mount is not answering, or whose path lookup fails
  the way a network mount fails, goes back to pending without using an attempt, and the worker
  claims other files meanwhile. Consecutive deferrals back off: 3 minutes, doubling up to 6 hours
  (`retry_after`), counted in `deferral_count` (its own migration) and reset when the file is
  inspected. When a file has several locations and none is inspected, any deferral wins over every
  failure, a stalled mount first, FFprobe missing included. FFprobe reaching its deadline after the
  path resolved is checked against the mount: a 64 KiB read from the end of the file, on the
  mount's slot, within 5 seconds. A mount that does not answer, or whose read fails the way a
  network mount fails, defers the file and is stalled; one that answers makes the timeout the
  file's. After 10 deferrals in a row the timeout is the file's anyway and spends an attempt. A
  graceful shutdown records the inspection in hand as deferred, and a restart gives back the
  attempt of any inspection a stopped server left running, up to 10 times in a row (counted with
  the deferrals); past that, one whose attempts are spent fails as `interrupted`, a pending row
  with its attempts spent fails at startup as `attempts_exhausted`, and no row past its attempts is
  ever claimed. An operator retry requeues such an inspection with its attempts reset. FFprobe missing defers without counting: one file is claimed per
  round, whatever the number of workers, the rounds backing off 3 minutes doubling to 6 hours (a
  round whose claim finds nothing is given back); when FFprobe is found again, by the running
  server or by a restart, the held inspections are released at once. FFprobe is looked up on every
  health check: while it is missing, `media_runtime` is `unavailable` and optional, and the
  server's status stays `ready`, since it still serves its catalog and playback (readiness at
  `/readyz` does not include it). FFprobe blocked in uninterruptible kernel I/O cannot be killed,
  and the mount check runs only once it exits; the slot limits are what contain it.
- **Deferred probes cost nothing.** A nominal rate probe on such a mount records nothing in either
  lane and does not back the backfill off. On open it gives back the account's and the server's
  share, and so does an open that finds the backfill probing the file; either way the next open
  asks again at once, as it does when the file's work could not be read. A file the backfill finds
  held by the on-open lane is read again every 2 seconds in the same walk, and probed then unless
  that probe recorded a rate; after 30 polls it is skipped for this walk and found by the next.
  Either lane reads the file again once it holds the file's claim, and does not probe one whose
  rate the other lane recorded meanwhile.

Each rung advertises the picture Core converts to in its box, computed as Core computes it (one
scale for both sides, each floored and made even), which is not always the box: 5760 × 2880 in a
2960 × 1480 box is 2958 × 1478.

Each rung's grant seals the frame rate its box was fitted for,
and the HLS route checks the box against it. This holds for the original (a 2160 × 7680,
4096 × 4096, or 4096 × 2304 at 60 fps H.264 file is never offered direct) and for every HLS rung.
Core converts only to H.264, so:

- Every ladder has an H.264 rung: the largest picture of the source within level 5.2 and the
  headset's frame (aspect kept, even sides) at the rung bitrate. Core copies the source on it when
  the headset decodes it as it is, and converts it when it must (a smaller picture or bitrate, a
  one-eye picture, HDR, a codec the headset lacks, or the account's policy). So a ladder always
  has a rung that plays.
- A source the headset decodes that is past level 5.2 also gets a copy rung first, at its own
  size, within the rung bitrate and SDR. A rung whose box allows a frame past level 5.2 is never
  offered H.264 at all: Core copies it or refuses it (the viewer picks the H.264 rung), and never
  converts it to H.264 too large to decode, whatever the policy forces.
- The rung bitrate is 80 Mbps, or a headset's or the video JSON request's lower `maxBitrate`; it
  is sealed in each rung's grant. A `maxBitrate` on a rung's URL may lower it further, never raise
  it. Every bitrate is a whole number of bits a second up to 200 Mbps, so a sealed rung always
  plays: a fraction is rounded down, a limit below 1 Mbps is kept as asked down to 1000 bit/s (libx264
  takes its bitrate in whole kbit/s, so less does not encode), a smaller positive value is raised to
  1000 bit/s, never unlimited, and anything that is not a positive number is ignored (the 80 Mbps
  default).

A 5760-wide H.264 source on a Quest 3, an 8192-wide AV1 source on a Quest 2, or an 8192-wide HEVC
source above 80 Mbps, plays as H.264 at 4096 × 2048; a 2160 × 7680 portrait source as 1152 × 4096;
a 4320 × 4320 to 8192 × 8192 square as 3072 × 3072 at 30 fps or 2960 × 2960 at 60 fps. A
1920 × 1080 HEVC source has one rung, which Core copies or converts.

1. **The original file**, when the headset decodes it: an MP4, MKV or WebM in one of its codecs,
   within its largest frame. The encoding is named by codec (`h264`, `h265`, `vp9`, `av1`). No
   transcode, so 8K VR plays at full quality on a Quest 3.
2. **An HLS ladder from Core**, encoding `hls`, at most three rungs: the copy rung (above, when
   there is one), the H.264 rung, then the standard steps below it (2880, 2160, 1440, 1080 for
   VR; 720, 480 for flat). Each URL ends in `.m3u8` and asks Core for a plan capped at that height with the
   headset's codecs (DeoVR sends `viewport=`, not `screenWidth`, so the rung names its height),
   the scene's projection, and the mode above, so Core passes fisheye and equirectangular
   projections and packed stereo through whole. The source rung copies the streams when the
   headset decodes them.

**Direct originals are streaming, not downloads** (2026-11-13). Core serves the
original inline as a catalog read when the effective client policy allows original media and the
stream and original rendition classes, and the rendition fits its playback width, height and
bitrate limits (`original_media_denied_by_policy` otherwise). Playback policy and the grants
apply; download quotas do not. The consequence: any account allowed to play originals can save
the original's bytes, even with downloads off. To stop that, turn off original media (or the
original rendition class) in the client policy; DeoVR then plays Core's HLS.

### Scripts

Core binds one script per axis to each rendition and keeps no script label. The video JSON sends
every playable (bound and enabled) script of the played presentation: the played rendition's
first, then other renditions' scripts that are different files. A script is named by its axis and,
from the second script of an axis on, an index: `<scene>.funscript` (stroke),
`<scene>.twist.funscript`, `<scene>.2.funscript`. Unbound alternates (Core's timed-action
candidates, which an administrator reviews) are not playable and are not sent.

Core has no script-only session, so a script is served from a playback session of its own. That
session is planned small and fixed (at most 1280 × 1280, 8 Mbps, the video's projection and
mode), never from the query, so fetching a script never starts a large conversion. A source
within that copies; anything larger is converted small.

### Seek video

The seek video is a generated asset (`seek_video`): the whole rendition at 2 frames a second, a
keyframe every second, silent H.264, one eye of a stereo source in a 480 px box (flat sources
320 px). Core decodes only the source's keyframes and holds the last one to the end, so the video
covers the source's whole timeline (validation requires 98%).

- **Regenerating.** An administrator's Regenerate queues a seek video in its background lane
  behind admission, like the walk: it waits while background processing is paused.
- **Where it runs.** On the sensed GPU first, whatever its vendor: VAAPI decodes and
  scales on the GPU; NVIDIA (CUDA), Intel QSV and VideoToolbox decode on the GPU and crop and
  scale in software (with per-vendor GPU graphs). Software decodes when no GPU is
  sensed, its seek video key is quarantined, or the stall breaker is open, in its own background lane (`VELVET_SEEK_VIDEO_WORKERS`, default 1) behind
  resource admission, so playback and other assets keep their workers.
- **Stall watchdog.** A GPU decode that writes no new frame for the hardware stall timeout
  (`VELVET_HARDWARE_DECODE_STALL_TIMEOUT`, 90 s by default) is killed, trips the shared stall
  breaker (software only for 30 minutes), and the same attempt goes on in software. A software
  decode silent for 10 minutes is killed and the job retries like any failure.
- **When.** VR renditions get one from a background walk. A flat scene's is asked for
  (`POST /scenes/{id}/renditions/{rid}/seek-video`, as the player's owner) when DeoVR opens it,
  and again after a failure while Core still has automatic attempts left.
- **Bounds on asking.** 30 requests per player credential per 10 minutes, and at most 10 new
  seek videos queued or running per account and 50 per server (the walk is not counted). Over a
  bound Core answers 429 and queues nothing, and the gateway stops asking for that credential
  until `Retry-After`. A reservation is released only when its seek video reaches a terminal
  status or no longer exists, never because a read failed. The counts live in Core's memory, so a
  restart starts them again. A signed-in browser session has no player credential and never asks.
- `videoThumbnail` appears once the seek video is ready.

## Owner checks on the Quest (HITL)

- Browse the library: the groups above, VR first with a 2D group, and studio, performer, category
  and playlist groups.
- Open a numbered page by URL in DeoVR's browser (`https://<host>/deovr/browse/recent/2`), and
  from a `deovr://` link: does DeoVR load it, and is that usable for paging?
- Play a 180 SBS, a 360, a fisheye/MKX200, a flat scene, a flat SBS and a flat TB film (both
  eyes, in 3D), a scripted scene with more than one script, a scripted fisheye scene, and a
  right-first scene (expected one-eye, flat); play an 8K scene from its original and from an HLS
  rung.
- On a Quest 3, an AV1 scene offers its original; on a Quest 2 it offers only HLS. Note the
  User-Agent DeoVR sends (gateway request log), so the profile table can be confirmed.
- Open Favorites and Continue Watching page 2 by URL.
- Check the seek preview after the seek video is ready, chapters and skip intro.

## Testing

```bash
npx vitest run src/modules/webxr/server src/modules/jellyfin/server
```
