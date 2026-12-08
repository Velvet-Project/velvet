#!/bin/sh
set -eu

repository_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
first=$(mktemp -d)
second=$(mktemp -d)
trap 'rm -rf "$first" "$second"' EXIT

"$repository_root/scripts/generate-native-sdks.sh" "$first"
"$repository_root/scripts/generate-native-sdks.sh" "$second"
diff -ru "$first" "$second"

cp "$repository_root/sdk/fixtures/swift/Package.swift" "$first/swift/Package.swift"
mkdir -p "$first/swift/Tests/VelvetServerSDKFixtureTests"
cp "$repository_root/sdk/fixtures/swift/OfflineDownloadsFixtureTests.swift" "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/offline-download.json" "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/AccountSyncOutboxFixtureTests.swift" "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/OfflineAuthorizationFixtureTests.swift" "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/offline-authorization.json" "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/OfflineCacheFixtureTests.swift" "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/offline-cache-policy.json" "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/ReleaseFollowingFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/CatalogSearchFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/OIDCClientsFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/CanonicalSceneFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/RelationalEntityGraphTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/MetadataComparisonFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/DedupeCandidateFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/OperationalJobFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/AssistedPreviewFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/PresentationPolicyFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/canonical-scene.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/metadata-comparison.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/dedupe-candidate.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/operational-job.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/assisted-preview.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/presentation-policy-cases.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/sdk/fixtures/swift/HomeFeedFixtureTests.swift" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/home-feed-cases.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/account-pin-cases.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
cp "$repository_root/api/fixtures/clear-generation-cases.json" \
  "$first/swift/Tests/VelvetServerSDKFixtureTests/"
swift test --package-path "$first/swift"

mkdir -p "$first/kotlin/src/test/kotlin/app/velvet/sdk" "$first/kotlin/src/test/resources"
cp "$repository_root/sdk/fixtures/kotlin/OfflineDownloadsFixtureTest.kt" "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/CatalogSearchFixtureTest.kt" "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/OIDCClientsFixtureTest.kt" "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/api/fixtures/offline-download.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/sdk/fixtures/kotlin/AccountSyncOutboxFixtureTest.kt" "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/AccountSyncWireFixtureTest.kt" "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/OfflineAuthorizationFixtureTest.kt" "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/api/fixtures/offline-authorization.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/sdk/fixtures/kotlin/OfflineCacheFixtureTest.kt" "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/api/fixtures/offline-cache-policy.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/sdk/fixtures/kotlin/ReleaseFollowingFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/CanonicalSceneFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/RelationalEntityGraphTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/MetadataComparisonFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/DedupeCandidateFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/OperationalJobFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/AssistedPreviewFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/sdk/fixtures/kotlin/PresentationPolicyFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/api/fixtures/canonical-scene.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/api/fixtures/metadata-comparison.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/api/fixtures/dedupe-candidate.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/api/fixtures/operational-job.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/api/fixtures/assisted-preview.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/api/fixtures/presentation-policy-cases.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/sdk/fixtures/kotlin/HomeFeedFixtureTest.kt" \
  "$first/kotlin/src/test/kotlin/app/velvet/sdk/"
cp "$repository_root/api/fixtures/home-feed-cases.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/api/fixtures/account-pin-cases.json" "$first/kotlin/src/test/resources/"
cp "$repository_root/api/fixtures/clear-generation-cases.json" "$first/kotlin/src/test/resources/"
sh "$first/kotlin/gradlew" --no-daemon -p "$first/kotlin" test

# Emit fixture counts before the temporary SDK trees are removed.
node --input-type=module - "$first/kotlin/build/test-results/test" <<'NODE'
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
const totals = { tests: 0, failures: 0, errors: 0, skipped: 0 };
for (const file of readdirSync(process.argv[2]).filter((name) => name.endsWith('.xml'))) {
  const suite = readFileSync(join(process.argv[2], file), 'utf8').match(/<testsuite\b[^>]*>/)?.[0];
  if (!suite) throw new Error(`Missing test suite in ${file}`);
  for (const name of Object.keys(totals)) {
    totals[name] += Number(suite.match(new RegExp(`${name}="(\\d+)"`))?.[1] ?? 0);
  }
}
console.log('Kotlin SDK fixture results:', JSON.stringify(totals));
NODE
