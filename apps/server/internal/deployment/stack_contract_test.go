package deployment

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestStackComposePassesRemoteTranscodeKeysByFile(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Services map[string]struct {
			Environment map[string]string
		}
	}
	if err := yaml.Unmarshal(payload, &config); err != nil {
		t.Fatal(err)
	}
	env := config.Services["velvet-server"].Environment
	if _, exists := env["VELVET_REMOTE_TRANSCODE_KEYS"]; exists {
		t.Error("stack passes inline remote transcode secrets into the server")
	}
	if _, exists := env["VELVET_REMOTE_TRANSCODE_KEYS_FILE"]; !exists {
		t.Error("stack does not pass the remote transcode keys file path into the server")
	}
}

func TestStackComposeIsPinnedPrivateAndReadOnly(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/compose.yaml")
	if err != nil {
		t.Fatalf("read release-candidate compose: %v", err)
	}
	compose := string(payload)
	for _, required := range []string{
		"name: velvet\n",
		`${VELVET_SERVER_IMAGE:-ghcr.io/velvet-project/velvet-server:${VELVET_VERSION:-v0.3.0-beta.3}}`,
		`${VELVET_WEB_IMAGE:-ghcr.io/velvet-project/velvet-web:${VELVET_VERSION:-v0.3.0-beta.3}}`,
		`VELVET_DEVICE_CREDENTIAL_KEY: "${VELVET_DEVICE_CREDENTIAL_KEY:-}"`,
		`VELVET_PROTOCOL_SERVICE_TOKEN: "${VELVET_PROTOCOL_SERVICE_TOKEN:-}"`,
		`VELVET_BACKUP_ENCRYPTION_KEY: "${VELVET_BACKUP_ENCRYPTION_KEY:-}"`,
		`VELVET_SERVER_URL: http://velvet-server:8080`,
		`VELVET_BOOTSTRAP_DEVICE_TOKEN_SCOPES: server:admin`,
		`VELVET_METADATA_CREDENTIAL_KEY:`,
		`VELVET_METADATA_IMAGE_IMPORTS: "true"`,
		`VELVET_PLAYBACK_RUNTIME_DIR: /data/generated/.playback-runtime`,
		`VELVET_PLAYBACK_COPY_SLOTS: "${VELVET_PLAYBACK_COPY_SLOTS:-2}"`,
		`VELVET_WRITABLE_MEDIA_ROOTS: /data/velvet`,
		`VELVET_SERVER_GATEWAY_TOKEN: ${VELVET_BOOTSTRAP_DEVICE_TOKEN`,
		`VELVET_SOURCE_BROWSE_ROOTS: /media`,
		`source: "${VELVET_MEDIA_PATH`,
		`target: /media`,
		`read_only: true`,
		`velvet-edge:`,
		`internal: true`,
		`cap_drop:`,
		`read_only: true`,
	} {
		if !strings.Contains(compose, required) {
			t.Errorf("release-candidate compose is missing %q", required)
		}
	}
	postgresBlock := composeServiceBlock(t, compose, "postgres", "valkey")
	valkeyBlock := composeServiceBlock(t, compose, "valkey", "data-init")
	serverBlock := composeServiceBlock(t, compose, "velvet-server", "velvet-web")
	// Web device tokens are TTL-less Valkey records: they must survive restarts and never be
	// chosen for eviction.
	for _, required := range []string{
		`"--appendonly", "yes"`,
		`"--maxmemory-policy", "volatile-lru"`,
		`source: "${VELVET_DATA_PATH:-./data}/valkey"`,
	} {
		if !strings.Contains(valkeyBlock, required) {
			t.Errorf("Valkey is missing durable device-token storage setting %q", required)
		}
	}
	if strings.Contains(valkeyBlock, "allkeys-") {
		t.Error("Valkey must not evict TTL-less device-token records")
	}
	webBlock := composeServiceBlock(t, compose, "velvet-web", "")
	// Runtimes that omit short-form tmpfs leave the read-only root without scratch space.
	for name, mount := range map[string]struct{ block, target, size string }{
		"Server": {serverBlock, "/run/velvet", "256m"},
		"Web":    {webBlock, "/tmp", "64m"},
	} {
		want := "type: tmpfs\n        target: " + mount.target + "\n        tmpfs: { size: " + mount.size + ", mode: 01777 }"
		if !strings.Contains(mount.block, want) || !strings.Contains(mount.block, "\n    read_only: true\n") {
			t.Errorf("%s needs a bounded scratch mount and a read-only root", name)
		}
	}
	// With VELVET_WEB_BEHIND_PROXY every direct peer is trusted as the proxy, so the default
	// compose publishes no host port for Web: the proxy reaches it over its Docker network.
	// The loopback publish is opt-in (compose.loopback.yaml).
	if strings.Contains(webBlock, "ports:") {
		t.Error("Web must publish no host port in the default compose; use compose.loopback.yaml")
	}
	// The default stack is software-only: a GPU render node is mapped only by compose.gpu.yaml.
	if strings.Contains(serverBlock, "devices:") || strings.Contains(serverBlock, "group_add:") {
		t.Error("the default compose maps a host device; GPU access belongs in compose.gpu.yaml")
	}
	if !strings.Contains(webBlock, `VELVET_PROTOCOL_SERVICE_TOKEN: "${VELVET_PROTOCOL_SERVICE_TOKEN:-}"`) {
		t.Error("Web's player adapters must get the protocol service token Core accepts")
	}
	if strings.Contains(postgresBlock, "velvet-edge") {
		t.Error("PostgreSQL must remain isolated from the edge network")
	}
	if strings.Contains(postgresBlock, "velvet-egress") || !strings.Contains(serverBlock, `networks: [velvet-private, velvet-egress]`) {
		t.Error("only Velvet Server may join the metadata-provider egress network")
	}
	if !strings.Contains(webBlock, `networks: [velvet-private, velvet-edge]`) {
		t.Error("Web must join both the private backend and edge publication networks")
	}
	for _, forbidden := range []string{"9999:9999", "VELVET_STASH_MIGRATION_BRIDGE_ENABLED: true", "network_mode: host", "pull_policy: never"} {
		if strings.Contains(compose, forbidden) {
			t.Errorf("release-candidate compose contains unsafe coexistence setting %q", forbidden)
		}
	}
}

