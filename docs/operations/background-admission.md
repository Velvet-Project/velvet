# Background admission

Metadata refresh, generated media/fingerprints, and path-scan jobs wait **before claiming a lease**
when measured resource pressure is high. They retain their queued state and attempt count.
Existing interactive lookup and forced-fingerprint pools bypass this gate. Running work is not killed.
Full-library scans use their existing scanner concurrency limit; this admission gate does not pause a
scan already running or promise that unrelated containers cannot saturate the host.

At startup and hourly, retention trims local generated MP4s older than 24 hours.
The server targets 64 GiB of ready seek videos across libraries, retiring the oldest
eligible files first. Active playback sessions and files without an available, enabled
filesystem source are protected, so the cache can temporarily exceed the target.
A stale `video_retired` record prevents the background walk from rebuilding each
evicted seek video. A player can request it again on demand. The same pass removes
v1 previews only when a newer v2 or v3 montage is ready for the same library, blob
and rendition. Explicit ranges do not qualify as replacements. Failed file removals
are retried on a later pass.

A saved clip's thumbnail (`GET /api/v1/scenes/{sceneId}/clip-thumbnails/{startMs}`) is
made on demand when a list of clips shows it: one frame at the clip's start, queued in the
interactive generated-asset lane like a person's cover request, never by the background walk, and
without superseding the file's queued background thumbnails (a repair of a lost or failed one
included). New ones are bounded in memory: an account, across all its credentials and its browser
session, may queue 120 per 10 minutes and the server 600, and only a request that actually queues
work counts. One that exists already, ready or being made, is served to anyone without counting. A
scene whose duration is not known yet has none. They follow the scene's file. The hourly job
retention pass retires (stale, error code `clip_thumbnail_retired`) the clip thumbnails of a file
that is no longer any scene's rendition, and the ready ones beyond a file's newest 300 (by when each
was made, oldest first). It then deletes only retired ones, the row and its stored file together:
when the file cannot be removed, the row stays retired for the next pass and the error is logged.
A clip thumbnail that is stale for any other reason, such as a scan that did not find its file, is
never deleted: it keeps its row and file and is made again when asked for once the file is back.

Linux cgroup-v2 PSI `some avg10` is sampled at most once every two seconds, falling back to host PSI
when unavailable. `VELVET_BACKGROUND_STALL_PERCENT` defaults to 20 (valid 1–100).
CPU/IO/memory PSI measures **stall time**, not utilization. Playback-session reports do not change
the threshold: activity does not establish resource contention, and admission does not query the
catalog database. The configured limits apply consistently regardless of the number of viewers.

`VELVET_BACKGROUND_MEMORY_PERCENT` defaults to 90 (valid 1–100). The working-set estimate subtracts
`inactive_file` from cgroup memory usage before comparing to its finite limit. Reclaimable filesystem
cache alone must not freeze the queue. Missing/unlimited metrics are unknown; fixed worker caps still
apply. Activity shows a safe deferral explanation with measured values, only while the local worker
is holding that queued job. Other queued work may simply be waiting for a worker slot.

Expand **Worker resource readings** on an Activity item for the latest sampled CPU, IO, memory,
and working-set readings. Missing measurements explicitly say unavailable; zero means
a successful zero reading. The sample timestamp is visible and these are worker-wide, not per-job,
measurements. Bulk inbox refreshes explicitly request background admission while preserving the
authenticated administrator in the audit trail.

Verification: use synthetic jobs and an injected pressure sampler to confirm queued/attempt-zero,
manual-lookup completion, and automatic background resumption. For deployment measurements, record
PSI, memory.current/stat/max, queue age and interactive/playback latency before/after
under comparable load. Do not interpret Go heap or page cache alone as a leak. No production
performance improvement is claimed by the synthetic regression tests.

## Verification on Ceph

Library and targeted scans share a limit of two Ceph readers initially. While
verifying files of at least 64 MiB, the scanner measures bytes delivered to
the hasher and time spent in reads and read-ahead calls. These measurements
work even when Linux PSI is unavailable. The job details show active readers,
the scanner's target and the last sampled rate. The operator's processing
intensity, available workers and playback limits can reduce actual concurrency.

- Every ten seconds, a full set of readers can try one extra reader, up to six.
  An increase must improve aggregate throughput by at least 10% over the
  previous sample. Otherwise the target drops by one and waits 30 seconds
  before another trial.
- When calls taking at least 250 ms account for a third of read time, the
  target returns to two. Ten seconds without a completed read also limits
  admissions. Active hashes keep their progress.
- If two large files each spend at least three seconds inside a read or
  read-ahead call, the scanner can start a third file while they wait.
  The same spare can start after a single ten-second stall when another
  reader has delivered bytes within the past three seconds.
  This only uses available processing capacity. A third stalled read
  cannot trigger a fourth. The temporary slot closes as reads recover.
  Playback, startup protection and administrator pauses take precedence.
  Job details report the blocked count. The server logs the extra
  admission at most once a minute, without file names.
