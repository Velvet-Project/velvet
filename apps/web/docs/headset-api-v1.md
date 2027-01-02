# Headset API v1

`/api/headset/v1` is the JSON API of the VR Hub, the optional client plugin served under
`/apps/<slug>/` (see [client apps](client-apps.md)).

- Only a browser session signs in. Device codes, `x-deovr-token` and Bearer headers never do.
- Core is read, written and played as that session's own account. Its content category and blocked
  content apply as on Web.
- Every route answers 409 `plugin_disabled` unless an enabled Hub plugin is installed.
  The routes need `VR_ENABLED=true`, `VELVET_SERVER_CATALOG_TOKEN`, `VELVET_PROTOCOL_SERVICE_TOKEN`
  and, in production, the player routes' device token secret. Without the service token an
  enabled plugin still answers `plugin_disabled`.
- With authentication off, reads work as the development user; personal data and writes are off.
- Answers are `private, no-store`. Bodies over 16 KiB get 413.

## Endpoints

| Method and path                              | Answer                                                                                        |
| -------------------------------------------- | --------------------------------------------------------------------------------------------- |
| `GET /session`                               | API version, user, locale, locales, `personalization`                                         |
| `GET /home`                                  | Core's raw Home reads plus `extra`; `/home/feed` composes them                                |
| `POST /home/feed`                            | Home as Web composes it: `rails` and `performers` (see Home)                                  |
| `GET /lists/:key`                            | `new`, `released`, `all`, `collection`, `continue`, `history`, `following`                    |
| `GET /directories/:kind`                     | `studio`, `performer`, `tag`; sort `name`, `recent`, `scenes`; `total`                        |
| `GET /directories/:kind/:id/scenes`          | Scenes of one entity                                                                          |
| `GET /search?q=`                             | Scene search                                                                                  |
| `GET /suggest?q=`                            | Up to 8 per group, each with `image` and `open`                                               |
| `GET /scenes/:id`                            | Panel: card fields with the whole cast, `format`, `qualities`, `resumeMs`, `chapters`, `seek` |
| `GET /scenes/:id/related`                    | Related scenes, as a list (see Scene extras)                                                  |
| `POST /scenes/:id/play`                      | Sources, `format`, `quality`, `resumeMs`, `events` for the given limits                       |
| `POST /events/:grant`                        | One playback event; 204                                                                       |
| `PUT`, `DELETE /scenes/:id/favorite`         | Save or remove a favorite                                                                     |
| `PUT`, `DELETE /studios/:id/follow`          | Follow or unfollow a studio                                                                   |
| `DELETE /lists/continue/:sceneId`            | Hide from Continue Watching; the resume point stays                                           |
| `DELETE /history`                            | Clear history                                                                                 |
| `GET /handoff/targets`                       | External player targets                                                                       |
| `POST /scenes/:id/handoff`                   | Launch URL, returned once                                                                     |
| `GET /handoffs`, `DELETE /handoffs/:grantId` | List or revoke handoffs                                                                       |

Media and event URLs are root-relative, so they share the Hub's origin. `expiresAt` in
`/session` is `null`: the session's end is not known to this API.

## Home

`POST /home/feed` composes Home with Web's own rules, for the account's content category,
blocked content and personalization. Every body field is optional (16 KiB at most):

- `exposure`: `{ "<scene id>": <seenAt ms> }`, up to 150 cards this headset showed in the last
  two hours. Seen cards move after unseen ones.
- `delivered`: up to 150 scene ids of feed cards already shown, in order; they keep their places.
  Send `[]` after a filter change.
- `sessionMode` (`ghost`, `local`, `forever`), `thumbnailSize` (`small`, `medium`, `large`), and
  `now`, the headset's clock in ms (exposure times are read on it). `ghost` leaves out the viewing
  history. So does an account with personalization off, whatever `sessionMode` says.

`?video=vr|flat` overrides the account's VR filter. The answer is
`{ rails: [{ key, kind, title, name, items }], performers: [{ id, name, image }] }`. Rails come in
Web's order: `continue`, then `performer` (`favorite_performer`, `watched_performer`), then feed
sections (`feed:<id>`, whose `kind` is `new_release`, `recommendation`, `followed_studio`,
`studio_new`, `discovery`, `trending` or `performer_pick`). `title` is Web's English heading;
localize from `kind` and `name`. Rail `key`s are per response; do not keep them. Nothing from the body is stored. Continue reads the first 200
rows, as Web does.