// An unmounted disk or a mistyped path must stop Velvet, never give it an empty library: Compose refuses a missing
// data folder, and data-init makes none that holds data.
func TestStackComposeNeverCreatesADataFolder(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	compose := string(payload)
	mounts := strings.Split(compose, `source: "${VELVET_DATA_PATH:-./data}`)[1:]
	if len(mounts) != 6 {
		t.Fatalf("%d mounts of the data folder, want 6", len(mounts))
	}
	// Server mounts the whole data folder, and an empty mount point would do. This one it lacks.
	guard := `source: "${VELVET_DATA_PATH:-./data}/web"` + "\n        target: /run/velvet-data-check\n        read_only: true\n"
	if !strings.Contains(composeServiceBlock(t, compose, "velvet-server", "velvet-web"), guard) {
		t.Error("velvet-server could start on an empty mount point")
	}
	for _, mount := range mounts {
		mount, _, _ = strings.Cut(mount, "\n      - ")
		if !strings.Contains(mount, "\n        bind:\n          create_host_path: false") {
			t.Errorf("Compose could create the data folder %.40q", mount)
		}
	}
	rootless, err := os.ReadFile("../../../../deploy/compose/compose.rootless.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string]string{"compose.yaml": compose, "compose.rootless.yaml": string(rootless)} {
		if !strings.Contains(file, `test -d "/data/$$dir" ||`) || strings.Contains(file, "mkdir -p /data/postgres") || strings.Contains(file, "mkdir -p /data/valkey") {
			t.Errorf("data-init in %s makes a folder that holds data instead of refusing", name)
		}
	}
}

// compose.gpu.yaml is the optional GPU overlay: one render node and its group, for Velvet Server
// only, never the whole DRI tree or a privileged container.
func TestStackGPUOverlayMapsOnlyOneRenderNode(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/compose.gpu.yaml")
	if err != nil {
		t.Fatalf("read GPU compose overlay: %v", err)
	}
	overlay := string(payload)
	for _, required := range []string{
		`velvet-server:`,
		`"${VELVET_RENDER_DEVICE:-/dev/dri/renderD128}:/dev/dri/renderD128:rw"`,
		`"${VELVET_RENDER_GID:?`,
		"accelerators.md",
	} {
		if !strings.Contains(overlay, required) {
			t.Errorf("GPU compose overlay is missing %q", required)
		}
	}
	for _, forbidden := range []string{"/dev/dri:/dev/dri", "privileged: true", "velvet-web:", "postgres:", "cap_add", "ports:"} {
		if strings.Contains(overlay, forbidden) {
			t.Errorf("GPU compose overlay must not contain %q", forbidden)
		}
	}
}

func TestStackLoopbackOverlayPublishesOnlyWebOnLoopback(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/compose.loopback.yaml")
	if err != nil {
		t.Fatalf("read loopback compose overlay: %v", err)
	}
	overlay := string(payload)
	if !strings.Contains(overlay, `- "127.0.0.1:${VELVET_WEB_PORT:-13000}:3000"`) {
		t.Error("loopback overlay must publish Web on 127.0.0.1 only")
	}
	for _, line := range strings.Split(overlay, "\n") {
		mapping := strings.TrimSpace(line)
		if strings.HasPrefix(mapping, "- ") && !strings.HasPrefix(mapping, `- "127.0.0.1:`) {
			t.Errorf("loopback overlay publishes %q beyond 127.0.0.1", mapping)
		}
	}
	for _, forbidden := range []string{"postgres:", "valkey:", "velvet-server:", "0.0.0.0", "network_mode"} {
		if strings.Contains(overlay, forbidden) {
			t.Errorf("loopback overlay must not contain %q", forbidden)
		}
	}
}

// The proxy overlay is the generic way to put a reverse proxy in front of Web: it
// attaches Web, and only Web, to the proxy's existing Docker network, named by the operator.
func TestStackProxyOverlayAttachesOnlyWebToTheNamedNetwork(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/compose.proxy.yaml")
	if err != nil {
		t.Fatalf("read proxy compose overlay: %v", err)
	}
	overlay := string(payload)
	for _, required := range []string{
		`velvet-web:`,
		`external: true`,
		`name: ${VELVET_PROXY_NETWORK:?`,
	} {
		if !strings.Contains(overlay, required) {
			t.Errorf("proxy compose overlay is missing %q", required)
		}
	}
	for _, forbidden := range []string{"postgres:", "valkey:", "velvet-server:", "data-init:", "ipv4_address", "ports:"} {
		if strings.Contains(overlay, forbidden) {
			t.Errorf("proxy compose overlay must not contain %q", forbidden)
		}
	}
}

// renderedCompose is the part of `docker compose config` these tests read.
type renderedCompose struct {
	Services map[string]struct {
		Environment map[string]*string `json:"environment"`
		DependsOn   map[string]struct {
			Condition string `json:"condition"`
		} `json:"depends_on"`
		Networks map[string]struct {
			Address string `json:"ipv4_address"`
		} `json:"networks"`
		Ports []struct {
			HostIP    string `json:"host_ip"`
			Target    int    `json:"target"`
			Published string `json:"published"`
		} `json:"ports"`
	} `json:"services"`
	Volumes  map[string]json.RawMessage `json:"volumes"`
	Networks map[string]struct {
		External bool   `json:"external"`
		Name     string `json:"name"`
	} `json:"networks"`
}

