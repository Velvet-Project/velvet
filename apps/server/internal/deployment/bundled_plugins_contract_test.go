package deployment

import (
	"os"
	"strings"
	"testing"
)

// The upgrade migration moves TMDB and stash-box providers onto the
// first-party plugins, so a release or production image without them would
// strand those providers. The production target refuses to build without the
// bundle unless a development build opts out, and every release path passes
// the velvet-plugins checkout (an app token while that repository is
// private, the workflow's own token once it is public).
func TestReleaseAndProductionImagesBundleTheFirstPartyPlugins(t *testing.T) {
	for name, fragments := range map[string][]string{
		"../../Dockerfile": {
			"ARG BUNDLED_PLUGINS=required",
			`"app.velvetproject.metadata.tmdb"`,
			`"app.velvetproject.metadata.stashbox"`,
			"--build-arg BUNDLED_PLUGINS=optional",
		},
		"../../../../.github/workflows/release-container.yml": {
			"repository: Velvet-Project/velvet-plugins",
			"private-key: ${{ secrets.VELVET_PLUGINS_APP_PRIVATE_KEY }}",
			"permission-contents: read",
			"token: ${{ steps.plugins-token.outputs.token || github.token }}",
			"if: vars.VELVET_PLUGINS_APP_CLIENT_ID != ''",
			"ref: de88175c3e42c6df74a0d1ec308518945fc337bc",
			"PLUGINS_REF: de88175c3e42c6df74a0d1ec308518945fc337bc",
			"labels: org.velvet-project.bundled-plugins.revision=${{ env.VELVET_PLUGINS_REVISION }}",
			"build-contexts: velvet-plugins=./velvet-plugins",
			`"$container:/usr/share/velvet/plugins/."`,
			"/usr/local/share/velvet/plugins/index.json",
		},
		"../../../../deploy/compose/build-local-images.sh": {
			`VELVET_PLUGINS_REPO=${VELVET_PLUGINS_REPO:-$REPO_ROOT/../velvet-plugins}`,
			`--build-context velvet-plugins="$BUILD_ROOT/velvet-plugins"`,
		},
		"../../deploy/systemd/velvet-server.env.example": {
			"VELVET_BUNDLED_PLUGINS_DIR=/usr/local/share/velvet/plugins",
		},
	} {
		payload := mustRead(t, name)
		for _, fragment := range fragments {
			if !strings.Contains(string(payload), fragment) {
				t.Errorf("%s is missing %q", name, fragment)
			}
		}
	}
	// Each workflow build of the production target either bundles the
	// plugins or explicitly opts out as a non-release build.
	for _, name := range []string{"../../../../.github/workflows/release-container.yml",
		"../../../../.github/workflows/ci.yml", "../../../../.github/workflows/transcode-hardware-conformance.yml"} {
		for _, line := range strings.Split(string(mustRead(t, name)), "\n") {
			// A build from standard input (`docker build ... - <<`) has no
			// context, so it cannot be the production target.
			if !strings.Contains(line, "docker build ") || strings.Contains(line, "--target demo") || strings.Contains(line, "apps/web") ||
				strings.Contains(line, " - <<") {
				continue
			}
			if !strings.Contains(line, "--build-context velvet-plugins=") && !strings.Contains(line, "BUNDLED_PLUGINS=optional") {
				t.Errorf("%s builds the production image without bundling or opting out: %s", name, strings.TrimSpace(line))
			}
		}
	}
	if strings.Contains(string(mustRead(t, "../../../../.github/workflows/release-container.yml")), "BUNDLED_PLUGINS=optional") {
		t.Error("a release workflow build opts out of the bundled plugins")
	}
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	payload, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return payload
}