## Errors

Errors are `{"error": "<code>"}`.

| Code                          | Status | Meaning                                                              |
| ----------------------------- | ------ | -------------------------------------------------------------------- |
| `signed_out`                  | 401    | No session, or it ended (`X-Velvet-Session-Expired: true`)           |
| `plugin_disabled`             | 409    | No enabled Hub plugin                                                |
| `session_renewal_unavailable` | 503    | Sign-in renewal is down; retry                                       |
| `unavailable`                 | 503    | A needed service is down; retry                                      |
| `personal_data_unavailable`   | 503    | User data is off or unreachable                                      |
| `not_saved`                   | 502    | A write was not stored                                               |
| `not_playable`                | 422    | No media; `reason` says why                                          |
| `invalid_request`             | 400    | A bad body, id or query                                              |
| `not_found`                   | 404    | Unknown or refused scene, entity or route                            |
| `payload_too_large`           | 413    | A body over 16 KiB                                                   |
| `request_failed`              | 500    | An unexpected failure                                                |
| `vr_disabled`                 | 404    | The headset routes are not mounted: VR is off, or a token is missing |

`cursor_expired` (409) restarts a list.

Handoff routes pass Core's 409, 422 and 429 refusals through with Core's code (`refused` if it
has none) and any `Retry-After`. Core sends 409 `external_media_unsupported` (the media needs
conversion), 409 `external_player_unsupported` and 429 `external_playback_limit` (stop a
handoff first).

## Paging

Lists show up to 24 per page; a short page may still carry `nextCursor`. `nextCursor` is
opaque; send it back as `cursor`. Filters are `video=flat|vr`, `projection=180|360` (VR only)
and `tagId=`. Directories also answer `total`, or `null` when Core gives none; treat `null` as unknown and hide the count.

## Formats

`format` is `{ surface, stereo, lens, swapEyes }`. A scene whose layout is unknown or not
supported has `playable: false` and a `reason` (`no_file`, `format_unknown`,
`format_unsupported`); no media URL is built for it.

## Scene extras

- `chapters` on the panel: `[{ startMs, endMs, title }]` from the scene's markers, for the
  played edition, ordered by start; `endMs` is `null` for an open range. `[]` when there are none
  or they cannot be read.
- `seek` on the panel: the timeline preview sheet `{ url, intervalMs, columns, rows, tileWidth, tileHeight }`,
  or `null`. Tile `n` starts at `n × intervalMs`, at column `n % columns` and row
  `floor(n / columns)`; tiles are valid for `t` within the scene's duration, and the last row may
  be partly empty. `url` is a same-origin artwork URL; load it as you load `image`. The image
  may be wider than `columns × tileWidth`: take texture coordinates from its loaded size. A tile
  holds the whole frame, both eyes for a stereo `format`.
- `GET /scenes/:id/related` lists scenes Core relates to this one, with the list filters and
  paging. It matches Web: blocked content applies, and so do dismissals and feedback when
  personalization is on; feedback order applies within each 24-row page. The account's content
  category does not apply.
- `GET /lists/following` lists the scenes of the 50 most recently followed studios, newest first.
  It applies the account's category, blocked content and list filters like `new`. It needs user
  data, not personalization.
- Card `progress` (0 to 1) covers the 200 newest unfinished scenes, as Web's cards do. It is
  `null` when unknown or when personalization is off.

## Events

The Hub posts `application/json` bodies `{ "type": "start|progress|pause|seek|end",
"positionMs": <number> }`, about once a second for
progress. A seek or pause saves at once unless a write happened in the last 2 seconds.

`/play` answers `quality`, the rendition it chose, in the same shape as a `qualities[]` entry. Send
`viewing`, this viewing's first `events` URL exactly as received (root-relative), with later
`/play` calls (a quality switch, a resume after an error). It comes back as `events` while it is
a live grant for this user, session, account and scene, so the viewing counts once. An events
grant lasts 6 hours. Media grants last the scene's length plus 30 minutes, so after a long pause
call `/play` again with `viewing`.

An `/events` 404 means the grant is no longer valid for this session or account (for example
after a sign-in renewal). Call `/play` again with `viewing`; do not end the viewing.

## Privacy

Session tokens never leave the server. Launch URLs are never logged. Web stores no user data;
it all stays in the user-data plugin.