- Standard and High modes allow up to two competing background media jobs
  during these reads, or one during stalls or playback. Existing jobs finish
  normally. Low mode keeps one shared permit. Interactive requests and
  metadata lookups keep their existing scheduling.
- With no playback, large files request 32 MiB of read-ahead per hint for one
  or two readers, 16 MiB for three or four, and 8 MiB thereafter. A reader
  issues another hint when less than one chunk remains ahead. During playback,
  the scanner splits smaller hints across readers and keeps the existing
  shared 32 MiB/s background limit and provisional Play priority.

The scanner still reads each new or changed file in full and checks its
identity before and after hashing. To evaluate a change, compare verified
bytes per second over several complete files with comparable storage load.
Check first-frame latency during the scan and allow existing jobs to finish
before comparing concurrency.

### Reuse Ceph reads for VR fingerprints

`VELVET_CEPH_FINGERPRINT_CACHE_GIB` defaults to `0` (off). Set it to an integer
from 1 to 128 to allow that many GiB of temporary copies per server. Use local
storage for the generated asset root. This trades local writes for fewer
reads from Ceph when fingerprint jobs follow scans closely. The limit caps
space in use. Total bytes written during a long scan can exceed it.

For files of at least 64 MiB in a VR library on Ceph, the scanner can copy
bytes as it hashes them. Up to two files share the limit, including copies
being written or decoded. The scanner skips copies under playback pressure
or low space and checks again every 64 MiB. It leaves the normal filesystem
reserve plus the configured budget free for on-demand verification. A copy
failure leaves the scan running. No extra media is published or backed up
as catalog content.

Only fingerprint jobs can claim these private files. Each job checks the
source identity, verifies the local SHA-256 against the catalog, and uses
the same local bytes to repeat a failed decode. Without a usable copy the
normal source and damage-confirmation path still applies. A job releases its
copy on exit. Unclaimed copies expire after 15 minutes. Each expiry suspends
new copies for 15 minutes, then 30 minutes, then one hour. After each pause
only one trial copy is allowed until a fingerprint job verifies and reuses
a copy. Verification continues throughout. Startup cleans up abandoned
process directories under `.phash-source-staging`.

Compare the ready, reused and expired snapshot counts and byte sizes in
server logs. For scan throughput, count only verification work. A separate
fingerprint proof can read an already verified file in the same process.

## When playback falls behind

The server reduces new background work while resolving a local stream's source,
including a direct copy. Cancellation releases that limit even if a filesystem
call is still blocked. A lookup taking at least 1.5 seconds carries the limit
into packaging. A faster lookup leaves the usual Ceph read window in place.

The server also checks local streaming FFmpeg runs every 250 ms. It reduces new
background work when the opening is still unpublished after 1.5 seconds, or a viewer
is waiting for a VOD segment and the producer has made no segment progress for 1.5 seconds.
This works without Linux PSI. A slow opening can also come from decoding or encoding,
so this signal alone cannot identify a disk problem. Download jobs, remote encoders
and time waiting for an encoder slot do not trigger this limit.

- New processing permits can pause for the rest of the first four seconds of the
  protected read window. This window can start only once every 30 seconds.
- Under sustained pressure, standard and high modes allow one background media
  job and one file verification at a time. After ten seconds without another
  slow sample the media limit rises to two. After another ten seconds the saved
  policy applies in full. Low mode stays at one shared slot when work resumes.
- Activity shows **Waiting for playback to catch up.** A queued job keeps its
  attempt count. The limit leaves discovery, metadata lookups and interactive
  lanes alone. Administrator pauses and existing resource checks still apply.

A slow segment can also request the same pause that protects a cold source read.
On Ceph, hash chunks and fingerprint samples can yield for up to 12 seconds in
each 30-second window. Background previews, sprites and seek videos check before
opening decoders and between batches where possible. Each such pass waits at most
once, for at most a tenth of the remaining job deadline. A running FFmpeg process
continues to completion, so a long single-pass job can still compete for storage.

Look for `background processing reduced for playback` in the server log. Its
`phase` and `wait_ms` fields describe the first slow sample in a pressure period.
The `source` sample records a completed slow lookup. The limit starts before
the lookup, even when a fast result produces no log line.

## Diagnosing a slow copy

In the `playback startup` log, compare `source_resolve_ms`, `session_to_launch_ms`
and `session_to_first_playlist_ms`. The last two times share the same origin.
On Linux, `source_lookup=no_links` means the kernel resolved a plain path in one
walk without following links. Other paths use the existing confined resolver.

For a copy from the beginning on Ceph, an available hint worker requests about
two seconds of data, bounded to 2–32 MiB and the size of the file. The
`playback Ceph copy opening` log separates open time, advice time and a timed
read of the first header byte. The header can already be cached while later
packets are slow. Resume hints use the keyframe index instead. These operations
overlap FFmpeg and their durations should not be added to startup time.
Direct copies check for the first local playlist revision every 25 ms until
publication or the first-output deadline.