// renderRCCompose renders the release-candidate compose with only the named files and the
// extra environment, the way an operator's COMPOSE_FILE would select them.
func renderRCCompose(t *testing.T, files []string, extra ...string) (renderedCompose, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	args := []string{"compose", "--project-directory", "../../../../deploy/compose", "--env-file", "/dev/null"}
	for _, file := range files {
		args = append(args, "-f", "../../../../deploy/compose/"+file)
	}
	args = append(args, "config", "--format", "json")
	command := exec.CommandContext(ctx, "docker", args...)
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "COMPOSE_") && !strings.HasPrefix(value, "VELVET_") {
			command.Env = append(command.Env, value)
		}
	}
	command.Env = append(command.Env,
		"VELVET_SERVER_IMAGE=velvet-server:test", "VELVET_WEB_IMAGE=velvet-web:test",
		"VELVET_MEDIA_PATH=/tmp", "VELVET_DATA_PATH=/tmp/velvet-stack-contract",
		"VELVET_POSTGRES_PASSWORD=contract-test-only",
		"VELVET_BOOTSTRAP_DEVICE_TOKEN=contract-test-only",
		"VELVET_METADATA_CREDENTIAL_KEY=contract-test-only",
		"VELVET_DEVICE_TOKEN_SECRET=contract-test-only-device-token-secret-0001",
	)
	command.Env = append(command.Env, extra...)
	var stderr strings.Builder
	command.Stderr = &stderr
	payload, err := command.Output()
	if err != nil {
		return renderedCompose{}, stderr.String(), err
	}
	var config renderedCompose
	if err := json.Unmarshal(payload, &config); err != nil {
		t.Fatal(err)
	}
	return config, stderr.String(), nil
}

func TestExternalPostgresOverlay(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	const overlay = "compose.external-postgres.yaml"
	const dsn = "host=db.example.org port=9432 user=library dbname=catalog sslrootcert=/data/postgres-ca.crt"
	for _, files := range [][]string{
		{"compose.yaml", "compose.loopback.yaml"},
		{"compose.yaml", "compose.rootless.yaml", "compose.proxy.yaml"},
		{"../../apps/server/compose.yaml"},
	} {
		t.Run(strings.Join(files, ":"), func(t *testing.T) {
			settings := []string{"VELVET_PROXY_NETWORK=example-proxy"}
			base, stderr, err := renderRCCompose(t, files, settings...)
			if err != nil {
				t.Fatalf("render base: %v: %s", err, stderr)
			}
			if _, ok := base.Services["postgres"]; !ok || base.Services["velvet-server"].DependsOn["postgres"].Condition != "service_healthy" {
				t.Fatal("bundled database must be healthy before Server starts by default")
			}
			config, stderr, err := renderRCCompose(t, append(files, overlay), append(settings, "VELVET_DATABASE_DSN="+dsn)...)
			if err != nil {
				t.Fatalf("render external: %v: %s", err, stderr)
			}
			if _, ok := config.Services["postgres"]; ok || config.Volumes["velvet-postgres"] != nil {
				t.Fatal("external stack retains the bundled database or volume")
			}
			server := config.Services["velvet-server"]
			if _, ok := server.DependsOn["postgres"]; ok {
				t.Fatal("Server still depends on the local database")
			}
			for name, dep := range base.Services["velvet-server"].DependsOn {
				if name != "postgres" && server.DependsOn[name] != dep {
					t.Errorf("changed dependency on %s", name)
				}
			}
			for key, expected := range map[string]string{
				"VELVET_DATABASE_DSN": dsn, "PGSSLMODE": "verify-full", "PGPASSWORD": "contract-test-only",
			} {
				if value := server.Environment[key]; value == nil || *value != expected {
					t.Errorf("Server has wrong %s", key)
				}
				for name, service := range config.Services {
					if name != "velvet-server" && service.Environment[key] != nil {
						t.Errorf("%s also receives %s", name, key)
					}
				}
			}
		})
	}
	if _, stderr, err := renderRCCompose(t, []string{"compose.yaml", overlay}); err == nil || !strings.Contains(stderr, "VELVET_DATABASE_DSN") {
		t.Fatal("external stack must require an explicit connection string")
	}
}

