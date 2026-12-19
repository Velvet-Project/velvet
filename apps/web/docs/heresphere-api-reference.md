# HereSphere API reference

What the HereSphere app (Quest and PC) expects from a server, and what Velvet's `/heresphere`
adapter sends: lists, scan and video data, favorite and rating write-back, and playback events. Compare
[`deovr-api-reference.md`](./deovr-api-reference.md), which describes what the DeoVR adapter serves.

## Sources

| Key   | Source                                                                                                                                                                                                                                                                        |
| ----- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **O** | HereSphere's official "HereSphere JSON API Version 1" document, read 2026-12-02. It is shared on the HereSphere Discord, not published, and not stored in this repo. **The authority.**                                                                                       |
| **R** | HereSphere's release notes (Quest builds), <https://heresphere.itch.io/heresphere-vr-video-player-quest-2/devlog>, cited by version (e.g. R0.7.3).                                                                                                                            |
| **I** | Servers that implement it, for how the app behaves in practice: XBVR `pkg/api/heresphere.go` at `581644d`; Stash's unmerged PR <https://github.com/stashapp/stash/pull/3794> (head `5838238`); `o-fl0w/stash-vr` `internal/api/heresphere` at `14da6ee`. All read 2026-12-02. |

O wins. I is used only where O is silent. "Unconfirmed" means neither settles it.

## Discovery and headers

- The app POSTs to `/heresphere`. A response with the header `HereSphere-JSON-Version: 1`
  switches the app to its library view. (O)
- A URL ending in `/heresphere`, typed or clicked, loads the API view directly. (O, R0.7.2)
- Every response, including video data, carries the header. (O) Send it on errors too.
- JSON responses use `Content-Type: application/json`. (I)

## Authentication

- Credentials go in the JSON body of each POST: `{ "username", "password" }`. (O)
- Token option: the app POSTs `{ username, password }` to `/heresphere/auth`. The server answers
  `{ "auth-token": "<token>", "access": 1 }`. The app then stores the token, not the password, and
  sends an `auth-token` header on **every API POST**. (O)
- `access`: `1` member (full access), `0` guest (a trailer may be served), `-1` bad login. (O)
- A failed login is still HTTP 200 with `access` `0` or `-1`. Implementations add one library list
  whose name is the message (e.g. "Login Failed") and leave it empty. (I)
- Unconfirmed: whether the library scan's **GET** requests (below) carry the token. O names only POST.
  Media, image, script and subtitle URLs are fetched directly, so each must carry its own grant.

## Library

`POST /heresphere` answers:

```json
{
  "access": 1,
  "library": [{ "name": "Recently Added", "list": ["https://velvet.example/heresphere/v/..."] }]
}
```

| Field            | Type             | Meaning                                                            | Source |
| ---------------- | ---------------- | ------------------------------------------------------------------ | ------ |
| `access`         | int              | `1`, `0`, `-1` (above)                                             | O      |
| `banner`         | object, optional | `image` (max 1920×200, alpha with rounded corners) and `link` URLs | O      |
| `library`        | array            | Named lists; any number                                            | O      |
| `library[].name` | string           | List name, shown as a tab                                          | O      |
| `library[].list` | string[]         | Video-data URLs, in order. A video may be in several lists.        | O      |

- **No paging.** Every list is sent whole. (O) Libraries over 60k videos crashed the app before
  R0.7.3.
- **Scanning.** Without `/scan`, the app sends a **GET** to every video URL, very rapidly. Rate
  limits must let that through. (O)

### `/heresphere/scan`

The app POSTs here (same header and body as any request) when it needs search and sort data. It
answers `{ "scanData": [ ... ] }`, one entry per video (O):

| Field          | Type         | Meaning                                  |
| -------------- | ------------ | ---------------------------------------- |
| `link`         | string       | The video-data URL from the library      |
| `title`        | string       | Title                                    |
| `dateReleased` | `YYYY-MM-DD` | Release date                             |
| `dateAdded`    | `YYYY-MM-DD` | Date added                               |
| `duration`     | number       | Milliseconds                             |
| `rating`       | number       | 0 to 5                                   |
| `favorites`    | int          | Users who favorited it                   |
| `comments`     | int          | Comment count                            |
| `isFavorite`   | bool         | This user's favorite                     |
| `tags`         | array        | Same shape as the video's `tags` (below) |