## Metadata lookups are not GPU/CPU work

See [metadata throughput and rate limits](metadata-throughput.md) for provider budgets and hold diagnostics.

Background metadata provider lookups are network calls with almost no CPU, so the administrator's
**Pause GPU/CPU background work** and the processing intensity budget (1, 4 or 8 shared permits)
never hold them. A stalled GPU job holding a shared permit cannot block a lookup either. Lookups are
bounded by their own worker pools instead: `VELVET_METADATA_WORKERS` for scene lookups and
`VELVET_PEOPLE_METADATA_WORKERS` for performers and studios. They still wait for memory pressure
(they run through io and cpu stall), and each provider's Provider Hold, rate limits, request
budget and enabled flag still apply. **Pause metadata lookups** (`metadataLookupsPaused` in
`background-processing.v1`, default off) stops new background lookups on its own; forced
interactive lookups still run. A client that saves the policy without the field keeps its value.
The admin page saves each control with `PATCH /api/v1/processing`, naming only that control's
field, so two admins (or a page with a stale snapshot) never undo each other's settings.

**Lookup on open.** Opening a scene's details (`GET /api/v1/scenes/{sceneId}`), creating a
playback session (`POST /api/v1/scenes/{sceneId}/playback-plans`, which the Web player, DeoVR and
Jellyfin use) or launching an external player queues that scene's due lookups for scene-scoped
providers that pull for linked scenes (timestamp.trade) on the interactive metadata lane, without
delaying the response. A lookup the backlog already queued for the scene is raised to the
interactive lane instead. These lookups wait in their own `metadata_interactive` queue class, so
they never count toward the background queue depth. Bounds: a scene is checked at most once per 10
minutes per server; an account queues at most 30 lookups a minute and has at most 8 queued or
running; the server queues at most 120 a minute and holds at most 32 waiting. Past a bound an open
queues nothing more and returns at once. Only a person's read is an open: an OIDC user's, or a
player's acting as its owner. The gateway's own catalog reads (list hydration, images, similar
items, resume and playlist art) are not opens, queue nothing and leave the scene unclaimed, unless
they name the player's owner under the acting-account contract below. The gateway names the owner
on the DeoVR video detail and play, and the Jellyfin item detail and Jellyfin PlaybackInfo's scene
read. For a player credential the owner is the credential's `accountId`. For a browser session
(DeoVR in a browser) the
gateway asks Core once per access token with `GET /api/v1/client-policy` using the session's own
token (giving up after 1 s), caches the answered `accountId` on the session (with a fingerprint of
the token, never the token), carries it in the signed DeoVR media grant to the stream, and records
it with a Hub token when one is issued. A Hub token is one identity: a request or refresh with it
uses that token's subject and recorded account only, never a session cookie sent alongside, and a
token with no recorded account opens nothing. That
value is the user's own Web bucket, so one person lands in one bucket across Web, DeoVR, the Hub and
Jellyfin. It is not the account pin (`account-pin.js`): for iss `https://issuer.example` and sub
`user-123` Core's principal digest is
`45945dcbdc05a69435ad1835b8ca551c55b08cb238737a0025ace544537ce64e` (sha256 of `oidc_user` NUL iss
NUL sub) while the pin is `227465e29733a06dbc83b0791d239ef17f7ecb911932c0446c03006b5b3edb0a`
(sha256 of `oidc` NUL iss NUL sub). If Core cannot answer, the read is not counted as an open.

**Acting-account contract** (shared with the nominal-frame-rate probe). On a catalog read the Web
gateway makes for a player with its own service credential, it names the player's owner in exactly
one `Velvet-Acting-Account` request header value: the owner's principal digest, exactly as Core
reports it in `accountId` from `GET /api/v1/account/device-credentials/current` (64 lowercase hex
characters), sent unchanged; never a hash of the gateway's 32-hex Jellyfin-shaped `userId`. Core
honors it only from the gateway's service credentials, device-token principals with subject
`protocol-service` (the protocol service token) or `bootstrap-device` (the bootstrap device
token). From any other caller, as more than one value, or as any other value, it is ignored and
the caller's own digest is used. The native API proxy drops it from client requests. In Core,
`httpapi/acting_account.go` holds `ActingAccountHeader`, the digest pattern and
`actingAccountDigest(r)`, which returns the raw digest; a caller that needs a namespaced key (such
as the `acting:` probe share key) builds it from that digest. In the gateway,
`actingAccountHeaders(accountId)` in `velvet-protocol-catalog.js` sends it. The lookup takes the scheduled refresh's idempotency key
and advances its target, so the backlog never queues it again. Nothing is queued while metadata
lookups are paused, and a held provider's lookup moves to the hold's end. When a queued lookup
starts it checks again: if lookups were paused, the provider's outbound access turned off, or the
provider held meanwhile, it finishes without calling the provider (outcome
`metadata_lookups_paused`, `provider_disabled` or `provider_held`) and its target is due again after
the pause or the hold. The Web player refetches an empty marker list after 10, 20 and 40 seconds,
then stops.