// Which services reach which networks and host ports, as Compose renders each supported file
// selection. Every peer on Web's networks is trusted as the proxy with
// VELVET_WEB_BEHIND_PROXY, so only Web may join the proxy's network or publish a port.
func TestStackComposeAttachmentsForEachFileSelection(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	t.Run("default", func(t *testing.T) {
		config, stderr, err := renderRCCompose(t, []string{"compose.yaml"})
		if err != nil {
			t.Fatalf("render default compose: %v: %s", err, stderr)
		}
		for name, network := range config.Networks {
			if network.External {
				t.Errorf("default compose joins external network %q", name)
			}
		}
		for service, settings := range config.Services {
			if len(settings.Ports) > 0 {
				t.Errorf("default compose publishes %s ports %v", service, settings.Ports)
			}
		}
		if host := config.Services["velvet-web"].Environment["HOST"]; host == nil || *host != "0.0.0.0" {
			t.Errorf("Web's default listen address = %v, want all interfaces", host)
		}
	})
	t.Run("proxy network", func(t *testing.T) {
		config, stderr, err := renderRCCompose(t, []string{"compose.yaml", "compose.proxy.yaml"},
			"VELVET_PROXY_NETWORK=example-proxy")
		if err != nil {
			t.Fatalf("render proxy compose: %v: %s", err, stderr)
		}
		external := ""
		for name, network := range config.Networks {
			if network.External {
				if external != "" || network.Name != "example-proxy" {
					t.Errorf("proxy overlay joins external network %q (%q)", name, network.Name)
				}
				external = name
			}
		}
		if external == "" {
			t.Fatal("proxy overlay joins no external network")
		}
		for service, settings := range config.Services {
			attachment, attached := settings.Networks[external]
			if attached != (service == "velvet-web") {
				t.Errorf("%s proxy network attachment = %v, want only Web", service, attached)
			}
			if attached && attachment.Address != "" {
				t.Errorf("Web has a static address %q on the proxy network", attachment.Address)
			}
		}
		// The overlay adds a network; it must not replace Web's own (a merge that drops
		// velvet-private would cut Web off from Velvet Server).
		for _, network := range []string{"velvet-private", "velvet-edge"} {
			if _, ok := config.Services["velvet-web"].Networks[network]; !ok {
				t.Errorf("proxy overlay drops Web from %s", network)
			}
		}
	})
	t.Run("proxy network without its name", func(t *testing.T) {
		_, stderr, err := renderRCCompose(t, []string{"compose.yaml", "compose.proxy.yaml"})
		if err == nil {
			t.Fatal("proxy overlay rendered without VELVET_PROXY_NETWORK")
		}
		if !strings.Contains(stderr, "VELVET_PROXY_NETWORK") {
			t.Errorf("render error does not name VELVET_PROXY_NETWORK: %s", stderr)
		}
	})
	t.Run("loopback", func(t *testing.T) {
		config, stderr, err := renderRCCompose(t, []string{"compose.yaml", "compose.loopback.yaml"})
		if err != nil {
			t.Fatalf("render loopback compose: %v: %s", err, stderr)
		}
		for service, settings := range config.Services {
			if len(settings.Ports) > 0 && service != "velvet-web" {
				t.Errorf("loopback overlay publishes %s", service)
			}
		}
		ports := config.Services["velvet-web"].Ports
		if len(ports) != 1 || ports[0].HostIP != "127.0.0.1" || ports[0].Target != 3000 {
			t.Errorf("loopback overlay publishes Web as %v, want only 127.0.0.1 -> 3000", ports)
		}
	})
	t.Run("lan", func(t *testing.T) {
		config, stderr, err := renderRCCompose(t, []string{"compose.yaml", "compose.lan.yaml"}, "VELVET_WEB_LAN_ADDRESS=192.0.2.10")
		if err != nil {
			t.Fatalf("render LAN compose: %v: %s", err, stderr)
		}
		for service, settings := range config.Services {
			if len(settings.Ports) > 0 && service != "velvet-web" {
				t.Errorf("LAN overlay publishes %s", service)
			}
		}
		ports := config.Services["velvet-web"].Ports
		if len(ports) != 1 || ports[0].HostIP != "192.0.2.10" || ports[0].Target != 3000 {
			t.Errorf("LAN overlay publishes Web as %v, want only the named address -> 3000", ports)
		}
		// Without an address Docker would publish on every interface.
		if _, stderr, err := renderRCCompose(t, []string{"compose.yaml", "compose.lan.yaml"}); err == nil || !strings.Contains(stderr, "VELVET_WEB_LAN_ADDRESS") {
			t.Errorf("LAN overlay rendered without an address: %v: %s", err, stderr)
		}
	})
	t.Run("listen address", func(t *testing.T) {
		config, stderr, err := renderRCCompose(t, []string{"compose.yaml"}, "VELVET_WEB_HOST=10.20.30.40")
		if err != nil {
			t.Fatalf("render compose: %v: %s", err, stderr)
		}
		if host := config.Services["velvet-web"].Environment["HOST"]; host == nil || *host != "10.20.30.40" {
			t.Errorf("Web's listen address = %v, want VELVET_WEB_HOST", host)
		}
	})
}

// Web's healthcheck follows its listen address (HOST), so binding only the proxy-facing
// interface keeps the container healthy.
func TestStackWebHealthcheckFollowsItsListenAddress(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/compose.yaml")
	if err != nil {
		t.Fatalf("read release-candidate compose: %v", err)
	}
	webBlock := composeServiceBlock(t, string(payload), "velvet-web", "")
	for _, required := range []string{
		`HOST: "${VELVET_WEB_HOST:-0.0.0.0}"`,
		`test: ["CMD", "node", "src/server/healthcheck.js"]`,
	} {
		if !strings.Contains(webBlock, required) {
			t.Errorf("Web service is missing %q", required)
		}
	}
	if strings.Contains(webBlock, "127.0.0.1:3000/healthz") {
		t.Error("Web's healthcheck still assumes it listens on loopback")
	}
}