## Video request

To play, the app POSTs to the video URL with (O):

| Field              | Type   | Meaning                                                                                           |
| ------------------ | ------ | ------------------------------------------------------------------------------------------------- |
| `username`         | string | Credential (or the `auth-token` header)                                                           |
| `password`         | string | Credential                                                                                        |
| `needsMediaSource` | bool   | `true`: the user is playing, send `media`. `false`: data for the UI only. Missing: assume `true`. |
| edits              |        | `isFavorite`, `rating`, `tags`, `hsp`, `deleteFile` (see Write-back)                              |

## Video JSON

All fields from O. Times are milliseconds.

| Field                 | Type   | Meaning                                                                                                      |
| --------------------- | ------ | ------------------------------------------------------------------------------------------------------------ |
| `access`              | int    | `1` full, `0` guest or not full access to this video, `-1` bad login                                         |
| `title`               | string | Title                                                                                                        |
| `description`         | string | Description                                                                                                  |
| `thumbnailImage`      | URL    | Cover image (not WEBP; the app does not show it, per I)                                                      |
| `thumbnailVideo`      | URL    | Preview played on hover                                                                                      |
| `dateReleased`        | string | `YYYY-MM-DD`                                                                                                 |
| `dateAdded`           | string | `YYYY-MM-DD`                                                                                                 |
| `duration`            | number | Milliseconds                                                                                                 |
| `rating`              | number | 0 to 5                                                                                                       |
| `favorites`           | int    | Users who favorited it                                                                                       |
| `comments`            | int    | Comment count                                                                                                |
| `isFavorite`          | bool   | This user's favorite                                                                                         |
| `projection`          | string | See Projection                                                                                               |
| `stereo`              | string | `mono`, `sbs`, `tb`                                                                                          |
| `isEyeSwapped`        | bool   | Eyes swapped; default is left eye on the left or top                                                         |
| `fov`                 | number | The video's actual field of view, degrees                                                                    |
| `lens`                | string | See Projection                                                                                               |
| `cameraIPD`           | number | Camera spacing in cm; 6.4–6.5 is a good default                                                              |
| `alphaPackedSettings` | object | Optional. Present = passthrough with an alpha-packed mask. Fields optional (`shiftX`, `shiftY`, `scaleX`, …) |
| `chromaKeySettings`   | object | Optional. Present = passthrough with a chroma-key mask. Fields optional                                      |
| `hspArray`            | array  | `{ url, version }` HSP settings files. `hsp` (one URL) is the deprecated fallback                            |
| `eventServer`         | URL    | Optional. Receives playback events (below)                                                                   |
| `scripts`             | array  | `{ name, url, rating }` funscripts; several show as a picker (R0.7.2)                                        |
| `subtitles`           | array  | `{ name, language, url }`; SRT, SSA or ASS                                                                   |
| `tags`                | array  | Below                                                                                                        |
| `media`               | array  | Below                                                                                                        |
| `writeFavorite`       | bool   | Accept favorite edits. Default `false`                                                                       |
| `writeRating`         | bool   | Accept rating edits. Default `false`                                                                         |
| `writeTags`           | bool   | Accept tag edits. Default `false`                                                                            |
| `writeHSP`            | bool   | Accept HSP uploads. Default `false`                                                                          |

R0.12.0 adds `alphaExternal` (a separate alpha-mask video URL); O does not list it. R0.11.3 adds
`handyTokenUrl`: the app POSTs `{ "connectionKey" }` and expects `{ "scriptUrl" }`; O does not list
it either.

### Media

`media` is a list of encodings, each with `sources` (resolutions). The app shows both as pickers.

| Field                  | Type   | Meaning                                                                  | Source |
| ---------------------- | ------ | ------------------------------------------------------------------------ | ------ |
| `media[].name`         | string | Encoding name; O recommends the codec, e.g. `h265`, `h264`, `h264_30fps` | O      |
| `sources[].resolution` | int    | Resolution class: usually the height, but not for top-bottom video       | O      |
| `sources[].height`     | int    | Frame height                                                             | O      |
| `sources[].width`      | int    | Frame width                                                              | O      |
| `sources[].size`       | int    | Bytes                                                                    | O      |
| `sources[].url`        | URL    | The file                                                                 | O      |

