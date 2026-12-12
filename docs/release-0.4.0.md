# Velvet 0.4.0 beta preparation

The next beta is **0.4.0**. **0.5.0** is the final planned beta, followed by **1.0.0**, the first stable release. This is a release plan. Use the published image pair listed in the [install guide](install.md) until the new release is available.

## What changes

- Home uses wide film cards by default. The phone film row scrolls horizontally and keeps View All. An explicit poster preference still applies.
- In Scenes, choose Clips and then Play clips to browse portrait videos. Saved moments contains your existing personal ranges.
- StashDB profiles that explicitly link a TMDB person can surface a review candidate even when the names differ. Review the evidence before combining people. Existing decisions remain in effect.
- The web build groups translations for compression and excludes unused generated styles. The Clips viewer loads on demand.
- The server uses the December 12 base image and retries connection resets briefly during initial database connection. Queries and writes are never replayed by this retry.
- Core can host verified official protocol plugins. This release preparation includes the host and generated API contracts. It does not install a compatibility plugin or expose arbitrary protocol paths through the web gateway.

## Upgrade checklist

1. Record the running image digests. Stop writes, back up PostgreSQL, configuration and persistent volumes together, and verify the backup can be restored separately.
2. Allow space and downtime for the browse tables to be rewritten under an exclusive lock. Start one server against a restored copy first. Wait for migrations and health checks before starting the matching web image.
3. Run the [catalog checks](catalog-health-and-clips.md). Compare counts before and after, review failed artwork and provider holds, and verify a multi-resolution film, resume point, favorite and saved moment.
4. Measure cold start, browse latency during refresh, hover preview and time to first frame on representative hardware. Check direct playback and the configured transcode path. An empty database smoke test cannot establish these timings.
5. For rollback, stop the upgraded services and restore the pre-upgrade database and volumes with their matching images. Do not run the old server against a migrated database.