// The repository is public and generic: no tracked compose file or env example names
// an operator's own infrastructure. The operator's untracked compose.override.yaml is theirs.
func TestTrackedDeploymentFilesNameNoOperatorInfrastructure(t *testing.T) {
	root := "../../../.."
	var checked int
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			switch name {
			case ".git", "node_modules", "refs", "dist":
				return filepath.SkipDir
			}
			return nil
		}
		deployment := strings.HasSuffix(name, ".env.example") || name == ".env.example" ||
			((strings.HasPrefix(name, "compose") || strings.HasPrefix(name, "docker-compose")) &&
				(strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")))
		if !deployment || name == "compose.override.yaml" {
			return nil
		}
		payload, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		checked++
		for _, problem := range operatorInfrastructureProblems(name, payload) {
			t.Errorf("%s: %s; keep operator infrastructure in an untracked override", path, problem)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 5 {
		t.Fatalf("checked only %d deployment files", checked)
	}
	ignore, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	if err != nil || !strings.Contains(string(ignore), "/deploy/compose/compose.override.yaml") {
		t.Error("an operator's own deploy/compose/compose.override.yaml must stay untracked (.gitignore)")
	}
}

func composeServiceBlock(t *testing.T, compose, service, nextService string) string {
	t.Helper()
	startMarker := "  " + service + ":\n"
	start := strings.Index(compose, startMarker)
	if start < 0 {
		t.Fatalf("release-candidate compose is missing service %q", service)
	}
	block := compose[start+len(startMarker):]
	if nextService == "" {
		if networks := strings.Index(block, "\nnetworks:\n"); networks >= 0 {
			return block[:networks]
		}
		return block
	}
	endMarker := "\n  " + nextService + ":\n"
	end := strings.Index(block, endMarker)
	if end < 0 {
		t.Fatalf("release-candidate compose service %q is missing expected successor %q", service, nextService)
	}
	return block[:end]
}

func TestStackPreflightEnforcesExactImagesAndLoopbackDefaults(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/preflight.sh")
	if err != nil {
		t.Fatalf("read release-candidate preflight: %v", err)
	}
	preflight := string(payload)
	for _, required := range []string{
		"VELVET_SERVER_REVISION", "VELVET_WEB_REVISION", "org.opencontainers.image.revision",
		"VELVET_SERVER_IMAGE_ID", "VELVET_WEB_IMAGE_ID", "VELVET_POSTGRES_IMAGE_ID",
		"VELVET_MEDIA_PATH", "docker compose", "config",
		"read_only", "internal", "VELVET_POSTGRES_PASSWORD", "VELVET_BOOTSTRAP_DEVICE_TOKEN", "VELVET_METADATA_CREDENTIAL_KEY",
		"VELVET_RENDER_DEVICE", "VELVET_RENDER_GID", "test -c",
	} {
		if !strings.Contains(preflight, required) {
			t.Errorf("release-candidate preflight is missing %q", required)
		}
	}
	if !strings.Contains(preflight, "RepoDigests") || !strings.Contains(preflight, "verify_repo_digest") {
		t.Error("release-candidate preflight does not verify portable repository digests for base images")
	}
}

func TestStackBuildsBothApplicationsFromOneMonorepoRevision(t *testing.T) {
	payload, err := os.ReadFile("../../../../deploy/compose/build-local-images.sh")
	if err != nil {
		t.Fatalf("read release-candidate build script: %v", err)
	}
	build := string(payload)
	for _, required := range []string{
		`REPO_ROOT=`, `apps/server`, `apps/web`, `archive HEAD apps/server`, `archive HEAD apps/web`,
		`SERVER_REVISION="$REVISION"`, `WEB_REVISION="$REVISION"`, `--provenance=false`,
		`docker image save`, `manifest.json`, `entry.Config`,
		`POSTGRES_IMAGE_ID=$(repo_digest`, `VALKEY_IMAGE_ID=$(repo_digest`, `INIT_IMAGE_ID=$(repo_digest`,
		`TARGET_PLATFORM=${VELVET_TARGET_PLATFORM:-linux/amd64}`, `--platform "$TARGET_PLATFORM"`,
	} {
		if !strings.Contains(build, required) {
			t.Errorf("release-candidate build is missing %q", required)
		}
	}
	for _, retired := range []string{"VELVET_WEB_REPO", "../velvet-web"} {
		if strings.Contains(build, retired) {
			t.Errorf("release-candidate build retains cross-repository seam %q", retired)
		}
	}
}

func TestStackSmokeExercisesCatalogPlaybackRestartAndBackup(t *testing.T) {
	for name, fragments := range map[string][]string{
		"../../../../deploy/compose/smoke.mjs": {
			"/api/v1/libraries", "/sources", "/scans", "SMOKE_FIXTURE_ACK", "playback-plans", "master.m3u8", "/healthz", "readonly", "content-range",
		},
		"../../../../deploy/compose/run-smoke.sh": {
			"preflight.sh", "docker compose", "restart", "backup create", "smoke.mjs", "SMOKE_FIXTURE_MEDIA_PATH", ".velvet-smoke-fixture", "TestRecovery", "SMOKE_SCENE_ID",
		},
	} {
		payload, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, fragment := range fragments {
			if !strings.Contains(string(payload), fragment) {
				t.Errorf("%s is missing %q", name, fragment)
			}
		}
	}
}

func TestStackComposeRendersThePrivateProductionTopology(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", "compose", "-f", "../../../../deploy/compose/compose.yaml",
		"-f", "../../../../deploy/compose/compose.gpu.yaml", "config")
	command.Env = append(os.Environ(),
		"VELVET_SERVER_IMAGE=velvet-server:test-server-revision",
		"VELVET_WEB_IMAGE=velvet-web:test-web-revision",
		"VELVET_MEDIA_PATH=/tmp",
		"VELVET_DATA_PATH=/tmp/velvet-stack-contract",
		"VELVET_POSTGRES_PASSWORD=contract-test-postgres-password",
		"VELVET_BOOTSTRAP_DEVICE_TOKEN=contract-test-bootstrap-token-0001",
		"VELVET_METADATA_CREDENTIAL_KEY=MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		"VELVET_DEVICE_TOKEN_SECRET=contract-test-only-device-token-secret-0001",
		"VELVET_RENDER_DEVICE=/dev/null",
		"VELVET_RENDER_GID=109",
	)
	payload, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("render release-candidate compose: %v\n%s", err, payload)
	}
	rendered := string(payload)
	for _, required := range []string{
		"velvet-server:test-server-revision", "velvet-web:test-web-revision",
		"127.0.0.1", "target: /media", "read_only: true", "internal: true",
		"source: /dev/null", "target: /dev/dri/renderD128", "group_add:\n      - \"109\"",
	} {
		if !strings.Contains(rendered, required) {
			t.Errorf("rendered release-candidate topology is missing %q", required)
		}
	}
}

func TestStackShellEntrypointsParse(t *testing.T) {
	command := exec.Command("sh", "-n", "../../../../deploy/compose/build-local-images.sh",
		"../../../../deploy/compose/preflight.sh", "../../../../deploy/compose/run-smoke.sh",
		"../../../../scripts/generate-secrets.sh")
	if payload, err := command.CombinedOutput(); err != nil {
		t.Fatalf("parse release-candidate shell entrypoints: %v\n%s", err, payload)
	}
}