**Backlog.** `GET /api/v1/libraries/{libraryId}/metadata/provider-backlog` (administrators) and the
**Lookup backlog** table on the Metadata providers page show, per provider: targets, overdue count,
oldest due time, distinct entities fetched in the last 24 hours and 7 days, the last success and
error, and the Provider Hold: its end, whether it is still in force, why it was set and when
(`retry_after` when the provider named the wait on a 429 or 503, `rate_limited` for the one-minute
hold; stored with the hold since migration 20261113090000), and how many lookups wait at its end. A
hold whose end has passed has no effect. The reads use the
`(provider_id, next_refresh_at)` index: on 158,000 targets the oldest due time takes about 0.01 ms
and the counts about 8 ms.

## A wedged GPU decode reads as io stall time

An Intel iGPU (i915) can wedge its video engine, typically after a GPU hang and reset in the
kernel log. A hardware decode then waits in the kernel (`i915_request_wait_timeout`) with no CPU
time and no bytes read, and the kernel counts that wait as iowait. While one is stuck, the server
cgroup's io PSI stays high (around 90%) although no disk is busy, so admission defers
every background job: sprites, thumbnails and the pHash backfill all starve. pHash frame grabs
themselves always decode on the CPU, so they never hold a GPU.

Two bounds stop this:

