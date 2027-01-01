# CI: what runs, when, and how to spend fewer minutes

GitHub Actions minutes are limited. CI still covers the Server, the Web and the front end
fully; it only stops re-checking what a push did not change.

## Outside contributions

The [contribution guide](../CONTRIBUTING.md) explains eligibility and signing.
GitHub Actions tests this process with synthetic records. The live **Velvet /
Contributions** status comes separately from the organization's GitHub App.
It evaluates every open PR with the same head commit together. It never edits
or closes a PR. A missing or stale result needs maintainer review.

The project's Renovate bot receives a separate automation result for a single
project-authored dependency update on its own branch in this repository. The
checker verifies both the bot and the project's GitHub account IDs. Extra
authors and mixed commits need manual review. The bot never signs a CLA.

PRs opened by the project's own GitHub App also need no invitation or signature.
The branch must be in this repository and target `main`, and every commit must have the project's
GitHub account as its only author and as its committer, with no co-authors or
merges. Otherwise the check reports an error, whatever labels the PR has. An
outside contributor's work belongs in their own PR, where they can sign.
Commits are unsigned, so anyone who can act as the App or push to its branches
can bypass the agreement check. Limit that access.

PR builds check the proposed files and audit author and committer identities
on the base history. Pushes and local checks audit all of `HEAD`. Contributors
use their own identity. Run the relevant `make server-check` or `make web-check`
on contributor branches. When landing a reviewed patch, preserve attribution,
record the contributor's approved GitHub noreply identity in
[`scripts/ci/contributors.mjs`](../scripts/ci/contributors.mjs) if needed and
use the project committer. Verify the resulting history with `make monorepo-check`
before pushing. Review any additional authors, third-party material, changes of
employer and exceptions manually, even with a passing check.

For project and Renovate updates, check the project author and committer on
each commit, then fast-forward to the reviewed head after checks pass.
GitHub's squash merge can change the identities and add co-author trailers.
The history check recognizes the five existing GitHub squashes for #88–92 by
full commit ID and both identities. Future commits still require the project
committer.

### Running the contribution check

Use Node 26 in a trusted checkout on an organization-controlled host. Never run
PR code there. Keep the App key, installation token and signature database out
of Actions, source control, logs and artifacts. Provision an owner-only directory
outside the checkout (0700) as `CLA_DATA_DIR`, with restricted backups. Supply a
fresh installation token for `velvet-project-ci` as `VELVET_CLA_APP_TOKEN`. Scope
it to this repository with read access to contents, metadata, issues and PRs
and read/write access to commit statuses.

- `node scripts/cla/run.mjs --check` compares the live agreement to the reviewed
  text and reads PRs and existing signatures. It never enrolls or posts.
- `node scripts/cla/run.mjs --publish` also records new signatures and posts
  changed statuses. Run one instance at a time on a private timer and check
  the latest PR head before merging. Investigate failed runs before proceeding.
- For a pending organization signature, confirm the organization's agreement
  privately. Run `node scripts/cla/run.mjs --approve-organization ACCOUNT_ID REFERENCE`
  with the numeric GitHub ID and an opaque internal evidence reference. Run
  the check again. Never put employer evidence on the PR.

Before enabling the check, test an invited unsigned PR, the signed transition
and a new head with another author. Require the status from the expected App
after verification. For a private security fix, verify the grant privately
without linking or discussing the patch in a public PR.

## How to push

- **Batch landings.** Push a landing of several finished items at once, not each commit as it is
  made. Every push to `main` starts a CI and a Performance run; a batch costs one run where single
  commits cost one each.
- **Run `make check` locally first.** It runs most of what CI checks: the monorepo and workflow
  checks, the path filter's tests, the SDK sync, the Server's `go test` against PostgreSQL 18, and
  the Web's tests, build and lint. CI adds the container images, Stash parity and the conformance
  evidence in the runtime image, the native SDKs and the performance budgets; run those locally too
  when a change is about them (the bundle budget and `perf:react` in the CI image, for example). Run
  the touched Go packages against PostgreSQL 17 as well when a change touches storage or migrations:
  CI runs only PostgreSQL 18.
- **Never push to re-run a flake.** A push, an empty commit or "Re-run jobs" costs a run, and a re-run
  checks every area (below). Reproduce the flake locally instead, with the test constrained rather
  than the host loaded (a container with `--cpus`, `GOMAXPROCS=1`, `-count`, `-race`), fix it, and
  land the fix with the next batch.
- **A full run on demand.** Actions → CI (or Performance) → Run workflow checks every area. Use it
  after an outage, before a release, or to settle a doubt, not routinely.

## Run checks in a development container