- O shows only files. Whether the app plays an HLS `.m3u8` source here is **unconfirmed** (only
  Stash's unmerged code offers one).
- Multipart: with multipart encodings on in the app, `media` entries are parts and script _n_ goes
  with part _n_ (R0.7.3).

### Tags

| Field    | Type   | Meaning                                                               |
| -------- | ------ | --------------------------------------------------------------------- |
| `name`   | string | `Category:Tag`. No `:` puts it under "Uncategorized"                  |
| `start`  | number | Milliseconds                                                          |
| `end`    | number | Milliseconds; `0` means the whole video                               |
| `track`  | int    | Track. Several tags on track 0 show above the seek bar as jump points |
| `rating` | number | Tag rating                                                            |

All fields but `name` are optional. O suggests `Talent`, `Studio` and `Position` categories. (O)

## Projection, stereo and lens

| Field        | Values (O)                                                                                                |
| ------------ | --------------------------------------------------------------------------------------------------------- |
| `projection` | `perspective` (flat), `equirectangular`, `equirectangular360`, `fisheye`, `cubemap`, `equiangularCubemap` |
| `stereo`     | `mono`, `sbs`, `tb`                                                                                       |
| `lens`       | `Linear`, `MKX200`, `MKX220`, `VRCA220`                                                                   |

`fov` is separate from `lens`. Canon RF5.2 has no lens name: `fisheye`, `Linear`, `fov` 190 (R0.4;
I).

### Mapping to Velvet's frame

From `headsetFrame()` in `src/modules/webxr/server/headset-presentation.js`:

| `surface`    | `lens`    | `projection`         | `fov`                      | `lens`    |
| ------------ | --------- | -------------------- | -------------------------- | --------- |
| `flat`       | —         | `perspective`        | omit                       | `Linear`  |
| `hemisphere` | —         | `equirectangular`    | 180                        | `Linear`  |
| `sphere`     | —         | `equirectangular360` | 360                        | `Linear`  |
| `cubemap`    | —         | see below            | omit                       | `Linear`  |
| `fisheye`    | `''`      | `fisheye`            | presentation FOV, else 180 | `Linear`  |
| `fisheye`    | `mkx200`  | `fisheye`            | 200                        | `MKX200`  |
| `fisheye`    | `mkx220`  | `fisheye`            | 220                        | `MKX220`  |
| `fisheye`    | `vrca220` | `fisheye`            | 220                        | `VRCA220` |
| `fisheye`    | `rf52`    | `fisheye`            | 190                        | `Linear`  |

`stereo` maps by name. `rightFirst` maps to `isEyeSwapped: true`.

Cubemap: Core sets `cubemap_360` only from probed spherical metadata and always stores the
`google_3x2` layout. It does not record whether the faces are equi-angular, so `cubemap` versus
`equiangularCubemap` is **unconfirmed** until a real file is tested.

## Write-back

Edits ride on a POST to the video URL, in the request body, only for the `write*` flags the server
set (O). The server applies them and answers with the video JSON (I).

| Edit     | Body                 | Notes                                                                                             |
| -------- | -------------------- | ------------------------------------------------------------------------------------------------- |
| Favorite | `"isFavorite": true` | (O)                                                                                               |
| Rating   | `"rating": 4.5`      | 0 to 5 (O). Missing or null is no edit and 0 clears, as XBVR reads it (I); unconfirmed (check 12) |
| Tags     | `"tags": [ ... ]`    | The whole list (I: a missing tag was deleted)                                                     |
| HSP      | `"hsp": "<base64>"`  | A compressed HSP file (O)                                                                         |
| Delete   | `"deleteFile": true` | Permanently delete the scene files (O). No `write` flag; server decides                           |

The app may send a second POST before the first finishes (I).

## Events

When `eventServer` is set, the app POSTs each playback event there (O):

| Field           | Type   | Meaning                                                                        |
| --------------- | ------ | ------------------------------------------------------------------------------ |
| `username`      | string | User                                                                           |
| `id`            | string | The video's API URL                                                            |
| `title`         | string | Title                                                                          |
| `event`         | int    | `0` open, `1` play, `2` pause, `3` close. Seeks and speed changes come as play |
| `time`          | number | Position, milliseconds                                                         |
| `speed`         | number | Playback speed                                                                 |
| `utc`           | number | Milliseconds since the Unix epoch                                              |
| `connectionKey` | string | The synchronized peripheral's connection key                                   |

R0.9.3: `time` includes the user's script offset and is never below 0. R0.11.0: buffering sends
suspend and resume events. O does not give an event field for where to resume.

O also describes a TCP playback sync protocol (port 23554). It is fully supported only on the Vision
Pro build, which is out of scope.

## Connecting to Velvet

1. In Connected Devices select **VR players only (30 days)**. Name the headset with its model, for example **Living Room Quest 3**. Save the username and code when they appear.
2. In HereSphere open the address shown next to the code, ending in `/heresphere`. Use `/heresphere?video=vr` for the VR filter when the client preserves query strings.
3. Sign in with the device username and enter the code as the password. Revoke that device in Velvet to stop access, including existing asset links.

## Velvet behavior

- **Sign-in:** the device credential (Account, Media players: username and code, `general` or
  `deovr`) as HereSphere's username and password. `/heresphere/auth` answers that same
  `username:code` as the `auth-token`; nothing new is stored. Every media URL carries its own
  grant, on DeoVR's `/deovr/m/...` routes.
- **Writes:** `writeFavorite` is `true`. A video POST whose body has `isFavorite` `true` or
  `false` adds or removes the owner's favorite through Core, which forwards it to the user-data
  plugin; nothing is written when it already matches. After an account data clear the favorite
  write retries once. Tag, HSP and `.hs.json` editing are disabled. A video POST with
  `deleteFile: true` returns HTTP 403 before any other edits so the player keeps the local entry.
- **Ratings:** `writeRating` is `true` when the viewer may write and Velvet's user data stores
  ratings (user-data 0.8.0, `home-rails.v10`); otherwise `false`, and edits are ignored (refused with authentication off). A rating
  is the owner's own, 0.5 to 5 in halves, kept per account in the user-data plugin through Core.
  The scan and video responses include `userRating` alongside the legacy `rating` when rated.
  A cleared rating echoes `userRating: 0` in the video response. A POST with `rating` (or
  `userRating` when `rating` is absent) of 0 or less clears it. A missing or `null` rating, or one over 5, is ignored. Other values
  are rounded to the nearest half (at least 0.5). Only a change is written, and an edit retries
  once after an account data clear, like a favorite. Ratings are not tied to the personalization
  setting: rating is an explicit action, like a favorite.
- **Events:** while playing, `eventServer` is `/heresphere/e/<grant>`, a grant for that scene's
  events only: it opens no media, and media grants do not open it. Each accepted event answers 200
  with no body; an event code Velvet does not use is accepted and writes nothing. With personalization
  on, the first play of each video fetch adds one play to history; pause, close, and a play (a
  seek or speed change, at most every 30 seconds) save the resume point; close also updates
  history's watched time after a counted play. A play's first history entry carries the scene's
  title, artwork, studio, cast and tags. A point under 10 seconds is never saved, and the
  scene's length comes from Core, never from the app. A resume or history write that races an
  account data clear is dropped; later events from the same viewing still save.
- **Authentication off:** writes and events are refused (403) and never offered, since any site
  could otherwise post them as the development user.
- **Lists and scanning** — All Scenes includes up to 50,000 available scenes, newest first.
  The initial index fetches links. The bulk scan supplies titles, signed thumbnails, available
  previews, script indicators, tags, cast and ratings. `limitPageRequests` tells clients to
  use this bulk document. Only the shared catalog walk is reused for a minute. Owner
  information is fetched separately. Failed walks return 503 with a retry delay.
  A POST to `scanDoc` can revalidate its private ETag. Grants refresh at least twice per
  grant lifetime. Reconnect to refresh expired thumbnail URLs.
- **Metadata** — `fullDuration` and chapter offsets in `tagMarkers` use seconds. Global
  markers reference `tagDefinitions` without time fields. Legacy `duration` and `tags`
  use milliseconds. Timed chapters are included in the video detail.
- **Captions** — Attach SRT or WebVTT under Local subtitles in the scene editor. On play,
  each track gets a scene-specific WebVTT URL that rechecks the viewer's device credential.
  The optional [Speaches command](../../../deploy/compose/README.md#optional-speaches-service)
  generates a file for review. Scanning or playing never triggers transcription.
- **Cubemap value:** `cubemap` (`HERESPHERE_CUBEMAP_PROJECTION` in `heresphere-transform.js`)
  until a Quest test says otherwise.
- **Formats:** cubemap and right-eye-first scenes play natively (`cubemap`, `isEyeSwapped`), unlike
  DeoVR. DeoVR's output does not change.
- **Availability:** lists exclude unavailable sources. Opening an unavailable scene returns 404.

## Velvet data map

| HereSphere                                                      | Velvet source                                                                           |
| --------------------------------------------------------------- | --------------------------------------------------------------------------------------- |
| `projection`, `stereo`, `lens`, `fov`, `isEyeSwapped`           | `headsetFrame()` (above)                                                                |
| `title`, `description`, `dateReleased`, `dateAdded`, `duration` | Scene read and list summary, as for DeoVR                                               |
| `thumbnailImage`, `thumbnailVideo`                              | Cover and preview video, as for DeoVR                                                   |
| `tags`                                                          | `Studio:`, `Talent:` and plain tags (whole video); markers on track 0                   |
| `isFavorite`, `rating`                                          | `isFavorite` and `rating` from the owner's favorites and own ratings, both written back |
| `scripts`                                                       | Playable funscripts, as for DeoVR                                                       |
| `media`                                                         | Original file, plus Core's HLS rungs if the app plays them                              |
| `eventServer`                                                   | `/heresphere/e/<grant>` while playing (see Velvet decisions)                            |

Not sent (no Velvet data): `favorites` and `comments` counts, `cameraIPD`, `hspArray`,
`alphaPackedSettings`, `chromaKeySettings`, `alphaExternal`, `handyTokenUrl`, `banner`.
Personal view settings, passthrough masks, nested collections and TCP peripheral sync are outside this adapter.

## Open questions

Answered: lists (DeoVR's home lists plus "All Scenes", up to 50,000 scenes, and `/heresphere/scan`),
favorite and rating write-back and playback events (see Velvet decisions). HereSphere has no
paging, so All Scenes is one walk, reused for a minute (a new scene can take a minute to appear).

Check on a Quest against a deployed build before announcing the adapter; record the date and the
app version with each answer:

1. Cubemap: does a `cubemap_360` scene look right with `projection: "cubemap"`? If the faces
   bend, set `HERESPHERE_CUBEMAP_PROJECTION` to `equiangularCubemap` (`heresphere-transform.js`).
2. Media: does the `hls` entry in `media` play, or only the original file?
3. Scan: with `/heresphere/scan` served, does the app still GET each video URL, and do those GETs
   carry the `auth-token` header? A GET without it answers `access: 0`.
4. Device: which User-Agent does the app send? Velvet picks a decoder profile from it
   (`deovrDeviceKey`). For generic OpenXR requests it checks the device name for an explicit
   model such as Quest 3 or Quest 3S. Unidentified devices use the conservative 5760 px profile.
5. Eyes: does a right-eye-first scene show each eye on the correct side (`isEyeSwapped`)?
6. Scripts: send every axis file by name (as now), or only the main stroke script?
7. Scripts in the library: does HereSphere show or filter scripted scenes before play? If so, send `scripts` in UI data too (today they come on every POST unless `needsMediaSource` is exactly `false`, and never on a GET).
8. Thumbnails: cover and preview links are grant-signed for 6 hours. Does the app cache video data longer than that, so thumbnails break?
9. Favorites: does toggling a favorite POST `isFavorite` to the video URL, and does the app also
   send it on other POSTs? (Velvet writes only a change, so either works.)
10. Events: do events reach the `eventServer` URL exactly as given, and does reopening a video
    POST its URL again (a new grant), so each viewing counts one play? Also toggle a favorite while playing: plays must
    still count once.
11. Resume: HereSphere has no field for where to start. After a pause or close in HereSphere, does
    the scene show in Velvet's Continue at that point?
12. Ratings: how does the app send a cleared rating: `0`, `null`, or no `rating` at all? Velvet
    reads 0 as clear and a missing or `null` rating as no edit.
13. Ratings: does the app send `rating` on every POST, or only after the viewer changes it? (Velvet
    writes only a change, so a repeated value is harmless; a stale one would overwrite a rating made
    in another client, and a re-sent cached rating can also bring a rating back after an account data
    clear.)
14. Large library: how long does HereSphere wait for `/heresphere` and `/heresphere/scan` on a
    large library before giving up?
