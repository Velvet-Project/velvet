# Metadata throughput and rate limits

Use **Administration → Metadata providers** to compare due items, the oldest due time, recent fetches, last success, last error and active holds. Compare two readings over the same interval. One job can make several HTTP requests, find no match or open a review. Completed jobs alone cannot tell you the request rate.

## Provider guidance

| Service | Published limit | Velvet setup request budget per invocation |
| --- | --- | ---: |
| TMDB | [TMDB rate limiting](https://developer.themoviedb.org/docs/rate-limiting) describes a changeable upper bound around 40 requests/second. The old 40 per 10 seconds rule was retired. Respect [HTTP 429](https://developer.themoviedb.org/docs/errors). | 25 |
| StashDB, ThePornDB, FansDB | No fixed public quota verified. Confirm with the operator of the configured endpoint. | 25 |
| timestamp.trade | No fixed public quota verified. | 25 |
| Babepedia, Boobpedia | Website lookups. No fixed public quota verified. | 4 |
| JavDB | Website lookup. No fixed public quota verified. | 1 |

These budgets bound one lookup and may differ on existing connections. Generic plugin setup uses 25. Other libraries, accounts or applications may use the same upstream key or IP. Never use a published ceiling as a target.

## Diagnosing a backlog

1. Check whether the service is enabled and whether metadata lookups are paused. A future hold time means the provider is waiting. An expired hold is historical.
2. A 429 or 503 with a valid Retry-After extends the provider hold. A 429 without a usable delay gets a one-minute hold. Velvet keeps the later expiry, bounded to one year. Let the hold expire before testing. Repeated manual retries can extend the wait.
3. Separate authentication, invalid results, no match and review-required outcomes from throttling. Fix credentials or review the evidence before increasing concurrency.
4. Check **Processing** for the work actually waiting. Scene and people lookups each default to two background workers. VELVET_METADATA_WORKERS and VELVET_PEOPLE_METADATA_WORKERS each accept 1–8. These are concurrency controls. For a sustained backlog with no active holds and spare resources, change one pool by one worker, compare successful fetches and new errors over equal intervals, and revert if throttling or latency rises.
5. A pending remote cover after a successful match uses a separate, single background artwork worker. It respects background pause and resource pressure, and does not wait for a video generation permit. Review thumbnail progress separately from sprite and preview generation.

See [background admission](background-admission.md) for the interactive queue bounds and pause controls. The implementation lives in [provider setup](../../apps/server/internal/metadata/setup.go), [plugin handling](../../apps/server/internal/metadata/plugin.go) and [provider holds](../../apps/server/internal/metadata/provider_hold.go).
