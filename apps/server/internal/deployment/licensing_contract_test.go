package deployment

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestRepositoryLicensingContract(t *testing.T) {
	assertFileContains(t, "../../LICENSE", "GNU AFFERO GENERAL PUBLIC LICENSE")
	assertFileContains(t, "../../LICENSE", "Version 3, 19 November 2007")
	assertFileContains(t, "../../LICENSE", "How to Apply These Terms to Your New Programs")
	assertFileContains(t, "../../LICENSES/Apache-2.0.txt", "Apache License")
	assertFileContains(t, "../../sdk/typescript/LICENSE", "Apache License")
	assertFileContains(t, "../../LICENSES/CC0-1.0.txt", "CC0 1.0 Universal")
	assertFileContains(t, "../../LICENSES/CC-BY-4.0.txt", "Attribution 4.0 International")

	policy, err := os.ReadFile("../../LICENSING.md")
	if err != nil {
		t.Fatalf("read licensing policy: %v", err)
	}
	for _, required := range []string{
		"Core server | `AGPL-3.0-only`",
		"`api/**` | `Apache-2.0`",
		"`sdk/**` | `Apache-2.0`",
		"`examples/extensions/**` | `Apache-2.0`",
		"`demo/corpus/**` (project-made fixtures and captions) | `CC0-1.0`",
		"`demo/corpus/media/flat/Big_Buck_Bunny_720p_30s.mp4` | `CC-BY-3.0`",
		"`docs/**` | `CC-BY-4.0`",
		"Third-party and generated dependencies",
	} {
		if !strings.Contains(string(policy), required) {
			t.Errorf("licensing policy is missing %q", required)
		}
	}
}

func TestPublishedLicenseMetadataMatchesPolicy(t *testing.T) {
	openAPI, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("read OpenAPI contract: %v", err)
	}
	if !strings.Contains(string(openAPI), "identifier: Apache-2.0") {
		t.Fatal("OpenAPI contract must advertise its Apache-2.0 license")
	}

	packageJSON, err := os.ReadFile("../../sdk/typescript/package.json")
	if err != nil {
		t.Fatalf("read SDK package metadata: %v", err)
	}
	var packageMetadata struct {
		License string `json:"license"`
	}
	if err := json.Unmarshal(packageJSON, &packageMetadata); err != nil {
		t.Fatalf("decode SDK package metadata: %v", err)
	}
	if packageMetadata.License != "Apache-2.0" {
		t.Fatalf("SDK license = %q, want Apache-2.0", packageMetadata.License)
	}

	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	contents := string(dockerfile)
	for _, required := range []string{
		"org.opencontainers.image.licenses=\"AGPL-3.0-only AND GPL-3.0-or-later\"",
		"COPY LICENSE /usr/share/licenses/velvet-server/AGPL-3.0-only.txt",
		"COPY LICENSING.md /usr/share/licenses/velvet-server/LICENSING.md",
	} {
		if !strings.Contains(contents, required) {
			t.Errorf("container license contract is missing %q", required)
		}
	}
}

// CI's FFmpeg is the shipped runtime image's own: the TypeScript SDK's
// end-to-end run calls it through commands that run it in that image, never a
// copy on the runner or a distribution package.
func TestSDKConformanceUsesThePackagedMediaRuntime(t *testing.T) {
	contents := string(mustRead(t, "../../../../.github/workflows/ci.yml"))
	for _, required := range []string{
		`./scripts/runtime-image-media-tools.sh start velvet-runtime-base:test "$RUNNER_TEMP/media-tools"`,
		`VELVET_FFMPEG_PATH="$RUNNER_TEMP/media-tools/ffmpeg" VELVET_FFPROBE_PATH="$RUNNER_TEMP/media-tools/ffprobe"`,
		"npm --prefix sdk/typescript run check",
	} {
		if !strings.Contains(contents, required) {
			t.Errorf("SDK conformance does not use the packaged media runtime: missing %q", required)
		}
	}
	for _, forbidden := range []string{"docker cp \"$container:/opt/velvet-media/bin/", "libdav1d", "libx264-164"} {
		if strings.Contains(contents, forbidden) {
			t.Errorf("CI copies FFmpeg out or installs media libraries: found %q", forbidden)
		}
	}
	tools := string(mustRead(t, "../../scripts/runtime-image-media-tools.sh"))
	for _, required := range []string{"--entrypoint /opt/velvet-media/bin/ffmpeg", `/opt/velvet-media/bin/$tool "\$@"`} {
		if !strings.Contains(tools, required) {
			t.Errorf("the media tools do not run the image's own FFmpeg: missing %q", required)
		}
	}
}