- **Stall timeout.** A GPU-decoded sprite tile, preview or
  thumbnail that is still running `VELVET_HARDWARE_DECODE_STALL_TIMEOUT` after it started
  (default `90s`, valid `10s` to `10m`, and shorter than both
  `VELVET_GENERATED_FINGERPRINT_TIMEOUT` and `VELVET_GENERATED_SEEK_TIMEOUT`) is killed. The timer
  is the decode's own: it fires even when the job's deadline came first, as long as the process
  is still running. A sprite is made in one pass over the file's key frames that writes every
  tile (on the GPU or in software), so on the GPU its timer restarts each time a tile is written:
  the pass is killed as stalled when it goes the timeout without a new tile, however long the
  whole file takes, and the job's deadline bounds it as a whole. Each tile is the first key frame
  at or after its moment, the frame a one-tile grab shows: a `select` step keeps only the first
  key frame of each interval before `fps` spaces them out, and a tile whose interval holds no key
  frame repeats the tile before it. The pass reads every packet of the file and decodes only its
  key frames; it does not use `-discard nokey`, because the MP4/MOV demuxer then gives key frames
  timestamps a few frames off (FFmpeg 9.0), which moves a key frame near the start of an interval
  into the interval before. Before any decode starts, the server decides whether one pass is
  safe; it grabs each tile with its own FFmpeg run instead when the tile interval is longer than
  60 seconds (a healthy pass could then go the stall timeout between two tiles; background
  sprites use the longer of 10 seconds and a 400th of the duration, so sources up to about 6.7
  hours keep the pass). The 60 seconds are sized for the default `90s` stall timeout: between two
  tiles the pass reads a whole interval of the file, so on the GPU a healthy pass needs to read an
  interval faster than the timeout. With a shorter `VELVET_HARDWARE_DECODE_STALL_TIMEOUT`, a slow
  network filesystem or a very high bitrate can make a healthy pass look stalled; that sprite is then
  made in software and the stall counts toward pausing the GPU, so keep the timeout at least one and a half times
  the longest interval you expect to read slowly. It also applies when the source's video codec is not a known inter-frame one (H.264,
  HEVC, AV1, VP9, VP8, MPEG-2, MPEG-4 Part 2, VC-1, WMV3; an intra-only codec such as MJPEG or
  ProRes, or a codec that cannot be read, gains nothing from key frames only), and logs one INFO
  line (`a sprite grabs each tile on its own instead of in one pass`) with `reason`
  (`long_interval`, `not_inter_frame_codec`, `unknown_codec`, `probe_timeout` or `probe_failed`),
  `interval_ms`, `codec`, `codec_source`, `container`, `asset_id`, `blob_id` and, for a failed
  probe, `error_class`. A software sprite takes the codec from the file's stored media inspection
  (`codec_source=inspection`); only a file not inspected yet is probed again, within the media
  inspector's default `20s` (`codec_source=probe`). A probe that runs out of time
  (`probe_timeout`, typically a slow network filesystem with a cold cache) or fails (`probe_failed`)
  says nothing about the codec; `unknown_codec` is a probe that answered with no codec. On a GPU
  the codec is the one its own source check probed (`codec_source=layout`); when that probe read
  no codec, the sprite takes the per-tile loop as `unknown_codec`, without the stored codec or a
  second probe, because the GPU's trust check never saw a codec. A
  pass that fails another way (FFmpeg exits with an error and no GPU error, writes no tile, or
  writes clearly fewer tiles than the source's duration implies) is redone one tile per FFmpeg
  run; the server logs one INFO line (`a single-pass sprite fell back to grabbing each tile`)
  with the reason and the tiles written. "Clearly fewer" is more missing tiles than the smaller
  of 20 seconds' worth of intervals and a tenth of the tiles the source's duration implies (at
  least one is always allowed): on a 30-second source at a 3-second interval, a pass that ends
  after 3 of its 10 tiles is redone tile by tile, not padded with blank tiles. The blank tiles are
  the unwritten tail of a pass accepted as complete (typically the tiles after the source's last
  key frame), within that allowance; an interval inside the file with no key frame repeats the
  tile before it instead. A stall, a GPU decode error, a yield
  to playback, a busy decode slot, a device paused or a file quarantined during the pass is
  never retried tile by tile: software redoes the sprite. Progress that arrives just as the timer
  fires still counts: the timer re-arms for the rest of a timeout from that tile instead of
  tripping the breaker. New tiles are noticed by polling (at most every second), so a tile
  written in the last poll before a full timeout of silence can still be missed. A stalled sprite, preview or thumbnail attempt
  fails as `hardware_decode_stalled` and the software executor redoes it in the same job. A stall
  is never `media_damaged` or `media_undecodable` and is not
  counted against the device's executor health; nor is a GPU decode that runs into the job's
  deadline or a cancellation, which the breaker judges instead. The whole accurate-seek fallback of a pHash
  is bounded by `VELVET_FINGERPRINT_SLOW_SEEK_BUDGET` and deferred as
  `fingerprint_deferred_slow_seek` when it runs out, and every software pHash decode runs at nice 19
  (`VELVET_FINGERPRINT_LOW_PRIORITY`), so it yields the CPU to playback when the container has a CPU
  weight rather than a hard CPU cap; see `apps/server/docs/media-fingerprints.md`. A hardware thumbnail capability probe has its own 20-second
  deadline and trips the breaker if that kills it.
- **Breaker.** A stalled run goes to software. A timeout alone never quarantines its file: only
  a strong GPU error does (below). The device pauses for 30 minutes on evidence against the GPU:
  three different files stalling on it within ten minutes, a stall no file explains, a failing
  recheck, or an FFmpeg that never exits. The breaker
  is one per process, shared with playback (see *Playback on a wedged GPU* below), and keyed by
  device: a render node, a CUDA device index, or VideoToolbox. A stall on one GPU never pauses
  another. While the sensed device is paused, sprites, previews
  and thumbnails decode in software and no hardware thumbnail probe runs on it. In every fingerprint lane, a pHash attempt never runs
  the software executor after a GPU attempt, and a job admitted to the GPU (without a software
  slot) never runs it at all. Whenever it would, the attempt ends instead, retryable, and the
  job's retry decodes in software only, never on the GPU, whatever the GPU's state by then; in the
  fingerprint lane it also takes a software slot. (The backfill and interactive lanes have no
  software slots and keep their own limits.) This covers a plan that chose software because
  hardware decoding paused (even while the plan was being built), a stalled GPU pass, a GPU pass
  the job's own deadline ended (a VR or 4K source has no separate budget, only the job's
  deadline of twice `VELVET_GENERATED_FINGERPRINT_TIMEOUT`), and any other GPU failure. A stall or
  pause is recorded as `hardware_decode_stalled`; any other failure keeps its own code, such as
  `hardware_unsupported` for a source the GPU cannot decode, or `generation_timeout` for a GPU pass
  that outlasted its budget or the job's deadline. A GPU pass that keeps going until either runs
  out does not trip the breaker, because each of its fast-seek grabs has its own stall timer,
  which is shorter than the budget, and none of them stalled. An accurate-seek grab killed that
  way does trip it, as above. Neither outcome counts against the device's executor health. The
  request for a software-only retry is kept in the server process until a run of the job claims
  it, and is dropped when the job fails terminally, is canceled or replaced. It is not stored:
  a restart drops it, like the breaker, and the recovered attempt plans normally, on the GPU if
  one is offered. A GPU failure that comes quickly asks for the software retry again. A 4K or VR
  pass that runs until the job's deadline costs one more such deadline before the next attempt
  is software only. The job's attempt limit and the fingerprint repair backoff bound this. A sprite
  pass already running stops within about a second and is redone in software, as it does when
  its file is quarantined meanwhile. Then the GPU is tried
  again; if it is still wedged, the next stall pauses it again. The server logs one WARN
  (`hardware decode stalled; decoding in software until the cooldown ends`) when the breaker
  trips and one (`hardware decoding resumed after its stall cooldown`) when it resets. While it is
  open, **Worker resource readings** on an Activity item show `Hardware decoding paused on
  <device>: …` with the trip time and when hardware decoding resumes, and the processing monitor
  (`GET /api/v1/processing`, `hardwareStall`) lists each paused device with `trippedAt` and
  `softwareUntil`.

