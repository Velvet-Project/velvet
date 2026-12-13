# Performance baselines

Checked by the Performance workflow's `web-bundle-and-renders` job.

## Bundle budget (`bundle-baseline.json`)

`npm run build`, then `npm run perf:bundle` (`scripts/perf/bundle-budget.mjs`). Every metric is
gzip bytes (level 9) of the built JS or CSS. A metric fails when it exceeds its baseline by more
than the tolerance (1 %).

| Metric                  | What it counts                                                                                                                                                                                          |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `eager.js`, `eager.css` | The files `index.html` loads: the entry, its modulepreloads and stylesheets. Everything a visit downloads before startup runs.                                                                          |
| `shell.js`, `shell.css` | The app shell, `src/app/App.tsx` and its static imports, without the eager files. Startup downloads it alongside its own work (`preloadAppShell`) and runs it before the first render.                  |
| `lazy:<route>`          | Each route's chunk and the chunks it statically imports, without the eager and shell files.                                                                                                             |
| `total.js`              | Every JS file the build emits except the locale catalogs, plus one catalog: the largest. A visitor downloads the catalog of their own locale only, so the other ten are not code anyone loads together. |
| `total.css`             | Every CSS file the build emits.                                                                                                                                                                         |

`--update` lowers a baseline that improved and never raises one; `--update --allow-regression`
records the current value of every metric. Raise a metric only with a maintainer's approval, and
say why in the commit.

## React renders (`react-commit-baseline.json`)

`npm run perf:react` (`src/perf/__tests__/surfaces.perf.test.tsx`): React commits and component
renders per scenario, against fixture responses (`src/perf/fixtureNetwork.ts`). Renders fail when
they exceed their baseline; a scenario that requests an endpoint without a fixture fails too.

## Transfer and interaction checks

Run `node scripts/perf/check-precompression.mjs` after the production build. It verifies that
gzip and Brotli copies of text assets of at least 256 bytes decompress to the original bytes.
The Home estimate counts the entry, shell and Home static JavaScript dependencies once, using
Brotli where available. It excludes dynamic imports, media, API responses and network overhead.

`npm run perf:react -- --reporter=verbose --silent=false` checks fetch counts per fixture phase
against `request-limits.json`. The settings save must issue exactly one PATCH. Each scenario
discards pending scrubber work on teardown. React render time and test worker heap are diagnostic
only because scheduling and garbage collection vary across runners.

In browser developer tools, `performance.getEntriesByName('velvet:startup').at(-1)?.detail`
shows completed resource entries at app readiness, reported transfer bytes and heap usage where
supported. Cached or cross-origin resources may report zero bytes, and the resource timing buffer
can truncate counts. `performance.getEntriesByName('velvet:preview').at(-1)?.duration` measures
the latest preview from player setup to the first playing event, excluding pointer dwell.
These details stay in the browser.