// A deployment never turns sign-in off by default, in the image or in compose.
// The Web build passes no VITE_DISABLE_AUTH, so the browser's fallback (used only when
// /api/config cannot be read) keeps sign-in on; compose, rendered with no auth setting, gives
// Web VITE_DISABLE_AUTH=false and Core development mode false; preflight and the env
// example default to sign-in on; and the disposable smoke fixture, which needs it off, says so
// itself. It catches the old default (sign-in off, a "Local User" admin UI) coming back. Reads
// four files and renders compose once; under a second, the render skipped without docker.
func TestStackNeverBakesSignInOff(t *testing.T) {
	read := func(name string) string {
		payload, err := os.ReadFile("../../../../deploy/compose/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(payload)
	}
	if build := read("build-local-images.sh"); strings.Contains(build, "--build-arg VITE_DISABLE_AUTH") {
		t.Error("the Web image is built with VITE_DISABLE_AUTH, which bakes the browser's fallback")
	}
	compose := read("compose.yaml")
	for _, required := range []string{
		`VITE_DISABLE_AUTH: "${VELVET_DISABLE_AUTH:-false}"`,
		`VELVET_DEVELOPMENT_MODE: "false"`,
	} {
		if !strings.Contains(compose, required) {
			t.Errorf("compose.yaml does not default to sign-in on: missing %s", required)
		}
	}
	preflight := read("preflight.sh")
	if !strings.Contains(preflight, `"${VELVET_DISABLE_AUTH:-false}"`) || strings.Contains(preflight, "VELVET_DISABLE_AUTH:-true") {
		t.Error("preflight.sh does not default to sign-in on")
	}
	if example := read(".env.example"); !strings.Contains(example, "\nVELVET_DISABLE_AUTH=false\n") {
		t.Error(".env.example does not set VELVET_DISABLE_AUTH=false")
	}
	smoke := read("run-smoke.sh")
	for _, required := range []string{`echo "VELVET_DISABLE_AUTH=true"`, `-f "$SCRIPT_DIR/compose.smoke.yaml"`} {
		if !strings.Contains(smoke, required) {
			t.Errorf("the disposable smoke fixture does not opt out of sign-in itself: missing %s", required)
		}
	}

	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", "compose", "--env-file", "/dev/null", "-f", "../../../../deploy/compose/compose.yaml", "config", "--format", "json")
	environment := []string{}
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "VELVET_DISABLE_AUTH=") && !strings.HasPrefix(variable, "VELVET_ALLOW_INSECURE_DEV_AUTH=") {
			environment = append(environment, variable)
		}
	}
	command.Env = append(environment,
		"VELVET_SERVER_IMAGE=velvet-server:test", "VELVET_WEB_IMAGE=velvet-web:test",
		"VELVET_MEDIA_PATH=/tmp", "VELVET_POSTGRES_PASSWORD=test-only",
		"VELVET_BOOTSTRAP_DEVICE_TOKEN=test-only", "VELVET_METADATA_CREDENTIAL_KEY=test-only",
		"VELVET_DEVICE_TOKEN_SECRET=contract-test-only-device-token-secret-0001",
	)
	payload, err := command.Output()
	if err != nil {
		t.Fatalf("render compose with no auth setting: %v", err)
	}
	var config struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
		} `json:"services"`
	}
	if err := json.Unmarshal(payload, &config); err != nil {
		t.Fatal(err)
	}
	web := config.Services["velvet-web"].Environment
	if web["VITE_DISABLE_AUTH"] != "false" || config.Services["velvet-server"].Environment["VELVET_DEVELOPMENT_MODE"] != "false" {
		t.Errorf("Web with no auth setting: VITE_DISABLE_AUTH=%q Core development mode=%q, want false and false",
			web["VITE_DISABLE_AUTH"], config.Services["velvet-server"].Environment["VELVET_DEVELOPMENT_MODE"])
	}
}

func TestStackComposeConnectsOIDCWebAndServerWithoutSharingSessionSecrets(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", "compose", "--env-file", "/dev/null", "-f", "../../../../deploy/compose/compose.yaml", "config", "--format", "json")
	command.Env = append(os.Environ(),
		"VELVET_SERVER_IMAGE=velvet-server:test", "VELVET_WEB_IMAGE=velvet-web:test",
		"VELVET_MEDIA_PATH=/tmp", "VELVET_POSTGRES_PASSWORD=test-only",
		"VELVET_BOOTSTRAP_DEVICE_TOKEN=test-only", "VELVET_METADATA_CREDENTIAL_KEY=test-only",
		"VELVET_DEVICE_TOKEN_SECRET=contract-test-only-device-token-secret-0001",
		"VELVET_DISABLE_AUTH=false", "VELVET_PUBLIC_URL=https://velvet.example.test",
		"VELVET_OIDC_ISSUER=https://identity.example.test/application/o/velvet/",
		"VELVET_OIDC_CLIENT_ID=shared-client", "VELVET_OIDC_CLIENT_SECRET=test-client-secret",
		"VELVET_ADMIN_USERNAME=test-admin", "VELVET_ADMIN_PASSWORD=fixture-admin-password",
		"VELVET_WEB_SESSION_SECRET=test-session-secret", "VELVET_WEB_ENCRYPTION_KEY=test-encryption-key",
	)
	payload, err := command.Output()
	if err != nil {
		t.Fatalf("render OIDC compose: %v", err)
	}
	var config struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
		} `json:"services"`
	}
	if err := json.Unmarshal(payload, &config); err != nil {
		t.Fatal(err)
	}
	web := config.Services["velvet-web"].Environment
	server := config.Services["velvet-server"].Environment
	if server["VELVET_ADMIN_USERNAME"] != "test-admin" || server["VELVET_ADMIN_PASSWORD"] != "fixture-admin-password" || web["VELVET_ADMIN_PASSWORD"] != "" {
		t.Fatal("administrator credentials must be supplied only to Core")
	}

	for key, want := range map[string]string{
		"VITE_DISABLE_AUTH": "false", "PUBLIC_URL": "https://velvet.example.test",
		"VITE_OIDC_AUTHORITY": "https://identity.example.test/application/o/velvet/",
		"VITE_OIDC_CLIENT_ID": "shared-client", "OIDC_CLIENT_SECRET": "test-client-secret",
		"SESSION_SECRET": "test-session-secret", "USER_DATA_ENCRYPTION_KEY": "test-encryption-key",
	} {
		if web[key] != want {
			t.Errorf("Web %s is not wired to its operator setting", key)
		}
	}
	if server["VELVET_OIDC_ISSUER"] != web["VITE_OIDC_AUTHORITY"] || server["VELVET_OIDC_CLIENT_ID"] != "shared-client" {
		t.Error("Server must verify the same issuer and client audience used by Web")
	}
	for _, value := range server {
		if value == "test-client-secret" || value == "test-session-secret" || value == "test-encryption-key" {
			t.Error("Web-only secrets must not be passed to Server")
		}
	}
}