A killed FFmpeg cannot hold its job either: a child still holding FFmpeg's output is cut off a
few seconds after the kill, and a process that does not exit even then is abandoned (WARN `FFmpeg
did not exit after it was killed`, with its pid) and the job is released (`generation_timeout`).
Releasing the job does not end the process. SIGKILL cannot interrupt an uninterruptible i915 wait,
so a surviving pid keeps charging iowait, and io PSI can stay high and admission keep deferring,
until the kernel wait ends. Nothing in userspace can clear it; a GPU reset or a reboot can. Every
such pid is listed in the worker resource readings (`Killed FFmpeg still running (pid … since …)`)
until it exits, and its exit is logged (`killed FFmpeg finally exited`).

So a wedged GPU whose decodes can be killed costs at most one stall timeout of high io PSI per 30
minutes rather than the whole fingerprint budget per job. If io PSI stays high with the breaker
open and no killed FFmpeg listed, the stall is elsewhere. A GPU that keeps tripping the breaker,
or leaves unkillable FFmpeg behind, needs its driver or kernel looked at (or the device left out of
`VELVET_HARDWARE_DEVICES`), as the server only works around it.

The breaker is keyed per device, whatever its vendor: a render node path for VAAPI and QSV
(the same Intel GPU), `cuda:N` for an NVIDIA GPU, `d3d11va:N` for a Windows adapter,
`videotoolbox` and `v4l2m2m`. A wedged Intel iGPU never pauses the NVIDIA card on the same host,
and the reverse: background decodes move to the next healthy device (or the pinned one,
`VELVET_BACKGROUND_HARDWARE_DEVICE`) before software. Every watchdog judges a run only by its
output progress (a frame, a segment, a one-frame probe's output), never by a driver's signals.

## GPU reset errors, decode threads and heavy-source slots

An Intel GPU also hung, and reset its engines, under several hardware decodes of beyond-UHD HEVC
at once (VR sources of 7260x3630 and 7680x3840). After such a reset a decode often does not stall;
it fails, or limps on, printing errors. Three rules follow:

- **One decode thread on a GPU.** Every hardware decode passes `-threads 1` (sprites, frame grabs,
  previews, seek videos, renditions and playback), from the one place a graph's decode options are
  made (`hwgraph.Graph.DecodeArgs`). Software decodes keep their thread counts (four for a frame
  grab, the background allotment, and the playback software budget). pHash grabs are software and
  unchanged.
- **One beyond-UHD HEVC decode at a time per Intel GPU.** A source of more than 4096x2304 pixels
  (whichever way round; the boundary the quarantine list's `beyond_uhd` class uses) holds its
  device's slot while its FFmpeg runs. The limit is per vendor and decode class, keyed by device
  like the breaker (VAAPI and QSV on one render node share it); the vendor is the render node's PCI
  vendor. Only Intel has a limit today; NVIDIA, AMD, Apple and ARM GPUs are unbounded. Playback
  never waits behind generated work: it asks a generated decode holding the slot to stop (that work
  is redone in software, as on a paused device, and nothing is blamed) and waits only for its
  FFmpeg to exit, and a decode stopped this way is never blamed for what its FFmpeg prints as it is
  killed, nor for a stall timer that fires during the kill. A stall watchdog publishes its stall
  in the same step that reads the yield, so a yield that lands as the watchdog fires wins and is
  not counted as a stall; only an FFmpeg that never exits after the kill still pauses the device.
  A second such playback on the same GPU plays in software at once. A generated decode (a frame grab, sprite, preview, thumbnail, seek
  video or rendition) waits up to a minute for the slot, then is refused before FFmpeg starts and
  software redoes it, as for a paused device; the attempt is recorded as `hardware_decode_stalled`
  and the speed measurement ignores it. Once it has the slot every one of them checks again, before
  FFmpeg starts, that its device is not paused and its file not quarantined: while it waited, the
  holder may have stalled and paused the device (its killed FFmpeg perhaps still in the driver), or
  a sibling decode may have quarantined the file. Either way it is refused the same way and the
  slot is free again. A preview, which opens one decoder per cut, decodes one cut per
  FFmpeg run on such a device. The media devices page lists each device's limits and how many
  decodes hold them now (`decodeLimits`).
- **GPU decode errors come in two tiers.** A hardware decode whose stderr has one of these FFmpeg
  errors is killed at once and redone in software; the server logs one structured WARN per error
  with its `signature` and `tier`. Bitstream damage (`Invalid NAL unit size`, `concealing`, ...) is
  not one of them, and a software decode is never classified.
  - **Strong: hang evidence at once.** `Failed to sync surface` (VAAPI surface map or copy,
    `libavutil/hwcontext_vaapi.c`), and `Error during QSV decoding` with `device lost`, `device
    failed` or `GPU Hang` (`libavcodec/qsvdec.c`). The file goes on the GPU quarantine list with
    trigger `hardware_decode_error` (the admin list marks it "Failed with a GPU error"), and the
    device pauses under the stall policy (three files within ten minutes, a failing recheck, an
    FFmpeg that never exits). No VA status is strong: libva has none that means a hung or lost
    device (`VA_STATUS_ERROR_TIMEDOUT` and `VA_STATUS_ERROR_HW_BUSY` are about one operation).
  - **Weak: a software redo of that operation, nothing more.** `Failed to begin picture decode
    issue`, `Failed to end picture decode issue` and the follow-on `Failed to end picture decode
    after error` (`libavcodec/vaapi_decode.c`, any VA status, 23 `VA_STATUS_ERROR_DECODING_ERROR`
    "internal decoding error" included) and `hardware accelerator failed to decode` (any vendor's
    hwaccel, for a picture or a first field). Intel's driver returns status 23 for a corrupt or
    unsupported picture on a healthy GPU, and the hwaccel line follows on every vendor, so a
    damaged file prints them too. A weak error never quarantines the file and never counts toward
    the device's breaker, on any path (generated work, playback, probes), however the software
    redo ends: a redo that succeeds proves nothing, since software can skip or blank the picture
    the GPU failed (a cover skips a frame it cannot grab, a sprite blanks its remaining tiles) and
    HEVC's software decoder can exit 0 past `Could not find ref with POC` with no damage marker.
    The WARN line says `tier=weak outcome=software_redo`; a strong one says `tier=strong
    outcome=software_redo_quarantine`. A strong line later in the same run still makes it strong.
    On playback the software redo is the session moving to software (or a published stream
    ending for a restart).
  - An FFmpeg that never exits after the kill still pauses its device on every path, whatever
    the tier, without counting the file.
  - Playback reads stderr only, one watch per stream, so stdout's partial lines never mix into it.

## Playback on a wedged GPU

A wedged GPU never fails a playback transcode; it just never writes a segment, and the viewer
would poll `master.m3u8` and get 425 "preparing" until it gave up (every VAAPI
session of an 8K VR scene can stay at position 0); the first-output watchdog below prevents that. Playback judges a hardware transcode only by its
output, whatever the vendor (NVIDIA, Intel or AMD VAAPI/QSV, Apple VideoToolbox), and never reads
a driver's signals:

- **Quick Sync startup.** With the first-output deadline unset, local Quick Sync playback
  can switch to CPU decoding and keep GPU encoding after five seconds without an output
  frame or a complete segment. This requires a verified CPU decode path and excludes Main10.
  A frame, a held segment or publication keeps the normal deadline. The early retry alone
  does not mark the GPU or file as faulty. Set the deadline explicitly to disable the early retry.
- **First output.** A hardware playback transcode with no published segment
  `VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE` after FFmpeg started (default `10s`, valid `5s`-`5m`) is
  killed. The same session restarts in software: the client keeps getting 425 and then 200, no
  error. If that software run fails too, the session ends as `playback_restart_required` (below).
- **Progress.** After its first segment, a hardware transcode that writes no new segment for
  `VELVET_PLAYBACK_STALL_WINDOW` (default `30s`, valid `5s`-`10m`) while a viewer waits at its live
  edge is killed too. A viewer waits at the live edge when its latest segment request is for the
  newest published segment and it is still asking (it fetched a segment or reloaded the media
  playlist within the stall window); the server learns both from the viewer's requests. A paused
  (silent) viewer, a viewer that seeked back, or a transcode ahead of its viewer is never counted.
  A viewer paused exactly at the live edge whose player keeps reloading the playlist does count as
  waiting; a healthy encode clears that by publishing, so only a stalled one restarts the session.
  Published segments cannot be taken back, and a software encode cannot join them seamlessly (a
  new init segment, restarted fMP4 fragment numbers, copied audio preroll across the join, a
  different frame size), so the session ends with code `playback_restart_required`: its master
  and every resource answer 409 with that code, and the Web player (the scene page, including in
  Quest Browser; on Chromium it learns this from hls.js, which never sets `video.error` for a
  409) starts a new session at the viewer's position. Each failed session is replaced at most
  once, and one play intent at most twice before the failure is shown; a viewer's retry starts
  over. The new session plans around the paused device and starts at the viewer's position (see
  *Starting a transcode at a position* below), so the viewer continues within a segment or two.

### Starting a transcode at a position

A plan request's `startPositionMs` (the resume position, a restart position, or where the
viewer seeked; at most 24 hours) makes a transcoded session start at the 2-second segment boundary
at or before it, instead of re-encoding everything before it. Copied video (direct play, remux)
starts at the source keyframe at or before it instead (see `apps/server/docs/transcoding.md`). The
encode seeks its input (`-ss` before `-i`, frame-accurate because it decodes),
keeps the source timestamps (`-copyts`), and writes fragments whose decode times are scene time
(`movflags=+frag_discont`; without it only an edit list carries the start, which hls.js ignores,
and every WebVTT cue would show late by the start). Audio that a package from the beginning copies
is converted to AAC in an offset package: copied audio keeps the source's packets from before the
seek (up to a whole GOP) with their own timestamps, and hls.js takes its time base from whichever
track starts first. AAC is trimmed to the start; the encoder's priming (one AAC frame, about
21 ms) remains, and hls.js applies it to the picture and the captions alike. The planner decides
this, so the plan, the session's stored stream plan, the encode, its validation and the package's
cache identity all say AAC: mono, stereo and quad stay (96, 160 and 256 kb/s); 5.1, 5.1(side) and
an unspecified six channels become 5.1 (384 kb/s); 6.1 becomes 6.1(back) (448 kb/s); 7.1,
7.1(wide) and an unspecified eight channels stay as they are (512 kb/s); the height layouts 5.1.2,
5.1.4, 7.1.2 and 7.1.4 fold into their 5.1 or 7.1 bed: the bed stays at unity, each height is added
to the bed channel below it at -3 dB, and a channel-linked peak limiter (alimiter, 0.98, no
make-up gain, latency compensated) catches the rare peaks where the two add up past full scale.
Every layout is checked channel by channel, with levels, with the real FFmpeg (8.1.2 and 9.0.2).
The bitrate is at most a quarter of the effective bitrate limit (the client's, lowered to the
policy's), with the video taking the rest. The layout comes from the source's inspection; an
unspecified eight-channel layout is taken as 7.1 (a known limitation: an unlabeled 5.1.2 would
play its heights from the side speakers). When the client lists no AAC, the source has not been
inspected, or its layout has no verified conversion (6.1(front), octagonal, an unspecified twelve
channels, ...), the session starts at 0 instead and the client seeks. The media playlist stays on scene time:
`#EXT-X-GAP` placeholder segments (never loaded; their URI answers 404 with `Cache-Control:
no-store`) cover 0 to the start, and `#EXT-X-START` points at it. A player's `currentTime` is
therefore scene time, and progress, resume writes, chapters, captions (one WebVTT track from 0,
without `X-TIMESTAMP-MAP`) and seek thumbnails need no mapping. The plan's `startPositionMs` says
where the stream starts; a viewer who seeks before it gets a new session there. When a complete
package from the beginning is cached, the planner serves it instead: the plan and the session say
the stream starts at 0, the plan's `reasonCodes` include `complete_package_cached` (so a client
reuses that session for any start), and the plan holds a lease on the package against cache
eviction until its own session's delivery takes it (at most five minutes; each plan has its own
lease, taken atomically with the cache check). Packages of different start positions are
cached apart. The Web
players start hls.js at the stream start (it would otherwise walk the gap segments from 0), place
a target in the stream's first segment at once, and hold autoplay until the resume position is
set, so playback never starts at 0 and jumps. Each player (the page player, the mini-player, the
VR player) has its own budget of two automatic restarts per play intent; a session confirmed to
have ended with `playback_restart_required` is dropped for every player, and a player holding it
follows from its own budget. That record is kept while any mounted player holds the session (the
revoked session answers `playback_failed` afterwards, so a paused player could not tell again).
- **Bounded kill.** A killed FFmpeg that does not exit is abandoned after a few seconds, as above,
  and the fallback goes ahead.
