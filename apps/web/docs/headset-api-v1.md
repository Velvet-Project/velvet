# Headset API v1

`/api/headset/v1` is the JSON API of the VR Hub, the optional client plugin served under
`/apps/<slug>/` (see [client apps](client-apps.md)).

- Only a browser session signs in. Device codes, `x-deovr-token` and Bearer headers never do.
- Core is read and written as that session's own account. Its content category and blocked
  content apply as on Web.
- Every route answers 409 `plugin_disabled` unless an enabled Hub plugin is installed.
  The routes need `VR_ENABLED=true`, `VELVET_SERVER_CATALOG_TOKEN`, `VELVET_PROTOCOL_SERVICE_TOKEN`
  and, in production, the player routes' device token secret. Without the service token an
  enabled plugin still answers `plugin_disabled`.
- With authentication off, reads work as the development user; personal data and writes are off.
- Answers are `private, no-store`. Bodies over 16 KiB get 413.

## Endpoints

| Method and path                              | Answer                                                        |
| -------------------------------------------- | ------------------------------------------------------------- |
| `GET /session`                               | API version, user, locale, locales, `personalization`         |
| `GET /home`                                  | Core's raw Home reads plus `extra`; the Hub composes the feed |
| `GET /lists/:key`                            | `new`, `released`, `all`, `collection`, `continue`, `history` |
| `GET /directories/:kind`                     | `studio`, `performer`, `tag`; sort `name`, `recent`, `scenes` |
| `GET /directories/:kind/:id/scenes`          | Scenes of one entity                                          |
| `GET /search?q=`                             | Scene search                                                  |
| `GET /suggest?q=`                            | Up to 8 per group, each with `image` and `open`               |
| `GET /scenes/:id`                            | Panel: card fields, `format`, `qualities`, `resumeMs`         |
| `POST /scenes/:id/play`                      | Sources, `format`, `resumeMs`, `events` for the given limits  |
| `POST /events/:grant`                        | One playback event; 204                                       |
| `PUT`, `DELETE /scenes/:id/favorite`         | Save or remove a favorite                                     |
| `PUT`, `DELETE /studios/:id/follow`          | Follow or unfollow a studio                                   |
| `DELETE /lists/continue/:sceneId`            | Hide from Continue Watching; the resume point stays           |
| `DELETE /history`                            | Clear history                                                 |
| `GET /handoff/targets`                       | External player targets                                       |
| `POST /scenes/:id/handoff`                   | Launch URL, returned once                                     |
| `GET /handoffs`, `DELETE /handoffs/:grantId` | List or revoke handoffs                                       |

Media and event URLs are root-relative, so they share the Hub's origin. `expiresAt` in
`/session` is `null`: the session's end is not known to this API.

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

## Paging

Lists show up to 24 per page; a short page may still carry `nextCursor`. `nextCursor` is
opaque; send it back as `cursor`. Filters are `video=flat|vr`, `projection=180|360` (VR only)
and `tagId=`.

## Formats

`format` is `{ surface, stereo, lens, swapEyes }`. A scene whose layout is unknown or not
supported has `playable: false` and a `reason` (`no_file`, `format_unknown`,
`format_unsupported`); no media URL is built for it.

## Events

The Hub posts `application/json` bodies `{ "type": "start|progress|pause|seek|end",
"positionMs": <number> }`, about once a second for progress. A seek or pause saves at once unless a write happened in
the last 2 seconds.

## Privacy

Session tokens never leave the server. Launch URLs are never logged. Web stores no user data;
it all stays in the user-data plugin.
