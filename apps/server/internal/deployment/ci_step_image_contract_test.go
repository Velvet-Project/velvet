package deployment

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// debianStepImage is an image a step may run: a digest-pinned Debian image,
// or one of ours (velvet-*, built on Debian).
var debianStepImage = regexp.MustCompile(
	`^((debian:trixie-slim|node:26-trixie-slim|golang:[0-9.]+-trixie|swift:[0-9.]+-trixie|postgres:[0-9.]+-trixie)@sha256:[0-9a-f]{64}|velvet-[a-z0-9-]+(:\S+)?)$`)

// stepImageException is a non-Debian image a step may still run: why none can
// be Debian, and the only sources (repository-relative paths, matched exactly)
// allowed to name it.
type stepImageException struct {
	reason  string
	sources []string
}

// releaseImageSources are the files that ship or prove the release deployment.
var releaseImageSources = []string{".github/workflows/release-container.yml", "apps/server/scripts/create-offline-bundle.sh"}

// stepImageExceptions are matched on the name before the digest, and only in
// their own sources: the release deployment's Alpine images are not a license
// for a CI step to run Alpine.
var stepImageExceptions = map[string]stepImageException{
	"moby/buildkit:v0.35.2": {"the BuildKit engine setup-buildx-action starts; it has no Debian image, " +
		"and every build step runs in the Dockerfile's own Debian stages",
		[]string{".github/workflows/ci.yml", ".github/workflows/release-container.yml"}},
	"postgres:17-alpine": {"the release deployment's own PostgreSQL (compose.yaml); " +
		"release conformance proves that deployment as it ships", releaseImageSources},
	"valkey/valkey:8-alpine": {"the release deployment's own Valkey (compose.yaml); " +
		"release conformance proves that deployment as it ships", releaseImageSources},
	"alpine:3.25": {"the release deployment's own init image (compose.yaml); " +
		"release conformance proves that deployment as it ships, and the hardware transcode " +
		"conformance, which runs that deployment, cleans its data up with it",
		append([]string{".github/workflows/transcode-hardware-conformance.yml"}, releaseImageSources...)},
}

var (
	pinnedImage = regexp.MustCompile(`(?:[a-z0-9][a-z0-9.-]*/)*[a-z0-9][a-z0-9._-]*:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}`)
	runCommand  = regexp.MustCompile(`docker (?:run|pull)\b[^\n]*`)
	imageToken  = regexp.MustCompile(`^(?:[a-z0-9.-]+/)*[a-z][a-z0-9._-]*:[A-Za-z0-9._-]+(?:@sha256:[0-9a-f]{64})?$`)
	// An image held in a variable, pinned or not: a YAML or shell assignment to
	// a name containing "image" (IMAGE: x, image=x), or a shell default
	// (${IMAGE:-x}). `docker run "$IMAGE"` then runs whatever was assigned.
	imageAssignment = regexp.MustCompile(`(?im)^[ \t]*(?:export[ \t]+)?[a-z0-9_]*image[a-z0-9_]*[ \t]*[:=][ \t]*["']?([^\s"'$]+)`)
	imageDefault    = regexp.MustCompile(`(?i)\$\{[a-z0-9_]*image[a-z0-9_]*:-["']?([^}"'\s]+)`)
)

func stepImageExcepted(source, image string) bool {
	exception, ok := stepImageExceptions[strings.SplitN(image, "@", 2)[0]]
	if !ok || !strings.Contains(image, "@sha256:") {
		return false
	}
	for _, allowed := range exception.sources {
		if source == allowed {
			return true
		}
	}
	return false
}

// Every image a step runs is Debian, not only the job containers: a step
// that `docker run`s Trivy's Alpine image breaks the project rule as surely as
// an Alpine job container. Checked in the workflows (run steps, env, action
// inputs) and in the scripts they call; only stepImageExceptions may differ.
func TestStepsRunOnlyDebianImages(t *testing.T) {
	sources := map[string]string{}
	for _, workflow := range []string{"ci.yml", "perf.yml", "native-sdk.yml", "release-container.yml", "transcode-hardware-conformance.yml"} {
		sources[".github/workflows/"+workflow] = string(mustRead(t, "../../../../.github/workflows/"+workflow))
	}
	repository, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"apps/server/scripts/*.sh", "scripts/*.sh", "scripts/perf/*.sh"} {
		paths, err := filepath.Glob(filepath.Join(repository, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			payload, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(repository, path)
			if err != nil {
				t.Fatal(err)
			}
			// Keyed by repository-relative path, which the exceptions' sources name exactly.
			sources[filepath.ToSlash(relative)] = string(payload)
		}
	}
	for _, problem := range stepImageProblems(sources) {
		t.Error(problem)
	}
}