// The Stash parity goldens, and every test that needs FFmpeg, run inside the
// shipped runtime image, so they prove parity on the FFmpeg and libraries
// production decodes with. The image has no shell: binaries run as the
// entrypoint, logs and the guard stay outside, and the tests' #!/bin/sh
// stand-ins get a static busybox mounted for them alone, last on PATH.
func TestStashParityGoldensRunInTheShippedRuntimeImage(t *testing.T) {
	contents := string(mustRead(t, "../../../../.github/workflows/ci.yml"))
	for _, required := range []string{
		"target: runtime-base\n          build-args: BUNDLED_PLUGINS=optional\n          tags: velvet-runtime-base:test",
		`docker load --input "$RUNNER_TEMP/server-images/server-images.tar"`,
		`docker load --input "$RUNNER_TEMP/server-runtime/server-runtime.tar"`,
		"docker run --rm --entrypoint /opt/velvet-media/bin/ffmpeg velvet-runtime-base:test -hide_banner -version",
		"IN_IMAGE: ./scripts/test-in-runtime-image.sh velvet-runtime-base:test",
		"$IN_IMAGE -count=1 -v ./internal/stashparity ./internal/fingerprint",
		"$IN_IMAGE -count=1 -run '^TestStashPHashCompatibilityFixture$' -v ./internal/generatedassets",
		`node scripts/check-parity-goldens.mjs "$RUNNER_TEMP/parity-goldens.log" internal/stashparity/testdata/manifest.json`,
		// server-tests' shards: the named packages alone, and their complement.
		"shard: [storage, playback, rest]",
		"storage) $IN_IMAGE ./internal/storage ;;",
		"playback) $IN_IMAGE ./internal/playback ;;",
		"$IN_IMAGE $(go list ./... | grep -v -E '/internal/(deployment|storage|playback)$')",
	} {
		if !strings.Contains(contents, required) {
			t.Errorf("the tests do not run in the shipped runtime image: missing %q", required)
		}
	}
	runner := string(mustRead(t, "../../scripts/test-in-runtime-image.sh"))
	for _, required := range []string{`--workdir "$directory" --entrypoint "/tests/`, "go tool test2json",
		"type=bind,src=$shell_source/busybox,dst=/bin/sh,readonly",
		"--env PATH=/opt/velvet-media/bin:/tests-go/bin:/usr/local/bin:/usr/bin:/bin:/tests-shell"} {
		if !strings.Contains(runner, required) {
			t.Errorf("the runtime image runner is missing %q", required)
		}
	}
	if strings.Contains(runner, "sh -c") {
		t.Error("the runtime image runner runs a shell inside the image")
	}
	guard := string(mustRead(t, "../../scripts/check-parity-goldens.mjs"))
	for _, golden := range []string{"TestComputeCheapMatchesStashOnEveryFixture", "TestStoredFingerprintsMatchStash",
		"TestScannerRefusesFilesStashCannotOSHash", "TestStashPHashCompatibilityFixture",
		"TestOpenSubtitlesHashMatchesStashV0311BoundaryVectors", "TestComputeCheapMatchesStashV0311BoundaryVectors"} {
		if !strings.Contains(guard, "'"+golden+"'") && !strings.Contains(guard, golden+":") {
			t.Errorf("the parity guard does not require %s", golden)
		}
	}
}

func TestRootlessConformanceAvoidsPrivilegedSystemdCgroups(t *testing.T) {
	workflow, err := os.ReadFile("../../../../.github/workflows/release-container.yml")
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	if !strings.Contains(string(workflow), `"exec-opts": ["native.cgroupdriver=cgroupfs"]`) {
		t.Fatal("rootless conformance must use the unprivileged cgroupfs driver")
	}
}

func TestOfflineConformanceValidatesTraceContentInsteadOfTracerExitStatus(t *testing.T) {
	script, err := os.ReadFile("../../scripts/run-offline-release-conformance.sh")
	if err != nil {
		t.Fatalf("read offline conformance script: %v", err)
	}
	if count := strings.Count(string(script), `./scripts/egress-trace.sh stop "$trace_container"`); count < 2 {
		t.Fatalf("offline conformance stops its tracer %d times, want cleanup and normal shutdown", count)
	}
	if !strings.Contains(string(script), `./scripts/assert-offline-egress-trace.sh`) {
		t.Fatal("offline conformance must retain its hard trace-content validation")
	}
	// The tracer's exit status is not the verdict; stop ignores it.
	tracer := string(mustRead(t, "../../scripts/egress-trace.sh"))
	if !strings.Contains(tracer, `docker wait "$2" >/dev/null 2>&1 || true`) {
		t.Fatal("egress-trace.sh stop must not fail on strace's teardown status")
	}
}

// The egress trace needs ptrace into the server, and nothing more: a sidecar
// joins only that container's process namespace, with only CAP_SYS_PTRACE and
// no network, after proving PID 1 there is the server's supervisor. The
// release job container, which holds the plugins key, gets no privileges.
func TestEgressTraceRunsInANarrowSidecar(t *testing.T) {
	tracer := string(mustRead(t, "../../scripts/egress-trace.sh"))
	for _, required := range []string{
		`--pid "container:$server" --cap-add SYS_PTRACE --network none`,
		`*/conformance\ supervise*) ;;`,
		"-ff -e trace=network",
	} {
		if !strings.Contains(tracer, required) {
			t.Errorf("egress-trace.sh is missing %q", required)
		}
	}
	for _, forbidden := range []string{"--privileged", "--pid=host", "seccomp=unconfined"} {
		if strings.Contains(tracer, forbidden) {
			t.Errorf("egress-trace.sh widens the sidecar with %q", forbidden)
		}
	}
	workflow := string(mustRead(t, "../../../../.github/workflows/release-container.yml"))
	for _, forbidden := range []string{"--pid=host", "SYS_PTRACE", "seccomp=unconfined", "apparmor=unconfined"} {
		if strings.Contains(workflow, forbidden) {
			t.Errorf("the release workflow's job container is privileged: %q", forbidden)
		}
	}
}

func assertFileContains(t *testing.T, path string, expected string) {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !strings.Contains(string(payload), expected) {
		t.Fatalf("%s does not contain %q", path, expected)
	}
}
