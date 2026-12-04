package deployment

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Only a v* tag publishes, and only once every architecture's container leg (proofs, Stash parity
// goldens, vulnerability gate) and the rootless proof passed. What is pushed is the scanned archives,
// checked against the sums the gate wrote after it passed; latest moves only for a release without a
// pre-release part; the job alone may write, with the workflow's own token.
func TestReleasePublishesOnlyTheScannedImagesOfBothArchitectures(t *testing.T) {
	var workflow struct {
		Permissions map[string]string `yaml:"permissions"`
		Jobs        map[string]struct {
			If          string            `yaml:"if"`
			Needs       []string          `yaml:"needs"`
			Permissions map[string]string `yaml:"permissions"`
			Env         map[string]string `yaml:"env"`
			Strategy    struct {
				Matrix struct {
					Runner []string `yaml:"runner"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
			Steps []releaseStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(mustRead(t, "../../../../.github/workflows/release-container.yml"), &workflow); err != nil {
		t.Fatal(err)
	}
	if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
		t.Errorf("workflow permissions = %v, want contents: read only", workflow.Permissions)
	}
	container := workflow.Jobs["container"]
	if got := strings.Join(container.Strategy.Matrix.Runner, ","); got != "ubuntu-latest,ubuntu-24.04-arm" {
		t.Errorf("container job runners = %q, want one native runner per architecture", got)
	}
	gate := ""
	for _, step := range container.Steps {
		if strings.Contains(step.Run, "scan-images.sh --archives") {
			gate = step.Run
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(gate), `cp "$RUNNER_TEMP/velvet-release-oci.sha256" "$RUNNER_TEMP/velvet-release-scanned.sha256"`) {
		t.Error("the vulnerability gate does not write the scanned sums once it passed")
	}

	publish, found := workflow.Jobs["publish"]
	if !found {
		t.Fatal("no publish job")
	}
	if publish.If != "github.event_name == 'push' && startsWith(github.ref, 'refs/tags/v')" {
		t.Errorf("publish runs on %q, want v* tag pushes only", publish.If)
	}
	if strings.Join(publish.Needs, ",") != "container,rootless" {
		t.Errorf("publish needs %v, want every proof job", publish.Needs)
	}
	if len(publish.Permissions) != 2 || publish.Permissions["contents"] != "write" || publish.Permissions["packages"] != "write" {
		t.Errorf("publish permissions = %v, want contents and packages write", publish.Permissions)
	}
	if publish.Env["PRERELEASE"] != "${{ contains(github.ref_name, '-') }}" {
		t.Errorf("PRERELEASE = %q", publish.Env["PRERELEASE"])
	}
	all := ""
	for _, step := range publish.Steps {
		all += step.Run + "\n"
		for _, value := range step.With {
			all += value + "\n"
		}
	}
	for _, required := range []string{
		"sha256sum --check --strict velvet-release-scanned.sha256",
		`skopeo copy --all --preserve-digests`,
		`"oci-archive:$archive"`,
		`sh scripts/release/channel-tags.sh "$RELEASE_VERSION"`,
		`for channel in $CHANNEL_TAGS; do tags+=(--tag "$repository:$channel"); done`,
		`flags+=(--prerelease --latest=false)`,
		"gh release create \"$RELEASE_VERSION\" --repo \"$GITHUB_REPOSITORY\"",
		`git fetch --force origin "refs/tags/${RELEASE_VERSION}:refs/tags/${RELEASE_VERSION}"`,
		`upgrade_notes=$(sh scripts/release/upgrade-notes.sh "$RELEASE_VERSION")`,
		`oci-archive.sh" sbom`,
		"sha256sum -- * >",
	} {
		if !strings.Contains(all, required) {
			t.Errorf("the publish job is missing %q", required)
		}
	}
	if strings.Contains(all, `$repository:latest`) {
		t.Error("the publish job tags latest itself; channel-tags.sh decides the moving tags")
	}
	for _, forbidden := range []string{"build-push-action", "docker build ", "docker buildx build", "secrets."} {
		if strings.Contains(all, forbidden) {
			t.Errorf("the publish job rebuilds or uses a stored secret: %q", forbidden)
		}
	}
}

// The rootless proof boots the amd64 leg's offline bundle, a release asset, checked against its
// sums: it builds no server image of its own and so holds no plugins token.
func TestRootlessProofLoadsTheReleasedAmd64Bundle(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Needs []string      `yaml:"needs"`
			Steps []releaseStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(mustRead(t, "../../../../.github/workflows/release-container.yml"), &workflow); err != nil {
		t.Fatal(err)
	}
	rootless, found := workflow.Jobs["rootless"]
	if !found {
		t.Fatal("no rootless job")
	}
	if strings.Join(rootless.Needs, ",") != "container" {
		t.Errorf("rootless needs %v, want the container legs whose bundle it loads", rootless.Needs)
	}
	all := ""
	for _, step := range rootless.Steps {
		all += step.Uses + "\n" + step.Run + "\n"
		for _, value := range step.With {
			all += value + "\n"
		}
	}
	for _, required := range []string{
		"velvet-offline-${{ env.RELEASE_VERSION }}-X64",
		`(cd "$bundle" && sha256sum --check --strict SHA256SUMS)`,
		`docker load --input "$bundle/images.tar"`,
		`grep -qx "VELVET_SERVER_IMAGE=velvet-server:${RELEASE_VERSION}" "$bundle/images.env"`,
	} {
		if !strings.Contains(all, required) {
			t.Errorf("the rootless job is missing %q", required)
		}
	}
	for _, forbidden := range []string{"build-push-action", "docker build", "docker buildx build", "velvet-plugins", "secrets."} {
		if strings.Contains(all, forbidden) {
			t.Errorf("the rootless job rebuilds the server or holds the plugins token: %q", forbidden)
		}
	}
}