func TestStepImageContractCatchesNonDebianImages(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("c", 64)
	for name, test := range map[string]struct {
		source   string
		problems int
	}{
		"a pinned Debian image":                 {"docker run --rm debian:trixie-slim" + digest + " true", 0},
		"one of our images":                     {"docker run --rm velvet-server:test", 0},
		"Trivy's Alpine image in a step":        {"docker run --rm --volume /x:/x aquasec/trivy:0.69.3" + digest + " image x", 1},
		"an unpinned Alpine image":              {"docker run --rm alpine:3 true", 1},
		"a pull of an Ubuntu image":             {"docker pull ubuntu:24.04", 1},
		"a pinned image in env":                 {"  IMAGE: ubuntu:24.04" + digest, 1},
		"an unpinned Debian image":              {"docker run --rm debian:trixie-slim true", 1},
		"a variable, not an image":              {`docker run --rm "$image" true`, 0},
		"a mount, port and URL on a run":        {"docker run --mount type=bind,src=a,dst=b -p 127.0.0.1::5432 velvet-server:x http://127.0.0.1:8080/readyz", 0},
		"a network mode on a run":               {"docker run --network container:velvet-direct-host velvet-server:x", 0},
		"a default in a script":                 {"image=${IMAGE:-postgres:18.7-trixie" + digest + "}", 0},
		"an Alpine default in a script":         {"image=${IMAGE:-postgres:18.7-alpine" + digest + "}", 1},
		"an unpinned image in env":              {"  IMAGE: ubuntu:24.04\n  run: docker run \"$IMAGE\" true", 1},
		"an unpinned default in a script":       {"image=${VELVET_TEST_POSTGRES_IMAGE:-postgres:18.7-trixie}", 1},
		"an unpinned assignment":                {"export trace_image=alpine:3", 1},
		"an excepted image outside its sources": {"  run: docker run --rm alpine:3.25" + digest + " sh -c make", 1},
	} {
		if got := stepImageProblems(map[string]string{"test": test.source}); len(got) != test.problems {
			t.Errorf("%s: %d problems %q, want %d", name, len(got), got, test.problems)
		}
	}
}

// The release deployment's Alpine images are excepted only where that
// deployment is shipped or proved, never in an ordinary CI step.
func TestStepImageExceptionsHoldOnlyInTheirOwnSources(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("c", 64)
	valkey := "  VELVET_VALKEY_IMAGE: valkey/valkey:8-alpine" + digest
	for source, want := range map[string]int{
		".github/workflows/release-container.yml":      0,
		"apps/server/scripts/create-offline-bundle.sh": 0,
		".github/workflows/ci.yml":                     1,
		"scripts/perf/other-bench.sh":                  1,
		// Exact paths, not suffixes: another file ending in an allowed source's name is not it.
		"other/apps/server/scripts/create-offline-bundle.sh": 1,
		"scripts/create-offline-bundle.sh":                   1,
	} {
		if got := stepImageProblems(map[string]string{source: valkey}); len(got) != want {
			t.Errorf("%s: %d problems %q, want %d", source, len(got), got, want)
		}
	}
	buildkit := "driver-opts: image=moby/buildkit:v0.35.2" + digest
	if got := stepImageProblems(map[string]string{".github/workflows/perf.yml": buildkit}); len(got) != 1 {
		t.Errorf("BuildKit outside its sources: %d problems %q, want 1", len(got), got)
	}
}

func stepImageProblems(sources map[string]string) []string {
	var problems []string
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		text := strings.ReplaceAll(withoutComments(sources[name]), "\\\n", " ")
		images := map[string]bool{}
		for _, image := range pinnedImage.FindAllString(text, -1) {
			images[image] = true
		}
		for _, command := range runCommand.FindAllString(text, -1) {
			for _, token := range strings.Fields(command) {
				token = strings.Trim(token, `"'`)
				// container:<name> is a network or PID mode, not an image.
				if imageToken.MatchString(token) && !strings.Contains(token, "=") && !strings.HasPrefix(token, "container:") {
					images[token] = true
				}
			}
		}
		for _, pattern := range []*regexp.Regexp{imageAssignment, imageDefault} {
			for _, match := range pattern.FindAllStringSubmatch(text, -1) {
				if imageToken.MatchString(match[1]) {
					images[match[1]] = true
				}
			}
		}
		for image := range images {
			if debianStepImage.MatchString(image) {
				continue
			}
			if stepImageExcepted(name, image) {
				continue
			}
			problems = append(problems, fmt.Sprintf("%s runs a non-Debian or unpinned image: %s", name, image))
		}
	}
	sort.Strings(problems)
	return problems
}