- **Breaker.** A playback stall is reported to the shared breaker for its device, under the
  rules above: it counts toward pausing the device and never quarantines the file. A pause logs
  one WARN naming the device, session, scene and stage. The stall records the hardware
  capability as failed. While a
  device is paused, new sessions pick the next healthy GPU (every device of every backend is
  sensed, so a second card of the same vendor counts), or software when none is left; a session
  that chose the device before the trip transcodes in software, and its row, and the row of any
  viewer that joins that shared encode later, says `software`. A package made in software is
  cached as software, never under the GPU's key. Background decodes on the paused device go to
  software too.
- **Software that keeps up.** A software transcode of a VR frame (outside a derived 2D eye) is
  capped at `VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH` on its longer edge (default `2880`, valid
  `960`-`8192`) and at the area of a 2:1 frame that wide, so 2880x1440 for SBS 180 and 2036x2036
  for a square top-bottom frame (or a frame of unknown size). Every software playback transcode
  uses x264 `VELVET_PLAYBACK_SOFTWARE_PRESET` (default `superfast`; `ultrafast`, `superfast`,
  `veryfast`, `faster` or `fast`) and shares `VELVET_PLAYBACK_SOFTWARE_THREADS` (default `0`, every
  CPU the server may use) between the decoder (about three fifths) and the encoder, at least one
  each. A running encode counts as streaming, so the pHash backfill backs off while a viewer waits;
  software pHash decodes run at nice 19, behind playback, and resource admission defers
  background jobs while the CPU is under pressure.

The processing monitor's `hardwareStall` (and the Web activity popover's GPU status) lists the
paused devices with their cooldown end and the last playback stall; the worker resource readings
say the same in text.
