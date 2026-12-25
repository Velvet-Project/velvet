# Catalog health and Clips preparation

Run `psql -X -v ON_ERROR_STOP=1 -f apps/server/scripts/catalog-health.sql` against the selected database for a read-only inventory. Run it on demand, outside the browse and refresh paths. It returns aggregate counts. A missing TMDB backdrop can mean unknown dimensions, pending work, or an unavailable provider image. Check the selected cover and candidate statuses before retrying. Preserve manual choices. No candidate count proves a particular image request will succeed.

## Film review

In Administration → Advanced → Duplicate review, select a library and choose Compare films. The scan filters for films before applying the 5,000-scene and 10,000-pair limits. A truncated scan is incomplete. Discovery creates review candidates and never deletes files. A shared title alone requires review. For a known TMDB movie ID, a measured runtime spread greater than 30 seconds also requires review. Unknown runtime cannot establish a different cut. Resolution alone is insufficient to establish identity.

The card counts catalogued renditions. The detail selector offers playable choices. Check that a retained version plays at the intended point, that the old link resolves, and that the same account sees its favorites, history and lists. The server resolves original keys without copying personal data. The Continue page suppresses repeats within the page. Check page boundaries separately when a provider returns many old keys.

## Database checks

Use EXPLAIN (ANALYZE, BUFFERS, TIMING OFF) in a read-only transaction with a short statement timeout. Compare the same provider and time window. Inspect buffer reads, heap fetches, hash batches and temp blocks as well as elapsed time. The backlog query counts unique entities across both windows in one pass using metadata_completed_window_idx. The 32 MB work_mem setting applies only to this transaction. Concurrent dashboard requests can each consume memory. The index adds storage and write cost on completed events.

An operational sample on December 12, 2026 took 869 ms for the earlier seven-day count, 364 ms for both windows with the index, and 179 ms with a warm cache and local memory setting, with one hash batch and no temp spill on the last run. These are individual samples, not latency guarantees. Repeat during active refresh and compare browse latency, lock waits and update rates before further tuning. Check metadata_provider_refresh_priority_idx for ordered reads and metadata_provider_refresh_provider_due_idx for due counts. Include partial non-null indexes and library-scoped composite keys when assessing foreign keys. Avoid dropping indexes based on a single usage snapshot.

## Browse performance

Films and Scenes share one classification pass. Images use a separate visibility check. PostgreSQL logs the membership keys, readiness markers and pending changes together so crash recovery preserves them. This adds write-ahead log traffic for changes to browse membership. On upgrade, PostgreSQL rewrites the three tables under an exclusive lock. Allow temporary disk space for the rewrite. The upgrade retains the image keys and invalidates the previous scene-only result.

At startup and once a minute the server checks for missing indexes and pending work in the background. Reads also reconcile changes in the same repeatable-read snapshot as the page. Concurrent readers release their database connection and retry with a fresh snapshot during a refresh. Persistent contention beyond 15 seconds falls back to the base query.

A new database, a restore without derived data, a source reset or more than 4,096 changes or affected IDs can still require a full pass. A request arriving during that pass may wait. Measure those cases separately from ordinary recovery. Monitor browse_page_changes by kind, transaction duration, WAL volume and dead tuples during large imports. Installation backups omit the derived tables. Keep trigger dependencies in sync with visibility and classification rules.

The scene and film rows also hold the length of each title's longest file, for the length filter and the duration sort. After the upgrade the server fills this in the background, 5,000 rows at a time, with a pause after each batch for waiting pages. Until every row has a length, these pages compute it from the files as before. A length of NULL means not stored yet. A title without files has a length of 0.

## Metadata review

Scheduled counts cover enabled providers with outbound access. A due target may still be held, paced or awaiting evidence. Check provider history before increasing throughput. An explicit TMDB person link on a StashDB profile can nominate a differently named person for review when the StashDB record is reconciled. A missing link or ambiguous identity can still require manual review.

## Portrait scenes

Orientation describes the video frame. A portrait scene keeps its scene identity, progress, actions and detail URL. On the web, cards contain portrait imagery inside the shared grid. The detail player uses the current flat, mono rendition’s display ratio. Details stack beneath it on phones and sit alongside it at 768 px and above. The mini player retains its existing frame. Changing versions can change the inline frame without changing the title.

## Clips

On the web, open **Scenes → Clips → Play clips**. Swipe vertically or use Previous and Next. The up and down arrows work from the viewer navigation. Close or press Escape to leave. **Saved moments** holds personal in/out ranges and uses the existing personal clip API.

In a saved playlist, **Play clips** plays the available flat portrait scenes in list order and stops at the end. **Play All** follows the full playlist, skipping unavailable entries. Opening an individual title leaves automatic playlist advancement off.

The viewer prepares the next page while the last clip plays and reads resume progress alongside the availability check. It keeps one active player, uses ordinary playback history and resume rules, and checks availability again when opening each item. It can warm the next item's metadata. Reduced motion or data saver disables this prefetch, autoplay and automatic advancement. A browser may also require a tap to play.

Clients can request `GET /api/v1/libraries/{libraryId}/scenes?orientation=portrait`. Keep orientation constant across cursor requests. The server filters before pagination. The viewer accepts flat portrait scenes with measured dimensions and excludes films, VR, square and unclassified items. Duration has no cutoff. Raw rendition counts include alternate versions and unavailable files. Newly inspected videos use display dimensions for quarter-turn rotation. Older measurements may need reinspection.