// privateIPv4 matches an IPv4 literal in a private or carrier-grade NAT range (10/8,
// 172.16/12, 192.168/16, 100.64/10): an address on someone's own network or overlay.
// Documentation ranges (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24) and loopback pass.
var privateIPv4 = regexp.MustCompile(`(?:^|[^0-9.])((?:10\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])|192\.168|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7]))\.\d{1,3}\.\d{1,3})(?:[^0-9.]|$)`)

// operatorInfrastructureProblems is why a tracked compose file or env example would name an
// operator's own infrastructure: an external network other than VELVET_PROXY_NETWORK, an
// address on a private network, or an operator-only setting filled in.
func operatorInfrastructureProblems(name string, payload []byte) []string {
	var problems []string
	for _, match := range privateIPv4.FindAllStringSubmatch(string(payload), -1) {
		problems = append(problems, "names the private address "+match[1])
	}
	if strings.HasSuffix(name, ".env.example") {
		for _, line := range strings.Split(string(payload), "\n") {
			for _, key := range []string{"VELVET_PROXY_NETWORK", "VELVET_WEB_HOST", "VELVET_WEB_LAN_ADDRESS"} {
				if value, ok := strings.CutPrefix(strings.TrimSpace(line), key+"="); ok && strings.TrimSpace(value) != "" {
					problems = append(problems, key+" is set ("+value+"); it must stay empty in a tracked example")
				}
			}
		}
		return problems
	}
	var compose struct {
		Networks map[string]struct {
			External bool   `yaml:"external"`
			Name     string `yaml:"name"`
		} `yaml:"networks"`
	}
	if err := yaml.Unmarshal(payload, &compose); err != nil {
		return append(problems, "is not valid YAML: "+err.Error())
	}
	for key, network := range compose.Networks {
		if network.External && !strings.Contains(network.Name, "${VELVET_PROXY_NETWORK") {
			problems = append(problems, fmt.Sprintf("joins the external network %s (%q) instead of ${VELVET_PROXY_NETWORK}", key, network.Name))
		}
	}
	return problems
}

func TestOperatorInfrastructureGuardCatchesOperatorNetworks(t *testing.T) {
	for name, test := range map[string]struct {
		file, payload string
		problems      int
	}{
		"the proxy network by variable": {"compose.proxy.yaml",
			"networks:\n  velvet-proxy:\n    external: true\n    name: ${VELVET_PROXY_NETWORK:?set it}\n", 0},
		"an operator's own network by name": {"compose.site.yaml",
			"networks:\n  site:\n    external: true\n    name: my-overlay-services\n", 1},
		"an overlay address":        {"compose.site.yaml", "    ipv4_address: 100.80.12.7\n", 1},
		"a LAN address":             {"docker-compose.yml", "LOCAL_HTTPS_HOST: ${LOCAL_HTTPS_HOST:-192.168.1.20}\n", 1},
		"a documentation address":   {"docker-compose.yml", "LOCAL_HTTPS_HOST: ${LOCAL_HTTPS_HOST:-192.0.2.10}\n", 0},
		"loopback":                  {"compose.loopback.yaml", "ports: [\"127.0.0.1:13000:3000\"]\n", 0},
		"a filled-in proxy network": {".env.example", "VELVET_PROXY_NETWORK=my-proxy\n", 1},
		"a filled-in Web host":      {".env.example", "VELVET_WEB_HOST=172.20.0.5\n", 2},
		"a filled-in LAN address":   {".env.example", "VELVET_WEB_LAN_ADDRESS=192.0.2.10\n", 1},
		"empty operator settings":   {".env.example", "VELVET_PROXY_NETWORK=\nVELVET_WEB_HOST=\nVELVET_WEB_LAN_ADDRESS=\n", 0},
	} {
		if got := operatorInfrastructureProblems(test.file, []byte(test.payload)); len(got) != test.problems {
			t.Errorf("%s: %d problems %q, want %d", name, len(got), got, test.problems)
		}
	}
}

// With no image settings the stack runs the published images of the default release, and maps no
// host device: an owner who has not built anything and has no GPU can start it.
func TestStackComposeDefaultsToPublishedImagesSoftwareOnly(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", "compose", "--env-file", "/dev/null", "-f", "../../../../deploy/compose/compose.yaml", "config", "--format", "json")
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "COMPOSE_") && !strings.HasPrefix(value, "VELVET_") {
			command.Env = append(command.Env, value)
		}
	}
	command.Env = append(command.Env,
		"VELVET_MEDIA_PATH=/tmp", "VELVET_POSTGRES_PASSWORD=test-only",
		"VELVET_BOOTSTRAP_DEVICE_TOKEN=test-only", "VELVET_METADATA_CREDENTIAL_KEY=test-only",
		"VELVET_DEVICE_TOKEN_SECRET=contract-test-only-device-token-secret-0001",
	)
	payload, err := command.Output()
	if err != nil {
		t.Fatalf("render compose with no image settings: %v", err)
	}
	var config struct {
		Services map[string]struct {
			Image      string   `json:"image"`
			PullPolicy string   `json:"pull_policy"`
			Devices    []any    `json:"devices"`
			GroupAdd   []string `json:"group_add"`
		} `json:"services"`
	}
	if err := json.Unmarshal(payload, &config); err != nil {
		t.Fatal(err)
	}
	for service, want := range map[string]string{
		"velvet-server": "ghcr.io/velvet-project/velvet-server:v0.3.0-beta.3",
		"velvet-web":    "ghcr.io/velvet-project/velvet-web:v0.3.0-beta.3",
	} {
		if got := config.Services[service].Image; got != want {
			t.Errorf("%s image = %q, want %q", service, got, want)
		}
	}
	for service, settings := range config.Services {
		if settings.PullPolicy == "never" {
			t.Errorf("%s never pulls its image; a fresh host has nothing to run", service)
		}
		if len(settings.Devices) != 0 || len(settings.GroupAdd) != 0 {
			t.Errorf("%s maps host devices %v (groups %v) without compose.gpu.yaml", service, settings.Devices, settings.GroupAdd)
		}
	}
}

