package deployment

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// dockerfileStage is the text of the Dockerfile stage named name, from its
// FROM line up to the next FROM.
func dockerfileStage(t *testing.T, dockerfile, name string) (from, body string) {
	t.Helper()
	for _, stage := range strings.Split(dockerfile, "\nFROM ")[1:] {
		header, rest, _ := strings.Cut(stage, "\n")
		if strings.HasSuffix(header, " AS "+name) {
			return strings.TrimSuffix(header, " AS "+name), rest
		}
	}
	t.Fatalf("the Dockerfile has no %s stage", name)
	return "", ""
}

// The shipped server image is distroless: velvet-base (distroless Debian 13 with the media
// runtime), pinned by tag and digest, plus the server's static binaries, and no shell, package
// manager or coreutils. Nothing runs in the image while it is built: a Debian stage checks its root
// filesystem from outside, every ELF file the Velvet binaries included, and the image copies that
// stage's output, so the checks cannot be skipped.
func TestServerImageIsDistrolessAndChecked(t *testing.T) {
	dockerfile := string(mustRead(t, "../../Dockerfile"))
	base, _ := dockerfileStage(t, dockerfile, "velvet-base")
	if !regexp.MustCompile(`^ghcr\.io/velvet-project/velvet-base:[A-Za-z0-9_][A-Za-z0-9._-]*@sha256:[0-9a-f]{64}$`).MatchString(base) {
		t.Errorf("velvet-base is %q, want ghcr.io/velvet-project/velvet-base pinned by tag and digest", base)
	}
	// The base is listed with the images the release gate scans, at the same pin.
	if !strings.Contains(string(mustRead(t, "../../../../scripts/deps/third-party-images.txt")), base+" ") {
		t.Errorf("scripts/deps/third-party-images.txt does not list %s", base)
	}
	debian := "debian:trixie-slim@sha256:a29215f6a35e51e22adffa17f89e9d2ef06214e64a2bad10d765c46aea49f11f"
	for stage, want := range map[string]string{
		"runtime-rootfs": "velvet-base",
		"runtime-check":  debian,
		"runtime-base":   "runtime-rootfs",
		"demo":           "runtime-base",
		"production":     "runtime-base",
	} {
		if from, _ := dockerfileStage(t, dockerfile, stage); from != want {
			t.Errorf("stage %s is FROM %s, want %s", stage, from, want)
		}
	}
	// The media stack is built in velvet-base, never here.
	for _, forbidden := range []string{"AS media", "AS intel-media", "AS runtime-os", "AS runtime-libraries", "gcr.io/distroless/", "FFmpeg-Builds/releases"} {
		if strings.Contains(dockerfile, forbidden) {
			t.Errorf("the Dockerfile still holds %q, which velvet-base builds", forbidden)
		}
	}
	// No stage on the distroless base runs anything: it has no shell to run it.
	for _, stage := range []string{"runtime-rootfs", "runtime-base", "demo", "production"} {
		_, body := dockerfileStage(t, dockerfile, stage)
		if regexp.MustCompile(`(?m)^RUN `).MatchString(body) {
			t.Errorf("stage %s runs a command, but the distroless image has no shell", stage)
		}
	}
	_, rootfsStage := dockerfileStage(t, dockerfile, "runtime-rootfs")
	_, check := dockerfileStage(t, dockerfile, "runtime-check")
	_, runtimeBase := dockerfileStage(t, dockerfile, "runtime-base")
	for _, fragment := range []struct{ stage, body, text string }{
		{"runtime-rootfs", rootfsStage, "COPY --link --from=build /out/velvet-server /velvet-server"},
		{"runtime-rootfs", rootfsStage, "COPY --chown=65532:65532 --from=build /data /data"},
		// Bind-mounted read-only, so the checked rootfs is the one the image ships.
		{"runtime-check", check, "RUN --mount=type=bind,from=runtime-rootfs,target=/rootfs"},
		{"runtime-check", check, "check-rootfs /rootfs /out"},
		// The base's FFmpeg is the one this server expects, and runs as the image's user.
		{"runtime-check", check, "COPY internal/buildinfo/ffmpeg.lock.json /tmp/ffmpeg.lock.json"},
		{"runtime-check", check, `jq -S "$pins" /rootfs/usr/share/velvet/ffmpeg.lock.json > /tmp/base.json`},
		{"runtime-check", check, "cmp -s /tmp/expected.json /tmp/base.json || {"},
		{"runtime-check", check, "/usr/bin/nice -n 19 /usr/bin/ionice -c 3 -t /opt/velvet-media/bin/ffmpeg"},
		{"runtime-check", check, "install -m 0644 /tmp/ffmpeg.lock.json /out/usr/share/velvet/ffmpeg.lock.json"},
		{"runtime-base", runtimeBase, "COPY --from=runtime-check /out/ /"},
		{"runtime-base", runtimeBase, "USER 65532:65532"},
		{"runtime-base", runtimeBase, `CMD ["/velvet-server", "healthcheck", "http://127.0.0.1:8080/readyz"]`},
	} {
		if !strings.Contains(fragment.body, fragment.text) {
			t.Errorf("stage %s is missing %q", fragment.stage, fragment.text)
		}
	}

	script := string(mustRead(t, "../../scripts/check-rootfs.sh"))
	for _, required := range []string{
		// The closure: the image's own dynamic linker on every ELF file in it.
		`listing=$(chroot "$rootfs" "/$loader" --list "$path" 2>&1) || status=$?`,
		`0:*"not found"* | 0:*"cannot open"* | 0:*"error while loading"* | [1-9]*)`,
		`[ "$checked" -gt 0 ] || { echo "$0: no dynamic ELF file was checked" >&2; exit 1; }`,
		`for binary in velvet-server velvet-performer-identity velvet-scene-match-transfer; do`,
		// What the image redistributes carries its notice and its record.
		`[ -f "$rootfs/usr/share/doc/$package/copyright" ]`,
		`[ -f "$rootfs/var/lib/dpkg/status.d/$package" ]`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("check-rootfs.sh is missing %q", required)
		}
	}
	list, _, _ := strings.Cut(script[strings.Index(script, "for forbidden in ")+len("for forbidden in "):], "; do")
	refused := strings.Fields(strings.ReplaceAll(list, "\\\n", " "))
	for _, forbidden := range []string{"bin/sh", "usr/bin/sh", "usr/bin/apt", "usr/bin/apt-get", "usr/bin/dpkg", "usr/bin/busybox"} {
		if !slices.Contains(refused, forbidden) {
			t.Errorf("check-rootfs.sh does not refuse an image holding /%s", forbidden)
		}
	}
}
