# Release checks

## Preparing 1.0.0

The first stable release starts with a new Velvet installation. Test both a new library built
by scanning media and a new library populated by [importing from Stash](../../apps/server/docs/stash-import.md).
Neither starts from an older Velvet database or requires a pre-existing Velvet backup.
Current beta versions and API baselines are staging toward 1.0.0; do not label an unreleased
image or contract as stable.

Use a disposable deployment and synthetic or rights-cleared media for these checks. Record
what was actually exercised and any unverified behavior. Build/test results, transport checks
and browser playback are different evidence; keep their results distinct.

For 1.0.0, complete the [HTTP/3 release checks](http3.md#playback-sign-off) on a
reference deployment. Record authenticated playback over HTTP/3, HTTP/2 fallback
with UDP blocked and a matched high-bitrate VR comparison. HTTP/3 remains optional
for operators. Keep these checks separate from the 0.5.0 beta gate.

## Playback and file changes

In the disposable deployment, check these flows in the browser:

- Start a video, seek forward and backward, pause, close it and reopen it. Check that video,
  audio and saved position behave as expected.
- Repeat with a file that needs conversion and with a second viewer of the same file. Closing
  one viewer must not strand the other or leave a new viewer waiting indefinitely.
- Check cancellation and recovery when a session ends during preparation. Record the visible
  error or retry outcome and whether the server releases the abandoned work.
- Replace a fixture video as a media manager such as Whisparr would: finish the replacement,
  then notify Velvet through the configured library-change webhook or rescan the location.
  Check which scene the replacement belongs to, that its metadata and history remain attached
  to the intended scene, and that new playback uses the replacement bytes. A renamed upgrade
  may need a shared provider identity or an explicit association; different video bytes do not
  have the same fingerprint. Do not assume path or filename similarity proves scene identity.
- On disposable storage only, check an unavailable source and insufficient temporary space.
  The result should be a bounded failure or retry, with a useful administrator-visible reason.

A Whisparr upgrade is an ordinary library change. The purpose of the replacement check is to
verify scene association and stale-session/cache handling, not to prevent the upgrade. Velvet's
standard read-only media mount permits another application to replace files on the host.

## Production (read-only)

Run `node deploy/compose/smoke.mjs` with `SMOKE_BASE_URL`, `SMOKE_SCENE_ID`, and optionally
`SMOKE_LIBRARY_ID` and `SMOKE_AUTH_COOKIE` supplied through the environment. Choose an existing
scene with ready artwork and available media. The default mode only GETs `/healthz`, the scene,
its artwork and the first 64 KiB of its original rendition. It validates image signatures, content
types, byte bounds, HTTP 206 and Content-Range. This checks transport, **not browser decoding**.
It creates no playback sessions, libraries, sources, scans, metadata jobs, or artwork.

`SMOKE_VERIFY_ONLY=true` forces read-only mode even if fixture variables are present. Authentication
is restricted to the configured origin; redirects and cross-origin media are rejected. Error response
bodies and credentials are never logged. Each request/body has a 10-second deadline; JSON is bounded
to 1 MiB, artwork to 4 MiB, original media to 64 KiB. Missing artwork or media fails visibly instead
of silently generating replacements. Direct-original checks need download permission.

## Disposable fixture workflow

`deploy/compose/run-smoke.sh` requires `SMOKE_FIXTURE_MEDIA_PATH` pointing to a dedicated directory
containing only synthetic/rights-cleared video and a `.velvet-smoke-fixture` marker. Do not point this
at a customer's library. It overrides the media mount, uses a fresh temporary data root and unique
Compose project, then removes only those disposable resources on exit.

The workflow first runs isolated provider-candidate and durable-job-recovery regression tests. It then
creates a fixture library, scans synthetic media, generates/binds a scene cover, verifies artwork bytes
and HLS manifest/segment delivery, takes a fixture backup, restarts services, and runs the strictly
read-only check against the same scene. Provider tests use synthetic HTTP responses, not real provider
accounts. Job recovery tests exercise persisted jobs and restart/recovery logic, not a production kill.
The HLS check is transport-level; release browser testing should still verify playback and seeking.

Direct fixture mutations require BOTH `SMOKE_FIXTURE_MODE=isolated` and
`SMOKE_FIXTURE_ACK=disposable-database-and-media`. Never set these on a production verification task.
Failed fixture runs are safely disposable; no automatic restoration of production data is included.

## Proof and rollout

Record commit, schema version, tests, image tags and checks run. After a fresh install or Stash
import, create the first Velvet backup and verify it can be restored into a separate empty
installation. This establishes recovery for data created in Velvet; it is not migration from
a previous Velvet release.

For later updates to an installation already in use, take and verify a catalog backup before a
schema upgrade. Older servers reject the newer schema: rollback requires a compatible build or
an explicitly approved backup restore, never an in-place blind downgrade.