Run `make check-container` from a checkout or linked worktree with Docker and Buildx. The target
builds a pinned Debian image, installs the lockfile dependencies, and runs `make check` with a
disposable PostgreSQL on a private container network. Generated-file checks use the live worktree.
The native SDK generation and fixtures run afterwards on the host when Swift, Java and Node are
available. The target reports when it skips them. Compose configuration checks run inside the container.
The release rollback digest integration test requires a Docker daemon and skips when the socket
is unavailable.

Go build, Go modules and npm use three shared named volumes. Each worktree gets its own volumes
for the root, Web and TypeScript SDK `node_modules`. With the macOS container runtime, the volumes
have size caps and the Go build cache is cleared before checks when it is at least 80% full.
Standard Docker uses named volumes and the Docker host's available disk space. The target prints
each cache's usage at the end of the container run. A new image build uses the selected Buildx
builder. Set `BUILDX_BUILDER` if you need a different builder with registry access.

| Environment variable | Default |
| --- | --- |
| `VELVET_DEV_CPUS` | 8 |
| `GOFLAGS` | `-p=4` |
| `VELVET_DEV_MEMORY` | 24g |
| `VELVET_DEV_GO_BUILD_SIZE` | 30G |
| `VELVET_DEV_GO_MOD_SIZE` | 10G |
| `VELVET_DEV_NPM_SIZE` | 5G |
| `VELVET_DEV_NODE_MODULES_SIZE` | 5G per directory |

Size settings apply when a volume is created. Run `sh scripts/dev/check-in-container.sh --clean`
to remove the current worktree's dependency volumes, or append the old worktree path to remove
them after deleting it. Run `sh scripts/dev/check-in-container.sh --clean-all` to clear all volumes
managed by this target, including the shared caches.

## Dependency freshness: `make deps-report`

`make deps-report` writes `.tmp/deps-report/deps-report.md` (gitignored): every outdated dependency
and stale image digest in the tracked files. It covers Dockerfiles, Compose files, npm, Go modules,
Gradle, GitHub Actions, and the digest-pinned images that scripts, workflow steps and the release
gate's third-party image list (`scripts/deps/third-party-images.txt`) name. A digest
is stale when its tag now points at a rebuilt image, usually one with base-image security fixes.
Dependencies pinned the same way in several files are one row listing every file.

It runs a pinned Renovate (`scripts/deps/renovate/package-lock.json`) in lookup-only mode against
the read-only checkout, with read-only registry lookups and no token, so GitHub Actions
dependencies are reported as not checked. Its cache volume is `velvet-dev-check-renovate` (capped at
4 GB on the Apple `container` runtime, `VELVET_DEPS_RENOVATE_CACHE_SIZE`). It fails only when
Renovate produced no report. Untracked files are not read, so commit a new manifest before checking
it.

To bump Renovate itself, change the version in `scripts/deps/renovate/package.json` and regenerate
the lockfile with `npm install --package-lock-only --ignore-scripts` in that directory.

## Release vulnerability gate: `make scan-images`

