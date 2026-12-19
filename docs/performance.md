# Performance

How Velvet measures and improves speed.

## Journeys

These journeys cover most of what people do in Velvet. Each is timed from the user's action to the
rendered result.

| Journey | Starts | Ends |
| --- | --- | --- |
| `app_ready` | navigation start (web) | first route content rendered and interactive |
| `native_cold_start` | process start | first catalog content rendered |
| `browse_page` | catalog section switch, filter, sort, or page intent | destination content rendered, including Continue watching when available on Home |
| `search_results` | query submitted | results rendered |
| `scene_open` | scene link activated | scene detail rendered |
| `play_first_frame` | play intent | first video frame shown |
| `xr_browse_to_play` | headset browse selection | immersive playback first frame |

Clients send samples to the customer's own Velvet Server (`POST /api/v1/performance/journey-timings`).
Administrators read p50/p75/p95 per journey and platform in Web under Admin → Performance. Velvet Server
also logs `playback startup` stage durations for every session.

## Privacy

Timing data is numbers only. Samples carry the journey, platform, build, and durations. They never carry
scene or entity ids, titles, URLs, paths, user ids, IP addresses, or user agents. Samples stay on the
customer's server and are deleted after `VELVET_PERFORMANCE_RETENTION_DAYS` (default 30). Operators turn
collection off with `VELVET_PERFORMANCE_JOURNEYS=off`.

## Lab benchmarks (CI ratchets)

Each benchmark has a checked-in baseline. CI fails when a metric gets worse than its tolerance.
`--update` only lowers a baseline; raising one requires `--allow-regression` and a reviewer who agrees.

| Benchmark | Metric that gates CI | Baseline |
| --- | --- | --- |
| Web bundle budget | gzip bytes loaded on first paint, per route chunk, total | `apps/web/perf/bundle-baseline.json` |
| React renders | component renders for browse, scene detail, home (commit counts reported only) | `apps/web/perf/react-commit-baseline.json` |
| Server hot paths | allocations and bytes per operation | `apps/server/perf/go-bench-baseline.json` |

Gate CI on counts (bytes, allocations, component renders). They give the same answer on every
run. Report wall-clock times, but never fail CI on them. Remove a benchmark that is flaky or does not
track real user timings.

Native benchmarks (Android Macrobenchmark, iOS XCTest launch and signpost metrics) need a device or
simulator and run outside the default CI.

## Improving a step

Add a lab benchmark for a slow journey step, ship the change behind a flag, then lower the baseline
only if the field p75 drops.

## Diagnostics

`VELVET_PPROF=on` exposes Go profiling under `/api/v1/admin/debug/pprof/` to administrators only. Leave it
off except while investigating; [deployment](../apps/server/docs/deployment.md#performance-journeys-and-startup-diagnostics)
has the limits and capture commands.

## Checking browse latency while metadata is active

Run `psql -X -v ON_ERROR_STOP=1 -f scripts/perf/catalog-health.sql` against a configured
PostgreSQL connection. Optionally pass `-v library_id=...` to select a library. The default
is the first library by ID. The read-only transaction sets lock and statement timeouts.
Run it during a quiet period and during a refresh. Compare the last five minutes of provider
activity and the current index probes separately from the rolling 24-hour journey samples.

Each probe drops one warm-up and times 20 first-page ID selections. Check that all 50 rows
were available. A missing index name can mean a different plan was cheaper for a small table.
These timings exclude visibility checks, exact counts, hydration, transfer and rendering.
The dead-row figures are estimates. Check the last vacuum, analyze and statistics reset times
over multiple refresh cycles before tuning autovacuum or considering index removal. If statement
statistics are unavailable, the report cannot identify historical slow queries.

For a repeatable local comparison, run from `apps/server` with the test database helper.

```sh
./scripts/test-postgres.sh run go test ./internal/storage -run '^$' \
  -bench '^BenchmarkBrowseDuringMetadata$' -benchtime=200x -count=1
```

This reads hydrated pages of 60 scenes from a seeded 2,000-scene library. Each mode runs
twice in opposite order to expose cache warm-up and machine load effects. The background
worker defers a refresh target and writes an event every 75 ms. Check the completed refresh
count before interpreting the percentiles. This exercises database bookkeeping only. It omits
provider calls, artwork processing and full metadata reconciliation. The scheduler checks
connection use before automatic refill and between targets. With two slots left in a normal
25-connection pool, due work waits for a later tick. Running jobs and manual requests continue.

## Playback and navigation diagnostics

Inspect the browser performance trace for `velvet:journey:play_first_frame` with a delivery
suffix of `direct`, `remux`, `audio_only` or `video_transcode`. For a loading video, browsers
with video frame callbacks report the first presented frame. Already decoded videos and older
browsers use frame availability. The delivery breakdown stays local. Server startup logs
record delivery separately from the packaging mode and only cover sessions that reach the
first served segment. Compare these stages with client timings before attributing a delay.

The browser records local `velvet:playback:` measurements for the active lease through
master readiness and successful playlist, init and segment prefetches. These intervals
can overlap. Inspect them individually in DevTools. Only the latest measurement per phase
is retained. These marks contain no titles, URLs or account identifiers.

For autoplay, the full web player waits for the first video frame callback before fetching
the seek thumbnail track. Loading that track also fetches a sprite sheet that can compete
with the opening segment. Browsers without frame callbacks use decoded data. If a callback
stalls, the track can load one second after the browser reports frame availability.

`decoded-to-frame` measures the interval from `loadeddata` to the first video frame callback.
Where the browser supplies an expected display time, `decoded-to-display` and
`display-to-callback` help distinguish a late frame from a late JavaScript callback.
The display time is an estimate. A frame can precede `loadeddata`, or the callback can
precede expected display. Intervals with missing or reversed timestamps are omitted.
The reported `play_first_frame` journey still ends at the callback on those browsers.

Server startup logs include slot wait, source resolution, decoder wait, launch, first
observed playlist, validation, snapshot and installation times when those phases run.
The first observed playlist time includes the observation interval. The bundled local
hardware encoder can report the first input and packet separately. A remote job benefits
from read-ahead when the server supplies its source from Ceph. Remote worker startup
and publication still include network time.

On Linux, an authenticated scene open can warm a high-resolution, immersive or portrait
source. A saved position can also trigger a read at the resume point. The speculative
lane has one active request and one pending replacement. Its four-second deadline
prevents further work after expiry, but cannot interrupt a blocked kernel call. Active
playback has a reserved slot. No speculative source read grants access or creates a plan.

The `playback Ceph read ahead` event distinguishes a memory hit, a joined in-flight
read, a disk hit and a fresh read. The join wait is included in index time. Compact
MP4 offsets are cached under `playback-indexes/v1` in the persistent media root.
The 32 buckets each hold up to 8 MiB, evict older entries first and respect the media
space reserve. A mismatched blob digest, size, modification time, or corrupt record
forces a fresh read. The index only guides OS read-ahead. FFmpeg still reads the source
and determines the actual seek. Copy packaging uses its separate validated index.

For native navigation, use the generated `getCatalogVisibility` operation once per library
scope. Only fall back to separate type probes on an older server's 404. Keep counts for
screens that actually show totals. Vertical discovery reuses the scene listing with
`orientation=portrait` before pagination. Saved time ranges remain separate.
