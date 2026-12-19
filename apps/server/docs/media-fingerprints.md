# Media fingerprints

Velvet keeps a typed, versioned fingerprint set for each media blob. Fingerprints are computed and managed by the server; browsers and native clients never submit filesystem paths or authoritative hashes.

## Reading scan progress

**Found so far** counts supported files discovered in the current pass, including images
and supported sidecars. It becomes **Files found** once discovery finishes.
**Reused verification** counts files whose stored fingerprints or sidecar summaries
are current and whose size and modification time still match. **Checked this pass**
combines those files with the files hashed during this pass.

The dashboard counts verified files across the known inventory for the selected locations.
During discovery, the inventory can include files from an earlier pass. The total settles
after the walk. The time estimate divides bytes still to read by recent throughput over
up to five minutes, including pauses for playback. It needs at least 15 seconds of
samples and disappears after 30 seconds without reads or when there are errors.
It estimates verification time only. Inspection, metadata matching and preview creation
can continue afterwards.

See [Newly found videos](filename-parsing.md#newly-found-videos) to prioritize a file.

## Algorithms

| Algorithm | Version | Purpose |
| --- | --- | --- |
| SHA-256 | Velvet blob identity | Authoritative exact-byte identity |
| `oshash` | `opensubtitles-v1` | Stash/OpenSubtitles compatibility and fast candidate lookup |
| `md5` | `rfc1321-v1` | Compatibility with providers that still publish MD5 |
| `phash` | `stash-v0.32.0-exact-v1` | Stash-compatible 25-frame video similarity evidence |

The version column is the string Velvet stores with each value. It names a recipe, not the Stash release Velvet is currently proven against; see [Stash parity](#stash-parity). The pHash is computed by a fingerprint asset whose generator version, `stash-video-phash-v2`, names the same recipe; see [pHash recipe transitions](#phash-recipe-transitions). Values of the superseded recipe, `stash-v0.31.1-exact-v1` (generator `stash-video-phash-v1`), stay stored and stand in until each blob is backfilled.

OSHash is computed during the scanner's normal byte pass, from the head and tail chunks that pass already reads, so each file byte is read once. MD5 is compatibility-only and is computed in that pass only when `VELVET_MEDIA_MD5_ENABLED=true`; it is disabled by default. The video pHash is generated asynchronously after inspection exactly as Stash v0.32.0 generates it; see [The pHash recipe](#the-phash-recipe).

The scanner requests up to 128 KiB per sequential read. While the server is streaming
or within 90 seconds of its last media response, scanner workers share one read slot for
media hashing. They check between chunks, so an in-progress scan can yield mid-file.
Unchanged files bypass hashing. OSHash still samples the same two
64 KiB ranges and SHA-256 still covers every byte. During a backlog, extra background
generators yield to eligible file hashes and first pHashes. One generator remains in the
normal rotation and existing jobs keep their permits. This does not increase the configured
processing budget.

## The pHash recipe

`stash-v0.32.0-exact-v1` copies Stash v0.32.0 step for step (`internal/generatedassets/stash_phash.go`). Each step names the Stash source it copies:

| Step | Stash v0.32.0 | Velvet |
| --- | --- | --- |
| Probe | `pkg/ffmpeg/ffprobe.go` `NewVideoFile`: `ffprobe -v quiet -print_format json -show_format -show_streams -show_error`, plus `-show_entries stream_side_data=rotation` when `getVersion` reads FFprobe 5 or later; an FFprobe error code rejects the file. | The same call and version gate, run once per pHash before any executor attempt, within the job's remaining time. An FFprobe errno (permission denied, missing file, I/O error) is an access failure; only its invalid-data code is a rejection. |
| Video stream | `getStreamIndex`: the first video stream that is not an attached picture and is marked default, else the first video stream that is not an attached picture. | The same choice, for the VR threshold, the VAAPI layout and anything else that reads the stream. |
| Duration | `pkg/ffmpeg/ffprobe.go` `parse`: `FileDuration = math.Round(format.duration*100)/100`; an unparsable duration is 0. `pkg/file/video/scan.go` stores it as the file's duration. | The generator runs FFprobe on the source and applies the same rounding. It never uses the inspection's millisecond duration or its video-stream fallback. |
| Frame times | `pkg/hash/videophash/phash.go` `generateSprite`: `offset := 0.05 * d`, `stepSize := (0.9 * d) / 25`, `time := offset + (float64(i) * stepSize)` | The same statements, so Go evaluates and rounds them the same way on each architecture. |
| Frame grab | `pkg/ffmpeg/transcoder/screenshot.go` `ScreenshotTime` with Width 160, BMP to `-`: `-v error -y -ss T -i IN -frames:v 1 -vf scale=160:-2 -c:v bmp -f rawvideo -`; `T` is `fmt.Sprint(t)` (`pkg/ffmpeg/options.go`). No `-threads`. | The same arguments in the same order, so FFmpeg's default decoder threads apply. Standard input is `/dev/null` in both. |
| Seek fallback | `generateSprite` grabs frames in order and, at the first fast seek that fails, switches to an accurate seek (`-ss` after `-i`) for that frame and every later one. | Grabs run in parallel but are resolved in sample order: frames before the first retryable fast-seek failure keep their fast seek, and a damage report among them is final; every fast-seek result and error from that frame on is discarded, those frames are grabbed again with an accurate seek, and only that seek's errors count. Grabs after a failed frame are stopped, as they can no longer count. A software fallback that outlasts its budget defers the pHash instead of storing anything (see [Software decode priority and the fallback budget](#software-decode-priority-and-the-fallback-budget)). |
| Montage and hash | `combineImages`: 5×5 at the first frame's size; `goimagehash.PerceptionHash` (v1.1.0, `imaging` v1.6.2) | The same libraries and versions. Frames of another size are refused rather than hashed. |

**Deliberate differences, none of which can change a value Stash produces.** Grabs run in parallel (at most two per pHash) and are resolved in Stash's order, so the kept frames are the ones Stash would keep. Software grabs run through `nice -n 19` with their arguments unchanged, and a software accurate-seek fallback that outlasts its budget is deferred, not stored (see [Software decode priority and the fallback budget](#software-decode-priority-and-the-fallback-budget)). FFmpeg's output is bounded at 8 MiB, far above a 160-pixel BMP (at most about 2 MiB at the 4096-row limit), and FFprobe's at 16 MiB. A frame that is not 160 pixels wide, is taller than 4096 rows, or differs in size from the first frame is refused rather than hashed; Stash never produces one, and refusing stores nothing rather than a different value.

The superseded recipe differed in three ways: it used the inspection's millisecond duration, with a video-stream fallback, and computed `(0.05 + i*(0.9/25)) * d`, so a sample a few milliseconds off could land on the neighboring frame; it scaled with `scale=160:-1`, which gives an odd height where Stash's `-2` gives an even one; and it passed `-threads 4`. Velvet's frames are still grabbed at most two at a time per pHash (`stashPHashFrameConcurrency`), which changes no pixels. Hardware decoding, on any vendor (NVIDIA, VAAPI, QSV, VideoToolbox, AMD D3D11VA, ARM v4l2m2m), adds its input options before `-ss` and never scales: VAAPI copies the sampled frame off in its surface layout (`hwdownload,format=nv12` or `p010le`), and every other backend repacks the copied frame without loss into the software decoder's pixel format (`format=yuv420p` or `yuv420p10le`) before the same `scale=160:-2`, so the scale reads exactly the pixels it reads after a software decode. A source whose codec, profile, size or pixel format is not listed for that backend hashes in software. Before a device is used for pHashes, a one-frame probe must give byte-identical frames on the GPU and in software, and each device's first pHash is still confirmed against software as before. On Apple Silicon, VideoToolbox pHashes of 8-bit H.264 and 10-bit HEVC sources equal software's (`TestHardwarePHashEqualsTheSoftwareReference`). OSHash and MD5 hash file bytes and never decode, so no backend can change them. A hardware fast-seek grab still running `VELVET_HARDWARE_DECODE_STALL_TIMEOUT` (90 s by default) after it started is a wedged GPU: it is killed, hardware decoding pauses for 30 minutes (see the repository's `docs/operations/background-admission.md`), and the attempt ends as `hardware_decode_stalled` with nothing stored. No pass ever mixes GPU and CPU frames: the job is retried at once in software only, which decodes every sample with exactly the arguments above. Any other failed GPU attempt (an unsupported source, a parity mismatch, a pass the budget or the job's deadline ended) ends the same way rather than running the software executor in the same attempt. The request for a software-only retry lives in the server process and is not stored: a restart drops it, and the recovered attempt plans normally, on the GPU if one is offered. A GPU failure that comes quickly asks for it again, and a 4K or VR pass that runs until the job's deadline costs one more such deadline first. The job's attempt limit and the repair backoff bound this. A hardware accurate-seek grab has no fixed bound; if the job's deadline kills it, hardware decoding pauses the same way.

**Damage and other failures.** Only two outcomes prove a source's content invalid, and only they retire a blob's older pHash (see [The transition rule](#phash-recipe-transitions)):

- `media_damaged`: a grab Stash would keep reports bitstream damage. FFmpeg decodes forward from the keyframe before the sample, so the message says the error occurred within the GOP decoded for the sample at a time, not that the file is damaged at that time. A grab killed for the deadline or a cancellation is a timeout even if it left a damage line, and a hardware grab killed as stalled ends the attempt as `hardware_decode_stalled`, never counted as damage. Damage seen on the mount is final only when it reproduces on a verified snapshot (below), because a short read that truncates a packet logs the same kind of message ("Invalid NAL unit size", concealment); this covers the thread-variance check too.
- `media_undecodable`: FFprobe rejects the source as invalid data, or a decode fails as undecodable, and the failure reproduces on a verified snapshot (below). A decode failure that reproduces as damage on the snapshot is `media_damaged`.

**Snapshot proof.** A pHash failure that would count against the content (a decode failure, an FFprobe rejection, a damage report from a grab or the thread-variance check) is final only when it reproduces on a verified snapshot of the cataloged blob. Anything short of that is retryable, mostly as `source_unavailable`, and the older pHash is kept. The proof only runs after a failure, so it never changes a pHash, OSHash or MD5 that is computed.

- **The snapshot.** The proof reads every byte of the source and copies it, and the copy counts only if its SHA-256 equals the cataloged blob's. It is staged under the generated asset root (`VELVET_GENERATED_ASSET_DIR`, not the small runtime tmpfs) in `.phash-source-staging/proc-*/`, a subdirectory each server process owns. Its name keeps the extension of the path FFmpeg actually reads exactly (`phash-source-<random>.mp4`; for a cataloged path that is a symlink, the resolved target's extension), and this is required, not cosmetic: FFmpeg's demuxer selection scores the extension. MP4, MKV, AVI and MPEG-TS are mostly detected by content, but ID3-prefixed files and formats without a content probe need the extension, and an MP4 whose first known atom is past FFmpeg's 1 MiB probe window is an MP4 only by its name (without it, FFprobe reports invalid data and the source would be retired as `media_undecodable`). The snapshot is an absolute path like the source and has the source's size and modification time; nothing else about a local path feeds FFmpeg's input selection.
- **The reproduction.** FFprobe and the decode are repeated on the snapshot, which a flaky mount cannot reach. Every Stash input is taken from the snapshot: it is probed again (duration and layout, hence the frame times), and nothing measured on the mount feeds a hash of the snapshot. When the snapshot probes or decodes fine, the pHash is computed from it: the same bytes, so the same Stash value, never a value from the mount that just failed. Nothing is reproduced on the mount: what FFprobe and FFmpeg read there was never proven to be the hashed bytes, so a source of any size that cannot be staged stays retryable.
- **Room.** A snapshot may use the staging filesystem's free space (`statfs`, counted in fragment-size units on Linux) less a margin of 5% of the filesystem, at least 2 GiB and at most 16 GiB, left for previews, sprites and inspection. A source larger than that is not read at all, and a copy that grows past it is abandoned. One snapshot is staged at a time per staging directory across the process.
- **Cost.** Every proof writes a full copy of the source and, for damage, decodes it a second time, one source at a time. On a library with many damaged VR files that adds up to terabytes of snapshot writes, serialized, during the pHash backfill.
- **Stalled reads.** The proof read runs apart from the job. On cancellation or the deadline the source is closed and the job waits up to 2 seconds for the copy to stop; a copy that was still progressing stops and its partial snapshot is removed, so a VR confirmation that runs out of its budget and is retried never leaves a partial copy behind. A copy whose read is blocked is abandoned: the job returns (a cancellation is recorded as one), the slot is freed, and the partial snapshot is emptied and unlinked at once, so an abandoned read holds about one more buffer of disk (a 1 MiB write; allocation is filesystem-dependent and was 2 MiB in one test) until it returns. A read that never returns (an uninterruptible Ceph or NFS read) is logged and counts against a cap of 2 per staging directory. Two permanently stuck reads pause every proof until the server restarts: new failures stay retryable and keep their older pHash, and pHash hashing itself carries on.
- **Ownership and cleanup.** Each process holds an `flock` on the `lock` file in its subdirectory for as long as it runs. When a service starts it removes only the subdirectories whose lock it can take, because their process is gone, and a lock-less subdirectory once it is an hour old. A live process's snapshots, this one's through any path or another's sharing the root, stay. Deletion stays inside the staging directory and never follows a symlink: a staging directory that is a symlink is refused, symlinked entries are skipped, and links inside a removed directory are removed, not followed. Processes on the same root through different paths share one staging state, since the root is resolved canonically.

Every other failure, permission, missing file, I/O, timeout, resource exhaustion, hardware, storage, lease, cancellation, however often it repeats, says nothing about the content.

**Thread-variance check.** On VR-resolution sources (width ≥ 3840 or height ≥ 1920: every side-by-side VR layout from 3840×1920 up, 4K UHD, and over-under or fisheye layouts that are narrower but at least 1920 high) the 25 samples are decoded a second time with `-threads 1`, each with the seek Stash kept. If both decodes return a frame and the BMP bytes differ, or the one-thread decode reports bitstream damage, the file is `media_damaged`: frame threading changes output only when a reference is missing or corrupt, as in a file with a 4 MiB zero block. Any other failure of the one-thread decode (a launch or read error, an OOM kill, the deadline) is returned as it is.

If the first pass already has a one-thread decoder limit, it supplies the reference decode
itself. FFmpeg's automatic thread setting still requires a separate comparison. Sample grabs
start in timestamp order so an early failure bounds the amount of later work discarded.

**Cost of the check.** With multiple decoder threads it decodes every sample a second time, so a VR pHash does about twice the decoding work. The one-thread grabs run as many at once as the CPUs the process may use, from 2 to 8 (`threadVarianceConcurrency`): the tightest cgroup CPU quota on the process's own cgroup and its ancestors, found through `/proc/self/cgroup` and `/proc/self/mountinfo` (v2 `cpu.max`, v1 `cpu.cfs_quota_us`/`cpu.cfs_period_us`), so a quota on a systemd slice or a nested container counts, or else the CPU count; each uses one core, so together they use no more CPU than the default-thread pass. Measured inside the release image with FFmpeg 8.1.2, limited to 8 CPUs, on 5760×2880 HEVC sources of 26 and 29 minutes: the default pass took 1m47s–2m18s and the check 52s–59s eight grabs at a time (1m35s–2m25s two at a time). A VR pHash gets twice `VELVET_GENERATED_FINGERPRINT_TIMEOUT` (20 minutes by default) so the check never eats the budget of the default pass; every other pHash keeps the plain budget. A pHash that still times out is `generation_timeout`, keeps its older value and is retried with backoff; one whose accurate-seek fallback runs out of its own budget is `fingerprint_deferred_slow_seek` instead (below). Flat 4K UHD files, which the check also covers, still matched Stash in testing and none was flagged. On a host whose VAAPI parity is proven, a VR pHash still runs both software passes, so it saves no CPU. Below VR resolution the check does not run.

### Software decode priority and the fallback budget

Queued previews, thumbnails, sprites and seek videos also run FFmpeg at nice 19 with idle I/O where supported. This lets interactive work take priority under contention. It does not cap CPU use on an otherwise idle server. Playback and on-demand generation keep normal priority. The fingerprint setting below controls only pHash grabs.

A few software pHash frame grabs can use a server container's whole CPU quota and starve the playback transcodes running beside them. Stash's accurate-seek fallback on a damaged 8K VR file can decode many minutes of 8K HEVC from the start of the file for one 160-pixel frame. Two bounds stop that without touching any value.

**Lowest priority.** Every software FFmpeg a pHash starts, the Stash-equivalent grabs, the accurate-seek fallback and the one-thread grabs of the thread-variance check, runs at nice 19, and in the idle I/O class where `ionice` exists (`VELVET_FINGERPRINT_LOW_PRIORITY`, default `true`). The grab runs as `nice -n 19 <ffmpeg> <the same arguments>`: the server forks and execs `nice` at its normal priority, and `nice` lowers its own priority and execs FFmpeg with the arguments and environment unchanged, so FFmpeg starts at nice 19 and every decoder thread it creates inherits it. Nothing in the server itself runs at the lowered priority, so no other command it starts, playback FFmpeg included, waits behind a low-priority fork; renicing FFmpeg after it started was rejected because it would race the decoder threads FFmpeg starts within milliseconds. `nice` replaces itself with FFmpeg, so cancellation and kills reach FFmpeg as before. The server image has `nice` (coreutils 9.7) and `ionice` (util-linux 2.41.5); a host without `nice` logs once and runs the grabs at normal priority. Where `ionice` exists, `nice` execs `ionice -c 3 -t`, which puts the grab in the idle I/O class and execs FFmpeg (`-t`: if the kernel refuses the class the grab still runs, in the normal class). The idle class only matters under an I/O scheduler that honors it (BFQ); `none` and `mq-deadline` ignore it, so there only the CPU priority applies. No pHash grab decodes on a GPU. Priority decides when FFmpeg runs, never what it decodes: the arguments, including the absence of `-threads`, are byte-identical, so the pixels, and the pHash, are the same. On a busy host a low-priority pHash takes longer, so more of them reach their budget or deadline and are retried later, never hashed differently.

**Deployment: use a CPU weight, not a hard container CPU quota.** Nice only orders the threads competing for CPU time the cgroup is allowed. A hard quota (`cpu.max`) is charged to the whole container, so low-priority pHash decodes still count against the same CPUs as playback. Nice 19 makes the scheduler run playback first among them, but when pHash work fills the quota the whole group, playback included, is throttled until the next period. Nice alone therefore does not guarantee playback its CPU under a hard cap. Prefer a CPU weight to a hard cap (for example `cpu_shares: 512` instead of `cpus: "20"` in a compose override), so the container is no longer throttled as a group, nice 19 decodes yield to playback inside it, and other host services still win under contention; pinning pHash decodes to a few CPUs was not chosen. That is a deployment setting, not code: a deployment that keeps a hard `cpu.max` quota keeps this limitation. On a running server, `ps -o ni,cls -L` on a running software pHash FFmpeg should show nice 19 on every thread. The fallback budget below bounds how long a slow fallback holds the CPU either way.

**Fallback budget.** When a frame's fast seek fails and the software accurate-seek fallback starts, the whole fallback of that pHash gets `VELVET_FINGERPRINT_SLOW_SEEK_BUDGET` (default `10m`, valid `1m` to `1h`) of wall time. Every later software accurate-seek pass of the same pHash shares that deadline: the thread-variance check's one-thread accurate seeks, and the software confirmation of a hardware pass. The deadline never falls later than 15 seconds before the enclosing deadline (the flat-source fingerprint budget, or the job's deadline of twice `VELVET_GENERATED_FINGERPRINT_TIMEOUT` for a VR source), so a fallback that cannot finish in the job's time is deferred rather than ending as `generation_timeout`. A fallback must start with a meaningful share of its budget: at least one minute (or the whole budget, if shorter) before that deadline. One that starts later, in the last moments of the job, never runs: the attempt ends at once as the ordinary, retryable `fingerprint_fallback_starved` whose message states how much of the job's time was left ("frame 6 at 1234.567s failed its fast seek with only 20s of the job's time left, too little for the accurate-seek fallback"), so it is retried at once and then on the short repair ladder, and a healthy long file with one fast-seek miss is not sent onto the long backoff. A file whose fast-seek pass always leaves too little time would be retried that way forever, so starved attempts are counted in a row (`generated_assets.fallback_starvations`, kept through a canceled or abandoned run and cleared by any other outcome), and the third in a row is deferred as `fingerprint_deferred_slow_seek` ("the accurate-seek fallback was starved 3 attempts in a row"), onto the long ladder; after its wait the count starts again. When the budget ends, the running grabs are killed and the attempt ends as `fingerprint_deferred_slow_seek`, whose message names the frame and sample time whose fast seek started the fallback and the time it really had (for example "frame 6 at 1234.567s failed its fast seek and the accurate-seek fallback ran past its 10m0s budget"), followed by when it is next tried ("Next try after 2026-11-13T04:00:00Z."). The scene's processing status shows the same "Next try after" for a deferred pHash. Nothing is stored; the older pHash stays in use; the job is not retried at once (no other executor, location or software retry runs, as each would fall back the same way) and the attempt is not counted against the executor. A fallback that finishes within its budget keeps every frame it decoded, so its pHash is exactly the one computed without a budget. A GPU pass's accurate seeks have no fallback budget: they decode on the GPU, and the job's deadline and the hardware breaker judge them as before.

The deferral is an operational outcome, never damage: a grab killed at the budget is ignored even if it left a damage line, and the code is classified after the deadline and the GPU stall and before any content code. The repair pass retries it (see [pHash recipe transitions](#phash-recipe-transitions)) after a long backoff: 6 hours after the first deferral, doubling with each repair the asset has had, up to 7 days. When such a repair comes due, the wait it records until its job has run is the ladder's next rung, so a repair interrupted before it ran (a crash, a cancel) keeps the asset on the long ladder. A claim, a canceled run and an abandoned one replace the asset's error code (`cancelled`, `worker_abandoned`), so the deferral is also kept as a marker (`generated_assets.slow_seek_deferred`) that only a completed run or a failure for another reason clears; the next repair then still takes the long ladder, and the scene's processing status still reports the pHash as deferred, with its next try. An automatic repair records itself in the same transaction that reopens the asset, and only if the asset is still the failure it read (code, marker, wait and update time): a run that deferred it in between keeps its fresh wait. The operator's "retry failed fingerprints" leaves a deferred pHash alone until its wait has passed and reports how many it left (`deferred` in the operation's result, also counted in `skipped`), so one press never queues every slow 8K file at once. Its listing is only a snapshot, so the update that reopens each asset checks the deferral again in the same statement: an asset recovery deferred after the listing is left alone too. Retrying that one asset on its own still runs it at once. A VR file that needs the fallback runs both its default-thread and its one-thread accurate seeks within one budget, so such a file may stay deferred, retried less and less often; it is never hashed with different arguments to make it fit.

The thread-variance check needs no separate budget: its fast-seek grabs each decode at most one GOP, as the default pass does, and the job's deadline bounds them; its accurate-seek grabs share the fallback budget above.

## Stash parity

Stash is the standard: every stored OSHash, MD5 and pHash must equal the value the current Stash release computes for the same bytes. A change that alters any stored value fails, however much faster it is. If Stash changes its recipe, Velvet adds a new algorithm version and backfills; it never rewrites old values in place.

| Recorded | Value |
| --- | --- |
| Stash release | `v0.32.0` (commit `9e9ad972`) |
| Stash image index | `stashapp/stash@sha256:1099ffd7cc53f165916a07644874448011308a46eadbcd4edd328786e59b5eb9` |
| `linux/amd64` manifest | `sha256:989f4aaf71b91a45cae75c502e52104739cd9a503db17b185d6cdeff30cc321a` |
| `linux/arm64` manifest | `sha256:5e1cfea3ba98a47c6a331bbf33e8975fe57af1d0687c4177ca365c91a8e286f9` |
| Stash FFmpeg | 8.1.3 (bundled in the image) |
| Stash decoder | Software; the container runs without devices and no network |
| Velvet stored pHash version (recipe) | `stash-v0.32.0-exact-v1` (superseded: `stash-v0.31.1-exact-v1`) |
| Velvet pHash generator version | `stash-video-phash-v2` (superseded: `stash-video-phash-v1`) |
| Latest Stash release, last checked | `v0.32.0` on 2026-11-09: goldens unchanged on `linux/amd64` and `linux/arm64`; two fixtures added |

**Fixtures.** `internal/stashparity/testdata/fixtures` holds synthetic, rights-cleared clips made from FFmpeg test sources by `scripts/stash-parity/generate-fixtures.sh`. They cover long GOP with B-frames, variable frame rate, 90° rotation metadata, HDR10 HEVC Main 10, odd 317×177 dimensions, a 0.4 s clip, a valid video below the 64 KiB OSHash chunk, and an 8-byte file. Two fixtures fail the superseded recipe and pass only Stash's: `frame-boundary-h264.mp4` alternates black and white frames at 60 fps with a 9.983333 s duration, so a sample a few milliseconds off flips its tile, and `odd-height-checker-ffv1.mkv` is a still 317×177 checkerboard whose pHash changes with the extra scaled row of `scale=160:-1`. `testdata/manifest.json` records each fixture's size, SHA-256, and Stash's OSHash, MD5, pHash and duration, plus the Stash provenance above and the exact scan mutation. Stash refuses the 8-byte file (`cannot calculate oshash where size < 8`), and Velvet must refuse it too.

**Per-architecture pHash.** Stash's own pHash differs between its amd64 and arm64 images on two fixtures (`hdr10-hevc-main10.mp4`, `rotation-90-h264.mp4`). This is because FFmpeg's frame scaling and pixel conversion are not bit-exact across CPU architectures, so the decoded 160 px frames differ before they are hashed. Byte hashes must agree everywhere. The pHash goldens are recorded per platform, and Velvet is held to Stash on its own architecture: CI on `linux/amd64`, Apple silicon and ARM servers on `linux/arm64`.

**What CI proves.** CI runs `internal/stashparity`, `internal/fingerprint`'s Stash vectors and `TestStashPHashCompatibilityFixture` in `internal/generatedassets` inside the shipped runtime image: the `Dockerfile`'s `runtime-base` stage, the distroless root filesystem, FFmpeg and libraries production runs. `scripts/test-in-runtime-image.sh` builds each test binary in CI's Debian job container and runs it as the image's entrypoint, whose environment names its own FFmpeg (`VELVET_FFMPEG_PATH`/`VELVET_FFPROBE_PATH`), so parity is proved on the libraries production decodes with. The tests fail, and never skip, when FFmpeg is missing. `scripts/check-parity-goldens.mjs` reads the log outside the image and fails the step unless every golden passes with no skip at or beneath it, and each fixture the manifest lists reports its own pass under `TestComputeCheapMatchesStashOnEveryFixture`, `TestStoredFingerprintsMatchStash` (video fixtures) and `TestScannerRefusesFilesStashCannotOSHash` (fixtures Stash refuses), so a parent that ran no fixture cannot pass. It checks:

- `fingerprint.ComputeCheap` (MD5 on) and `OpenSubtitlesHash` on every fixture, and on Stash v0.31.1's OSHash boundary vectors.
- The production scanner, inspector, fingerprint request, pHash generator and storage, comparing each stored algorithm, version and `%016x` value with Stash.
- That the scanner refuses the 8-byte file.

**Stash's FFmpeg is the reference.** The goldens hold only on the FFmpeg release line Stash used to record them (`ffmpegVersion` in `testdata/manifest.json`, 8.1 for v0.32.0); FFmpeg 9.1 already changes two pHashes. The goldens refuse any other release line with a setup error, and `TestTheBundledFFmpegIsOnStashsReleaseLine` keeps `internal/buildinfo/ffmpeg.lock.json` on it, so Velvet's FFmpeg moves only with Stash and new goldens. To run them on macOS: `brew install ffmpeg@8`, then set `VELVET_FFMPEG_PATH` and `VELVET_FFPROBE_PATH` to its `bin/ffmpeg` and `bin/ffprobe`.

On hardware lab runners, `transcode-hardware-conformance.yml` sets `VELVET_STASH_PARITY_REQUIRE_HARDWARE`. A pHash always decodes on the CPU (a matching hash would not prove the sampled pixels identical), so the hardware check is a guard: a run pinned to the sensed GPU in hardware verification must still decode every pHash in software and match the goldens, and a GPU-configured generator must run no hardware grab. On hosts without a GPU the check skips and reports why; with the variable set it fails instead.

**Following the latest Stash release.** The parity target is the latest Stash release. From `apps/server`:

```sh
go run ./cmd/velvet-stash-parity check
```

It reads GitHub's latest published Stash release (`-latest vX.Y.Z` overrides it) and resolves that tag's image index to digests. It then runs that image over the committed fixtures on `linux/amd64` and `linux/arm64`, with the same networkless, read-only container as the goldens, and diffs every value with `testdata/manifest.json`. It prints the recorded and latest releases with their image digests, whether the goldens changed, every differing value, and one verdict:

| Verdict | Meaning | Exit |
| --- | --- | --- |
| `current` | The latest release is the recorded one, its tag still names the pinned image, and it reproduces every golden. | 0 |
| `record-new-release` | A newer release reproduces every golden exactly. | 1 |
| `investigate` | A fresh run differs from a golden, or the recorded tag now names another image. | 1 |

The check only reports. It writes no file, opens no database, never writes `media_fingerprints`, never changes `FingerprintPHashVersion`, and never replaces the committed goldens. `-json` prints the same report as JSON.

**When the values match (`record-new-release`), record only the new release.** Update `StashRelease`, `StashImageIndex` and `StashPlatformDigests` in `internal/stashparity/stash.go` to the digests the check printed, then regenerate in place:

```sh
go run ./cmd/velvet-stash-parity goldens \
  -fixtures internal/stashparity/testdata/fixtures \
  -manifest internal/stashparity/testdata/manifest.json
```

This rewrites only provenance: the release, digests, FFmpeg and build time. `goldens` refuses to replace an existing manifest when any value differs, and it refuses to record goldens when the platforms disagree on anything but the pHash. Update the Stash parity table above. Velvet's stored versions do not change, because the recipe did not.

**When a value differs (`investigate`), do not call it a recipe change yet.** Rule out the other causes first:

- Fixture bytes. A `sha256` or `size` difference means a fixture changed, not Stash.
- Platform. A difference on only one architecture can be FFmpeg scaling drift (see above). Compare against Stash's own FFmpeg version in the fresh provenance (`-json`).
- A moved tag. A re-pushed tag is reported even when the values match.
- Reproducibility. Run the check again.

Then read Stash's changelog and source for the hashing path.

Only a confirmed difference in Stash's computation is a recipe change. Adopting one is separate work, not this check's. The steps are:

1. **Keep the old golden set.** Never edit or overwrite `testdata/manifest.json`. Write the new release's goldens to a new file, for example `-manifest internal/stashparity/testdata/manifest-v0.33.0.json`, with that release pinned. The old set keeps proving the old recipe.
2. **Name a new version.** The new pHash recipe gets a new `algorithm_version` (for example `stash-v0.33.0-exact-v1`) and a new generator version beside `stash-video-phash-v1`. The old version must never be reused, because the fingerprint upsert is keyed by `(blob_id, algorithm, algorithm_version)` and replaces the value in place (`storage/fingerprints.go`). Reusing the string would rewrite every stored pHash.
3. **Backfill blob by blob.** The pHash recovery pass queues the new version for a blob even when its old asset is ready. Old rows are never updated or deleted.
4. **Match on the version each blob has.** Matching, dedupe and the missing-fingerprint filter send the preferred (new) version when a blob has it. While the backfill is incomplete, they fall back to `stash-v0.31.1-exact-v1` for blobs that have only the old one. A blob is never sent both versions, and provider requests for old-only blobs are unchanged.

**OSHash and MD5 upgrades take a different path.** These byte hashes are computed in the scanner's byte pass, not by the pHash generator, so a new OSHash or MD5 version is not backfilled by the pHash recovery lane. It gets a new `algorithm_version` the same way, and the old one is never reused. The scanner then treats every unchanged file whose blob lacks the new version as needing one rescan (see [Storage and upgrades](#storage-and-upgrades)). That rescan stores the new value beside the old row and returns the file to the fast path. MD5 is rescanned only when `VELVET_MEDIA_MD5_ENABLED=true`.

**Adding a fixture.** Generate it with `scripts/stash-parity/generate-fixtures.sh`. Then rerun the `goldens` command above at the pinned release. It may add the new fixture to the existing manifest only if every recorded fixture keeps its values; removing or changing a recorded fixture is refused.

**Comparing your own library.** This runs locally only; nothing from it is committed. From `apps/server`:

```sh
go run ./cmd/velvet-stash-parity compare -library /path/to/library
```

It hashes the library in place with Velvet's production pipeline, using a throwaway database in a temporary directory, and with the pinned Stash container. The library is mounted read-only, Stash state stays inside the container, and the container has no network and is removed afterwards. The command checks that no entry in the library changed during the run. It prints matched and mismatched counts and every mismatched path, writes a JSON report under the user cache directory (or `-report FILE`, which must be outside the library), and exits 1 on any mismatch. The report holds library paths and fingerprint values; it stays local.

## Single-process frame grab (not adopted)

The 25 pHash frames are still extracted with one FFmpeg process per frame, at most two at once (`stashPHashFrameConcurrency`). One process for all 25 was measured on 2026-11-07 and not adopted. The experiment stays in `internal/generatedassets/phash_frame_grab_experiment_test.go` so the decision can be re-checked:

```sh
VELVET_PHASH_FRAME_GRAB_EXPERIMENT=1 go test ./internal/generatedassets \
  -run TestPHashSingleProcessFrameGrabExperiment -v -count=1
```

`VELVET_PHASH_FRAME_GRAB_EXPERIMENT_MEDIA=<dir>` adds videos to the timing, which reads them only.

**Candidates.** FFmpeg cannot seek one input to 25 points, so one process has two forms:

- **25 inputs**, each with the production input options and `-ss`, and 25 outputs with the production `scale=160:-1` and BMP encoder. This keeps Stash's per-frame seek semantics.
- **One decode** with `split` and `trim`. It matched on every fixture but decodes the whole file: 33 s against 2.5 s today for a 10-minute 1080p source. It was dropped.

**Parity.** The 25-input form passes every check. On every parity video fixture, all 25 BMP frames are byte-identical to the production command, the montage is pixel-identical, and the pHash equals production and the `linux/arm64` golden. Patched into production, it also passes `go test ./internal/stashparity`, and `make scan-baseline` stores the same fingerprint digest (`7c3c3dca1878`, 1,087 rows). Not run: the `linux/amd64` goldens, VAAPI, and the real-library comparison.

**Why it was not adopted.** It is faster only because it decodes 25 frames at once instead of two, not because it saves process launches. The experiment shows this with a control: production's per-frame command run 25 at a time. Host: Apple M4 Max, 16 CPUs, FFmpeg 9.0.2, software decoding. Medians of 5 repetitions from the second of two runs, with the 1-minute load at 19–31 (shared host):

| Source | Today (per frame, 2 at once) | One process, 25 inputs | Per frame, 25 at once | Peak RSS: one grab / one process |
| --- | --- | --- | --- | --- |
| Parity fixtures (0.4–24 s) | 348–510 ms | 50–160 ms | 67–177 ms | 20–23 MiB / 112–158 MiB |
| 12 s 720p, baseline shape | 1,239 ms | 939 ms | 413 ms | 48 MiB / 624 MiB |
| 600 s 1080p | 2,644 ms | 1,908 ms | 1,110 ms | 70 MiB / 1,153 MiB |

The first run, at load 20–41, ranked them the same way. On realistic sources, separate processes at the same parallelism are 1.7–2.3× faster than one process. Total CPU time is the same for both, so launch overhead is not the cost. Adopting the single process would:

- raise per-fingerprint decode concurrency from two to 25, with no way to bound it inside FFmpeg;
- raise peak memory per pHash about 13–16× for HD sources (more for 4K and VR), against track C's rule that fingerprinting stays within each processing mode's budget;
- open 25 VAAPI decode sessions per hardware pHash, where two already fill an iGPU's video engines and more starve playback.

Its scan-baseline gain was also not uniform. Under load peaking at 1.1–2.1 per CPU, `phash.software.per_file_ms` fell from 1,498 to 824 ms on SQLite (beyond tolerance) and from 1,548 to 1,400 ms on PostgreSQL (within tolerance). The patched run reports `phash.ffmpeg_launches_per_file` as 0 because its command writes files rather than `pipe:1`, which the launch shim does not classify as a pHash frame.

If faster pHash is wanted, raising frame-grab concurrency is the lever: today's per-frame command, unchanged, is faster at any given parallelism. That is a processing-budget decision, not part of this experiment. The recipe, `stash-v0.31.1-exact-v1`, and the generator, `stash-video-phash-v1`, were unchanged by it. These measurements used that recipe's command (`-threads 4`, `scale=160:-1`); The current `stash-v0.32.0-exact-v1` command has neither, and the experiment now builds it.

## Processing admission

Background work runs within the processing mode an administrator chooses (`PUT /api/v1/processing`). Each mode has a fixed permit budget: 1 in low, 4 in standard and 8 in high. These are the same totals as before admission was split, so the host's load ceiling is unchanged. A permit is held for one unit of work and released when it finishes. It is never taken back: pausing or lowering the mode only stops new grants, and work already holding a permit runs to completion. A canceled waiter holds nothing.

Every caller that needs a permit names its kind of work, and each kind has its own cap (`internal/processing/control.go`):

| Kind | Callers | Low | Standard | High |
| --- | --- | --- | --- | --- |
| Hashing | The scanner's byte pass (SHA-256, OSHash, optional MD5), one file per permit | 1 | up to 4, 1 reserved | up to 8, 2 reserved |
| Fingerprinting | pHash fingerprint assets (the fingerprint lane) | 1 | up to 2, 1 reserved | up to 4, 1 reserved |
| Generation | Background thumbnails, previews, sprites and captions | 1 | up to 2 | up to 4 |
| Backfill | pHash backfill to a newer recipe (the backfill lane), lowest priority | 1 | up to 2 | up to 4 |

Metadata lookups take no permit: their own worker pools (`VELVET_METADATA_WORKERS`, `VELVET_PEOPLE_METADATA_WORKERS`) bound them, and only the metadata lookups pause stops them.

All kinds together never exceed the mode's budget. A reserved permit is kept free for its kind while that kind holds fewer than its reserve: other work cannot take it even when it is idle. So in standard and high a pHash backlog, however deep, always leaves a permit for hashing new files, and a long scan always leaves one for pHash. Interactive work (an operator's refresh, a playback thumbnail, an interactive path scan) never waits for admission and takes no permit. A path scan job takes none for itself either; its files take hashing permits one at a time. Unchanged files on the scanner's fast path take none, but still stop for a pause.

Backfill reserves nothing and is never in turn: it takes a permit only while no other kind that fits is waiting, so hashing, first pHashes, previews and sprites always go first, and its grants never move the turn. Because permits are never taken back, a preview queued just after a backfill pHash started waits for a free permit like any other work.

Any other permit, taken outside a kind's own reserve, follows a turn order: hashing, fingerprinting, generation, then around again. When a permit frees up, the first kind in turn that is waiting and fits gets it. In standard and high the turn moves past each kind that takes one. While a generator is running, additional generators wait if a pending hash or fingerprint can use the permit. The first generator retains its usual turn even during a continuous import.

Low mode has a single permit and reserves nothing, so the turn order is all of its arbitration, and there hashing's turn is weighted. Hashing keeps the turn for up to `lowModeHashTurns` (8) permits in a row before it moves on. A file hash holds the permit for milliseconds while a pHash holds it for over a second, so strict one-for-one turns would leave a batch of new files waiting behind one pHash per file. With the weighted turn, while hashing and fingerprinting both wait, hashing takes 8 permits and then pHash takes one. A new batch is hashed after at most about one pHash, and pHash still advances after every 8 file hashes, so neither side starves. Any other waiting kind gets a permit after at most 8 hashes and one other grant.

The fingerprint worker counts are separate from these caps and unchanged: `VELVET_FINGERPRINT_WORKERS` defaults to 2 and `VELVET_SOFTWARE_FINGERPRINT_WORKERS` to 1. They bound fingerprint jobs taken off the queue; the fingerprinting cap bounds how many of them run at once in each mode. Raising the worker counts beyond the cap, for example to 4 in standard mode, queues the extra jobs behind the cap rather than exceeding the mode's budget. Choose high mode to allow more.

## Storage and upgrades

Fingerprints are stored against the content-addressed media blob, not a path. Algorithm and algorithm version are part of the primary key so a future recipe can be backfilled without changing historical meaning. An unchanged legacy file is scanned once when the current OSHash version—or the optional MD5 version when enabled—is absent, then returns to the normal fast path. A newly inspected video's pHash job is queued as soon as its inspection is stored: the inspector names the blob to the job service, which schedules that blob at once under the same rules as recovery. A bounded recovery pass is the safety net. It durably schedules current pHash work for already-inspected legacy videos, and for any new video whose notification was lost, failed, or never reached a process that stopped first. The job service repeats that pass every 5 seconds; each pass examines a bounded page of blobs and continues where the previous page ended, wrapping at the end, so blobs that already have queued work or cannot be repaired again never stall the rest. Scheduling a blob immediately never moves that cursor. Recovery and immediate scheduling start queued jobs only up to each lane's worker count plus as many waiting jobs; the rest stay durably queued and start as soon as a job of that lane finishes, so a large backlog never holds hundreds of waiting workers in memory. An idle inspector also looks for missed inspection work once every 5 seconds, not once per worker. Two pHash jobs run at once by default and only one of them decodes in software; raise `VELVET_FINGERPRINT_WORKERS` and `VELVET_SOFTWARE_FINGERPRINT_WORKERS` when the host has spare cores or GPU decode sessions.

Administrators can read a library's pHash coverage and fingerprint work with `GET /api/v1/libraries/{libraryId}/fingerprints`. `POST .../fingerprints/queue-missing` starts a durable `fingerprint_backfill` job that walks the library in bounded batches and queues background fingerprint jobs for every missing pHash, and `POST .../fingerprints/retry-failed` starts a durable `fingerprint_retry` job that regenerates every failed fingerprint asset, including canceled ones and ones past the automatic attempt limit. Both return the library's already active operation instead of starting a second one, never queue a video that already has queued work, and only queue jobs: the job service starts queued fingerprint work in bounded batches, so a large backfill does not hold tens of thousands of waiting workers in memory. Queue missing covers videos with no usable pHash; videos that only need their stored pHash recomputed under a newer recipe are left to the paced [pHash backfill](#phash-backfill). Progress and the final `examined`/`queued`/`skipped` counts are on the operation's job record.

## pHash recipe transitions

Each supported pHash recipe is a pair of strings, listed preferred first in `productionPHashRecipes` (`internal/storage/phash_recipes.go`). This build ships two:

| Recipe | Stored algorithm version | Fingerprint asset generator version |
| --- | --- | --- |
| Stash v0.32.0 exact 25-frame montage (preferred) | `stash-v0.32.0-exact-v1` | `stash-video-phash-v2` |
| Stash v0.31.1 exact 25-frame montage (superseded) | `stash-v0.31.1-exact-v1` | `stash-video-phash-v1` |

This build computes only the preferred recipe. An asset of `stash-video-phash-v1` that is retried fails as invalid parameters without decoding.

Both strings are permanent. Storing a value upserts on (blob, algorithm, algorithm version), so reusing a string would overwrite the stored values of the old recipe in place. A changed recipe always gets a new algorithm version and a new generator version, and the registry refuses a list that pairs either string twice.

To adopt a new Stash recipe, implement it in the pHash generator, prove it against the new goldens, and prepend its pair to the list. The new recipe then takes over blob by blob:

- **Recovery** treats every blob without a value of the preferred recipe as missing, including blobs whose older asset is ready, and queues a fingerprint asset with the new generator version. Only assets of the new generator block a blob, so a ready, failed or queued asset of an older recipe never stalls it. Every failure except `media_damaged`, `media_undecodable` and an unsupported recipe (`invalid_parameters`) is repaired automatically, with no attempt limit and an exponential backoff: the first repair of a failure runs at once, and after its nth repair an asset waits 1 minute × 2^(n−1), up to 6 hours, before the next (`generated_assets.repair_count` and `retry_after`, so the backoff survives restarts). A `fingerprint_deferred_slow_seek` failure is never repaired at once: it waits 6 hours × 2^(n−1), up to 7 days, counting the asset's repairs so far ([Software decode priority and the fallback budget](#software-decode-priority-and-the-fallback-budget)). A source that is offline for a while is retried less and less often but never given up on, and when it returns the next due repair completes it. A restart resumes the same walk, because a blob leaves the work list only once its new value is stored, its new asset is queued or running, it failed with a content-invalid code, or its repair is still backing off. Queued work of the older generator is canceled as superseded; its ready assets keep serving. Blobs with no usable pHash are scheduled at once in the fingerprint lane; blobs that hold an older recipe's value are the [pHash backfill](#phash-backfill), paced in their own lane.
- **The transition rule.** A blob uses its preferred-recipe value when it has one. Otherwise its older recipe's value stands in, unless a preferred-recipe asset of the blob failed with a content-invalid outcome (`media_damaged` or `media_undecodable`, see [Damage and other failures](#the-phash-recipe)): only then is the older value no longer used anywhere, so a file the new recipe proves damaged loses its pHash. Every operational, infrastructure, cancellation or exhausted-transient failure keeps the older value in use, and recovery retries the blob. When the backfill is done, every blob has the preferred value or was proven invalid, so no older value is used. Old rows stay stored and are never rewritten; **Retry failed** reopens the fallback until the retried work fails or succeeds. `usablePHashRowFilter` (`internal/storage/phash_recipes.go`) is the one definition every consumer below uses.
- **Matching** sends one pHash per blob: the newest usable recipe that blob has. A blob still on the older recipe sends exactly what it sent before the transition, and a blob never sends both. A blob's first usable pHash enrolls its unmatched scenes for discovery at once. A backfilled value enrolls them only when it differs, as a 64-bit hash, from the older value it replaces, and that discovery is paced: dispatch runs at most one paced discovery per provider per `VELVET_PHASH_BACKFILL_DISCOVERY_INTERVAL` (default 30 s, 1 s to 1 h). The last dispatch is stored on the provider (`metadata_providers.paced_discovery_at`) and claimed under the provider's row lock, so concurrent completions, a restart, downtime or the end of a hold never release several at once; a paced discovery that is due before its slot moves to the slot. A discovery already due for the scene is left as it is. An unchanged value enrolls nothing, and a late value of an older recipe never does.
- **Dedupe** compares two renditions at the newest usable recipe both have. Values of different recipes are never compared.
- **Missing-fingerprint filter, processing status and refresh scheduling** count any usable pHash, so a scene is not reported missing while it waits for the backfill. A blob proven invalid is missing, and its processing status shows the recorded failure, such as `media_damaged`. Library fingerprint status reports backfill progress: `withFingerprint` and `missing` count the preferred recipe, work counts are assets of its generator, and `failedByReason` records how many were found `media_damaged`.
- **Generation** computes only recipes this build implements. An asset whose generator version names any other recipe fails as invalid parameters without decoding, and output whose recipe differs from the requested one is never stored.

Old rows are never updated. Rolling back to a build without the new recipe makes its rows unsupported: they stay stored but are never sent, compared or counted, matching falls back to the older recipe, and recovery gives blobs that only had the new recipe the older one again.

### pHash backfill

The backfill recomputes every stored pHash under the preferred recipe as background work (`internal/jobs/phash_backfill.go`):

- **Its own lane.** Backfill jobs carry `"phashBackfill":true` on their request and run in the `phash_backfill` lane, apart from the fingerprint lane, so a new video's first pHash never queues behind them. A background repair of a backfill job stays in the lane; an operator's forced fingerprint is interactive and runs at once.
- **Lowest priority.** They take the `Backfill` processing permit, which is granted only while no other kind of background work that fits is waiting (see [Processing admission](#processing-admission)): below previews and sprites, first pHashes, hashing and metadata.
- **Bounded queue.** Each recovery pass adds backfill work only while fewer than twice the lane's worker count are queued or running, walking backfill targets with their own cursor. The durable queue never holds the whole backfill, and a restart resumes the walk from the database. A whole walk that finds nothing rests 5 minutes before the next.
- **Admission and streaming.** A backfill job takes its backfill slot, then resource admission and its processing permit. Playback can start meanwhile, so once it holds the permit it checks the streaming limit again; over the limit it gives back the permit and the slot and waits again. It never waits while holding a permit.
- **Streaming-aware concurrency.** The server counts as streaming while it is sending media bytes, or sent some within the last 90 s: HLS manifest, playlist and segment responses, `GET .../renditions/{id}/original`, and the external-player `media.mp4` response each mark a `playback.StreamingMonitor` through a deferred helper, so a handler that panics cannot leave the server counted as streaming. While nobody streams, up to `VELVET_PHASH_BACKFILL_WORKERS` backfill jobs run (default 4, 1 to 16); while anyone does, at most `VELVET_PHASH_BACKFILL_STREAMING_WORKERS` (default 1, 0 to the idle value; 0 pauses new backfill jobs during playback). The processing mode's backfill cap (1, 2 or 4) also applies. Running jobs are never interrupted; the limit gates starts, and a waiting job's deferral reason says why it waits.

The streaming signal exists because none of the existing ones says whether bytes are flowing now. Playback sessions stay `ready` for up to their 24 h lifetime after a viewer stops; client activity reports (`started`/`progress`/`stopped`) are optional, and external players and original downloads never send them; the delivery service's active packaging set covers only HLS encodes, which finish ahead of the viewer; and the jobs lanes and resource admission know nothing of playback. Counting media responses covers every way bytes leave the server and costs two atomic operations per response.

OSHash and MD5 are not part of this lane. They are computed in the scanner's byte pass, so a new OSHash or MD5 version is backfilled by rescanning unchanged files whose current version is absent, as described in [Storage and upgrades](#storage-and-upgrades).

## Timing baseline

`make scan-baseline` measures scan, inspection and pHash timing, database writes, bytes read and FFmpeg launches against generated fixtures, on PostgreSQL. Scan and matching changes cite its numbers as before/after evidence. It also checks that stored fingerprint values are identical across runs. See [Scan timing baseline](scan-timing-baseline.md).

## Provider privacy

All fingerprints remain local by default. Metadata providers receive no local fingerprint values unless an administrator enables both outbound access and the provider's **Include fingerprints** option. Only explicitly supported current algorithm versions are sent, and only one pHash recipe per blob (see [pHash recipe transitions](#phash-recipe-transitions)). A scene sends one complete group per media blob, holding every current fingerprint of that blob, in blob order; the request bound counts blobs, never individual hashes, so a scene with many renditions or algorithms is never sent a partial group. Plugin providers receive at most 64 groups and built-in adapters at most 40; superseded versions stay stored and are never sent. Stash-box matching uses a read-only query; Velvet does not submit fingerprints, scenes, votes, or edits automatically.

Generated pHash work uses the ordinary bounded job queue and inherits its retry, cancellation, audit, and storage lifecycle behavior.

Forcing a scene fingerprint also requests a metadata refresh from the library's enabled,
outbound-enabled stash-box providers after generation succeeds. The scene targets are retained
on the durable generation request, including when the request joins an existing queued or
running fingerprint. Each generation schedules at most one refresh per scene and provider;
forcing a new generation can refresh again immediately. Failed or canceled generation does
not start this refresh, and the provider's Include fingerprints policy still controls whether
the new fingerprint may leave the server.
