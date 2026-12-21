.PHONY: check check-container monorepo-check workflow-lint ci-filter-check deps-report-check release-tags-check deps-report scan-images server-check web-check sdk-sync scan-baseline

monorepo-check:
	node scripts/verify-monorepo.mjs

# actionlint on every GitHub workflow, pinned, in a Debian container.
workflow-lint:
	sh scripts/workflow-lint.sh

# Path filter and contribution checks. The latter use only synthetic records.
ci-filter-check:
	node --test scripts/ci/ scripts/cla/

# The deps-report formatter, that its Renovate run stays local, lookup-only and token-free, the
# release gate's wiring, and that the third-party image list matches what the releases reference.
deps-report-check:
	node --test scripts/deps/

# Which moving image tags (latest, beta) a release tag gets.
release-tags-check:
	node --test scripts/release/

# Outdated dependencies and stale image digests, report only (docs/ci.md):
# .tmp/deps-report/deps-report.md. Renovate in a pinned container; no token, no remote writes.
deps-report:
	sh scripts/deps/report.sh

# The release vulnerability gate (docs/ci.md): fixable HIGH and CRITICAL vulnerabilities in the
# server and Web images, the apps' lockfiles or the third-party images the releases ship
# (scripts/deps/third-party-images.txt) fail it, and so does an exception it does not accept.
# IMAGES="<server-image> <web-image>", "--archives <server.tar> <web.tar>", "--rootfs <dir>" or
# "--third-party"; by default the images deploy/compose/build-local-images.sh tags for HEAD (it runs
# this after building).
scan-images:
	sh scripts/deps/scan-images.sh $(IMAGES)

server-check:
	$(MAKE) -C apps/server check

web-check:
	npm --prefix apps/web test
	npm --prefix apps/web run build
	npm --prefix apps/web run lint

# Scan and fingerprint timing baseline; pass harness flags with ARGS="...".
scan-baseline:
	sh scripts/perf/scan-baseline.sh $(ARGS)

sdk-sync:
	npm --prefix apps/server/sdk/typescript run generate
	npm --prefix apps/web run velvet-sdk:sync

check: monorepo-check workflow-lint ci-filter-check deps-report-check release-tags-check sdk-sync
	git diff --exit-code -- apps/server/sdk/typescript/src/generated apps/web/src/platform/velvet/generated apps/web/src/platform/velvet/presentationPolicy.ts apps/web/src/platform/velvet/nameMatchKey.ts apps/web/src/platform/velvet/nameMatchKeyFold.ts apps/web/src/platform/velvet/nameMatchKeyUnicode.ts apps/web/src/platform/velvet/fixtures/presentation-policy-cases.json apps/web/src/platform/velvet/fixtures/account-pin-cases.json apps/web/src/platform/velvet/fixtures/content-category-cases.json apps/web/src/platform/velvet/fixtures/home-feed-cases.json apps/web/src/platform/velvet/fixtures/clear-generation-cases.json apps/web/src/platform/velvet/fixtures/problem-report-redaction-cases.json apps/web/src/platform/velvet/offline
	$(MAKE) server-check
	$(MAKE) web-check

check-container:
	sh scripts/dev/check-in-container.sh