func checkStackEnv(t *testing.T, stack string) map[string]string {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(stack, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(payload), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(name, "#") {
			values[name] = value
		}
	}
	info, err := os.Stat(filepath.Join(stack, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %v, want 0600", info.Mode().Perm())
	}
	keys := []string{"VELVET_METADATA_CREDENTIAL_KEY", "VELVET_DEVICE_CREDENTIAL_KEY", "VELVET_BACKUP_ENCRYPTION_KEY", "VELVET_WEB_ENCRYPTION_KEY", "VELVET_USER_DATA_KEY"}
	for _, name := range keys {
		decoded, err := base64.StdEncoding.DecodeString(values[name])
		if err != nil || len(decoded) != 32 {
			t.Errorf("%s must be a base64-encoded 32-byte key", name)
		}
	}
	tokens := []string{"VELVET_POSTGRES_PASSWORD", "VELVET_BOOTSTRAP_DEVICE_TOKEN", "VELVET_DEVICE_TOKEN_SECRET", "VELVET_PROTOCOL_SERVICE_TOKEN", "VELVET_WEB_SESSION_SECRET"}
	for _, name := range tokens {
		if len(values[name]) < 32 {
			t.Errorf("%s must contain at least 32 characters", name)
		}
	}
	seen := map[string]string{}
	for _, name := range append(keys, tokens...) {
		if other, ok := seen[values[name]]; ok {
			t.Errorf("%s and %s share a value; every secret must be independent", name, other)
		}
		seen[values[name]] = name
	}

	return values
}

// Exercise the actual copyable install instructions in a disposable directory.
func TestInstallOpenSSLBlock(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	doc, err := os.ReadFile("../../../../docs/install.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(doc), "### 2. Create your settings file")
	_, section, _ = strings.Cut(section, "```sh\n")
	block, _, ok := strings.Cut(section, "\n```")
	if !ok || !strings.Contains(block, "openssl rand") {
		t.Fatal("missing OpenSSL setup block")
	}

	stack := t.TempDir()
	run := func(path string) error {
		cmd := exec.Command("sh", "-c", block)
		cmd.Dir = stack
		cmd.Env = []string{"PATH=" + path}
		return cmd.Run()
	}
	if err := run(os.Getenv("PATH")); err != nil {
		t.Fatal(err)
	}
	first := checkStackEnv(t, stack)
	if first["VELVET_ADMIN_PASSWORD"] != "''" {
		t.Fatal("leave the administrator password for the operator")
	}
	if err := run(os.Getenv("PATH")); err == nil {
		t.Fatal("setup accepted an existing .env")
	}
	second := checkStackEnv(t, stack)
	for name, value := range first {
		if second[name] != value {
			t.Errorf("rerunning setup changed %s", name)
		}
	}

	stack = t.TempDir()
	if err := os.WriteFile(filepath.Join(stack, "openssl"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := run(stack + ":" + os.Getenv("PATH")); err == nil {
		t.Fatal("setup succeeded with a failing OpenSSL")
	}
	if matches, err := filepath.Glob(filepath.Join(stack, ".env*")); err != nil || len(matches) != 0 {
		t.Fatal("failed setup left a partial settings file")
	}
}

// scripts/generate-secrets.sh creates .env from the example, fills every empty secret with a
// value the server accepts, keeps the file private, and never replaces a value already set.
func TestGenerateSecretsFillsOnlyEmptySecrets(t *testing.T) {
	stack := t.TempDir()
	example, err := os.ReadFile("../../../../deploy/compose/.env.example")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stack, ".env.example"), example, 0o644); err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		command := exec.Command("sh", "../../../../scripts/generate-secrets.sh", stack)
		if payload, err := command.CombinedOutput(); err != nil {
			t.Fatalf("generate secrets: %v\n%s", err, payload)
		}
	}
	run()
	first := checkStackEnv(t, stack)

	// An owner's own value survives, and an emptied secret is filled again; nothing else moves.
	payload, err := os.ReadFile(filepath.Join(stack, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(payload), "VELVET_POSTGRES_PASSWORD="+first["VELVET_POSTGRES_PASSWORD"], "VELVET_POSTGRES_PASSWORD=owner-chosen-password-0123456789", 1)
	edited = strings.Replace(edited, "VELVET_DEVICE_CREDENTIAL_KEY="+first["VELVET_DEVICE_CREDENTIAL_KEY"]+"\n", "VELVET_DEVICE_CREDENTIAL_KEY=\n", 1)
	if err := os.WriteFile(filepath.Join(stack, ".env"), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	run()
	second := checkStackEnv(t, stack)
	if second["VELVET_POSTGRES_PASSWORD"] != "owner-chosen-password-0123456789" {
		t.Errorf("an owner's password was replaced with %q", second["VELVET_POSTGRES_PASSWORD"])
	}
	if second["VELVET_DEVICE_CREDENTIAL_KEY"] == "" || second["VELVET_DEVICE_CREDENTIAL_KEY"] == first["VELVET_DEVICE_CREDENTIAL_KEY"] {
		t.Errorf("an emptied key was not generated again: %q", second["VELVET_DEVICE_CREDENTIAL_KEY"])
	}
	for name, value := range first {
		if name != "VELVET_POSTGRES_PASSWORD" && name != "VELVET_DEVICE_CREDENTIAL_KEY" && second[name] != value {
			t.Errorf("%s changed on a second run", name)
		}
	}
}