`make scan-images` fails on any fixable HIGH or CRITICAL vulnerability in the server and Web
images, in the apps' lockfiles (`go.mod`, the npm lockfiles' production dependencies), in the
third-party images the releases ship (velvet-base, the server image's base, among them), and in the
CycloneDX SBOM of the Intel media stack velvet-base builds from source, as the amd64 server image
ships it (`/usr/share/velvet/intel-media-stack.cdx.json`, scanned with `trivy sbom`; `scan-images.sh`
copies it out of the image, and the release workflow passes it as `VELVET_SCAN_INTEL_SBOM`). Trivy
has no advisories for those components yet, so each version bump also checks Intel's advisories by
hand (velvet-base's `docs/intel-media-stack.md`). It prints Trivy's table for each target. By default it scans
the images `deploy/compose/build-local-images.sh` tags for HEAD; `IMAGES="<server-image> <web-image>"`
names others. `scripts/deps/scan-images.sh` also takes `--archives <server.tar> <web.tar>` (OCI
layout or `docker image save` archives), `--rootfs <directory>` (an unpacked tree, with the
server's exceptions) and `--third-party` (the third-party images alone, say after bumping a pin:
`make scan-images IMAGES=--third-party`). Unfixed findings don't block, because there is nothing
to update to yet.

- **Third-party images.** `scripts/deps/third-party-images.txt` lists every image the releases
  run beside ours, as `name:tag@sha256:<index digest>`: PostgreSQL, Valkey, the Debian data-init
  helper, the Valkey in the Web's development Compose file, and velvet-base, which ships inside
  the server image (its `FROM` in `apps/server/Dockerfile`; exceptions in
  `trivyignore/ghcr.io/velvet-project/velvet-base.yaml`). The image and archive runs scan
  each one as pinned, read by digest from its registry for `VELVET_SCAN_PLATFORM` (default
  `linux/amd64`; `build-local-images.sh` passes its target platform and the release workflow its
  runner's), each with only its own exceptions file, `scripts/deps/trivyignore/<repository>.yaml`
  (`postgres.yaml`, `valkey/valkey.yaml`, `debian.yaml`; `vulnerabilities: []` for none), which
  the gate checks like the apps' files: an exception for Postgres never hides a finding in
  Valkey or the data-init helper. A run scans the platform being built, `linux/amd64` for the current releases,
  and not the index's other architectures; `VELVET_SCAN_PLATFORM=linux/arm64 make scan-images
  IMAGES=--third-party` checks arm64. The gate reads the list itself
  (`scripts/deps/third-party-list.sh`, in `scan-images.sh` and `trivy-scan.sh`) and stops with
  exit 2 before Trivy runs when it is missing or lists nothing, or when a line (comments aside) is
  not exactly one `name:tag@sha256:<64 hex>` reference with its own exceptions file, so a
  moving tag is never scanned in place of a pin. Each line also records its image's major version
  (`# major 17`), or `# base` for velvet-base, whose tags are dates.

  What is pulled and bundled is held to the list where it happens, not only by the static check
  below: `deploy/compose/build-local-images.sh`, `apps/server/scripts/create-offline-bundle.sh` and the
  release workflow's pull steps run `scripts/deps/require-listed-images.sh` on the
  `VELVET_POSTGRES_IMAGE`, `VELVET_VALKEY_IMAGE` and `VELVET_INIT_IMAGE` they resolved, before they
  build, pull or save. Each must be exactly a listed reference in its own role (Postgres, the
  release Valkey 8, Debian slim), or the script stops with exit 2, so an override, or an old `.env`
  with a bare tag exported into the shell, cannot pull or bundle an image the gate never scanned.
  The hardware conformance workflow runs it on every third-party image `docker compose config
  --images` resolves before it starts the stack.

  `node scripts/deps/third-party-images.mjs`, run by `node --test scripts/deps/` (so by `make
  check` and CI's `monorepo` job on every push), fails unless the list is exactly the third-party
  images the release path references. It reads every Compose file in `deploy/compose/`, `apps/server/`,
  its `deploy/compose/` examples and demo, and `apps/web/docker-compose.yml`. It also reads the
  example env files the docs tell operators to copy to `.env` (which override the Compose
  defaults, so they pin the same digests), `build-local-images.sh`, `create-offline-bundle.sh`,
  every script the release workflow runs, the release workflow, and the `FROM` lines of
  `apps/server/Dockerfile` that name a published Velvet image (velvet-base). It reads each file line by
  line rather than by its YAML structure, so an image is found in any env block (workflow, job or
  step), run block, container or action input. It finds `image:` keys, image variables (named
  `*IMAGE`, `image=` options, or any variable set to something that looks like an image),
  `${VAR:-default}`, `${VAR-default}`, `${VAR:+alt}` and `${VAR+alt}` values, job containers
  (`container:` as a string or mapping), `uses: docker://` steps, any YAML value under any key
  that looks like an image (a registry path with a tag, a version tag or a digest), and what each
  `docker pull`, `docker run` and `docker create` runs, each resolved through the file's own
  variables and those of the scripts it sources. It is an early warning, not a shell parser: a
  docker invocation whose image it cannot read, or whose image a command substitution computes,
  fails it rather than passing. A Compose file a read script or workflow passes to
  `docker compose -f`, or that a read Compose file `extends`, must be read or excluded, and so
  must a sourced script; `*.example.y*ml` overlays are read at any depth. An image added, re-tagged
  or re-pinned in any of them fails it until the list matches, and so does one that is not pinned
  by digest, a reference it cannot resolve, or a tag whose major version is not the recorded one.
  So does a Compose file anywhere in the repository that it neither reads nor excludes with a
  reason, and a script the release path runs that it neither reads nor excludes. The search for
  Compose files covers everything except `.git`, `node_modules`, `refs/`, vendored trees, test
  fixtures and scratch output. `apps/web/docker-compose.plugins.example.yml`, a developer example no release ships, is
  excluded, but the checker still fails if an image in it is not pinned by digest. Not listed: our own `velvet-*` images other than velvet-base; images the operator must
  supply (`${VAR:?...}`, and the variables the checker names as operator-supplied); and the
  release job's own digest-pinned tooling (its Debian container, BuildKit, the proofs' throwaway
  PostgreSQL 18), which the checker names with the files allowed to use it and which
  `TestStepsRunOnlyDebianImages` holds to Debian. When a third-party image has a fixable finding,
  move it to the newest patch release of the same major version (PostgreSQL 17 stays 17), pinned
  by digest in the list and every file that references it. A major upgrade means changing the
  recorded major deliberately, which is a maintainer decision.
  A maintainer checks a new database image before it is deployed.

- **Where it blocks.** It gates releases and deploys, not every edit. `deploy/compose/build-local-images.sh`
  runs it after building and writes `release.env` only once it passes, so a natively built image
  that fails cannot be pinned for a deploy. The release-container workflow (tags, and pull
  requests that touch its paths) exports each image once to the OCI archive it uploads, with the
  SBOM and provenance, scans that archive and the third-party images before it pulls them for the
  proofs and the offline bundle, and checks the archive's SHA-256 again before the upload. The image it loads for the conformance proofs and the offline bundle is the same build
  (`scripts/deps/assert-same-image.sh` proves the image configs are the same bytes). The
  direct-install archive, whose `velvet-server` is built in the job, is scanned as an unpacked tree
  before it is packed. It runs once per architecture (amd64 on `ubuntu-latest`, arm64 on
  `ubuntu-24.04-arm`, both native), each leg also running the Stash parity goldens inside its server
  image. After both legs, the rootless proof loads the amd64 leg's offline bundle (checked against
  its `SHA256SUMS`, so the server image is the released one, not a rebuild) into a rootless Docker
  daemon and boots, restarts and stops it with Compose. On a `v*` tag only, the publish job, which
  needs both legs and the rootless proof, checks each archive against the sums the gate wrote once
  it passed, pushes those archives unchanged to
  `ghcr.io/velvet-project/velvet-server` and `velvet-web` (one index per image; `latest` moves to the newest
  stable release and `beta` to the newest beta, rc or stable one, never backwards:
  `scripts/release/channel-tags.sh`) with the workflow's own token, and creates the GitHub Release
  with the bundles, archives, SBOMs and `SHA256SUMS`. When the release tag is annotated, its
  message after the first line opens the notes as an "Upgrade notes" section
  (`scripts/release/upgrade-notes.sh`); write breaking changes and the steps an administrator must
  take there. No job runs it on every push: CI's per-push
  container jobs keep their critical-only check.
- **Exceptions.** `apps/server/.trivyignore.yaml`, `apps/web/.trivyignore.yaml` and, for each
  third-party image, its own `scripts/deps/trivyignore/<repository>.yaml`. Each entry names
  one CVE or GHSA, states why it cannot be fixed yet and why it does not reach Velvet, and expires
  within 60 days. Before Trivy runs, the gate reads every one of these files as YAML, as Trivy does
  (`scripts/deps/check-trivy-ignores.sh`, running `apps/server/cmd/velvet-trivy-exceptions`; the
  rules are `apps/server/internal/trivyexceptions`, which `TestTrivyExceptionsAreNarrowAndExpire`
  also applies). It fails on an entry that has no expiry (Trivy would apply it forever), whose
  `expired_at` is not an unquoted calendar date (`YYYY-MM-DD`), that expires more than 60 days ahead,
  that has no statement, whose `id` is not exactly one CVE or GHSA, that has a path or purl pattern
  (`*`, `?`, `[`, or `{a,b}` alternatives), a purl without a version, or purls without at least one
  exact path (Trivy skips the purl constraint for a finding with no package URL). It also fails on
  any other key or section, or a shape it does not understand. From an
  entry's expiry day (UTC) the gate fails on the entry itself, even if the finding has gone, until
  someone renews it with a fresh reason or removes it.
- **Network.** Trivy fetches its vulnerability database when the cached copy is stale. If it can't,
  the gate prints `DID NOT RUN` and exits 3. It never passes a scan that did not run.
- **Where it runs.** `scripts/trivy.sh`'s pinned, checksum-verified Trivy release. Its database
  cache is the shared volume `velvet-dev-check-trivy` (capped at 4 GB on the Apple `container`
  runtime, `VELVET_TRIVY_CACHE_SIZE`). CI scans in its Debian job container
  (`VELVET_SCAN_DIRECT=1`).

When a finding is fixable, update the package, or bump the base image digest (`make deps-report`
lists the stale ones, the third-party list's included), and rebuild.

## What a push runs

Each of `ci.yml` and `perf.yml` starts with a `changes` job (`scripts/ci/changed-areas.mjs`). It
lists the files changed since that workflow's **last successful push run on `main`** (for a pull
request, since its base) and turns them into areas. Every other job runs only for its area:

| Area | Changed paths | Jobs |
| --- | --- | --- |
| server | anything under `apps/server/` | CI: `server-image`, `server-runtime`, `server-static`, `server-tests`, `server-parity`, `server-checks` |
| web | `apps/web/`, and what the Web takes from the Server: `apps/server/sdk/typescript/`, `apps/server/api/` (the spec and the shared fixtures) | CI: `web`, `web-container-security` |
| native | `apps/server/api/`, `apps/server/sdk/` except `typescript/`, `apps/server/LICENSES/`, and the five scripts the native SDK generation reads | CI: `native-sdk` |
| perf_server | Server code the Go benchmarks build (`*.go`, `internal/`, `cmd/`, `go.mod`, `go.sum`), their baseline (`apps/server/perf/`) and the PostgreSQL helper scripts | Performance: `server-allocations` |
| perf_web | the same paths as web, with the Web's own baselines under `apps/web/perf/` | Performance: `web-bundle-and-renders` |
| every area | `.github/` (a workflow change checks everything), the root `scripts/`, `deploy/`, `Makefile`, `package.json`, `.gitignore`, and **any path no rule knows** | all of them |
| none | `docs/` and the root's Markdown files | only the always-on jobs |

`workflows` (actionlint) and `monorepo` (histories, layout, and the path filter's own tests) run on
every push.

### Why nothing goes unchecked

- **Every doubt checks everything.** A manual or scheduled run, a re-run, no earlier successful run,
  a base that is not an ancestor of the commit, a git or API error, or an unknown path all check every
  area. The filter never fails closed.
- **The base is the last successful run, not the previous push.** A newer push to the same branch
  cancels the run it supersedes (`concurrency` with `cancel-in-progress`), and a run can fail; either
  way the next run still compares with the last commit that passed, so the canceled or failed
  changes are checked then. Every area of a successful run's head was either checked by that run or
  unchanged since an earlier successful run's head. A manual full run has a concurrency group of its
  own and is never canceled, so a push to `main` cannot cut it short.
- **A moved file counts on both sides.** The diff ignores rename detection (`--no-renames`), so a
  file moved out of `apps/web/` into `docs/` still checks the Web.
- **One required check per workflow that cannot be skipped into green.** `CI result` and
  `Performance result` run whatever happened (`if: always()`) and fail unless `changes` decided every
  area, every job whose area changed (and every always-on job) passed, and every other job was
  skipped. A failure, a cancellation or a misrouted condition never passes as a skip. A branch
  protection should require these two checks, not the individual jobs, which are skipped when their
  area did not change.
- **The wiring is tested.** `internal/deployment`'s `TestPathFiltersNeverDropACheckSilently` holds
  every job to a known area's condition (or the always-on list), requires `result` to need and
  verify every job under the same area, and requires the cancellation;
  `scripts/ci/changed-areas.test.mjs` (`make ci-filter-check`, and the `monorepo` job) holds the path
  rules, the base, and every fall-back to everything.

The Native SDKs workflow publishes only on a push that changes what its generator reads (its
`paths`); a started publication is never canceled, and its `paths` are held to every file the
generator reads by `internal/deployment`'s tests. Release container runs on
tags and is not filtered.

## The server image's base: velvet-base

The server image starts from `ghcr.io/velvet-project/velvet-base`, built and published from
[Velvet-Project/velvet-base](https://github.com/Velvet-Project/velvet-base): distroless Debian 13,
the pinned FFmpeg, the GPU runtimes (Intel's media stack built from source on amd64) and their
notices. No workflow here builds those layers, so a server image build only compiles Go and copies
it onto the base. `apps/server/Dockerfile` pins the base by tag and index digest, and
`scripts/deps/third-party-images.txt` lists the same pin, so the release gate scans it. The build
fails unless the base's FFmpeg lock matches `internal/buildinfo/ffmpeg.lock.json`, then checks the
final root filesystem's closure again (`apps/server/scripts/check-rootfs.sh`); the Stash parity
goldens still run in the final server image.

To move to a new base, set its tag and digest in both files in one change; CI and the release
workflow then build, check and scan on it. A local build on an unpublished base passes it as a
BuildKit named context: `--build-context velvet-base=docker-image://velvet-base:local`, or
`oci-layout://<dir>` on a `docker-container` builder (`deploy/compose/build-local-images.sh` reads
`VELVET_BASE_CONTEXT`).

## Cost

A documentation-only push runs only the always-on jobs. Storage and migration changes are also
checked locally on PostgreSQL 17, since CI runs only PostgreSQL 18.
