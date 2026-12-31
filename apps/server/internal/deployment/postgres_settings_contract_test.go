package deployment

import (
	"os"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// Velvet's own sessions send jit=off, but other clients of the bundled PostgreSQL (psql,
// pg_dump, an operator's tools) would still get JIT. Every shipped Compose file that runs
// PostgreSQL sets it on the server's command line instead, never through ALTER SYSTEM.
// So it does with log_parameter_max_length, which keeps personal values out of a slow-query log.
func TestShippedComposePostgresSettings(t *testing.T) {
	services := map[string]string{
		"../../../../deploy/compose/compose.yaml": "postgres",
		"../../compose.yaml":                      "postgres",
		"../../compose.offline.yaml":              "postgres",
		"../../compose.rootless.yaml":             "postgres",
		"../../demo/compose.yaml":                 "postgres-demo",
	}
	for path, service := range services {
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var compose struct {
			Services map[string]struct {
				Command []string `yaml:"command"`
				Image   string   `yaml:"image"`
				ShmSize string   `yaml:"shm_size"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(payload, &compose); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		// The offline and rootless overlays inherit the base service's shared memory.
		pg := compose.Services[service]
		if (pg.Image != "" || pg.ShmSize != "") && pg.ShmSize != "1gb" {
			t.Errorf("%s: %s needs 1gb of shared memory, got %q", path, service, pg.ShmSize)
		}
		command := pg.Command
		if len(command) == 0 || command[0] != "postgres" {
			t.Errorf("%s: %s must run the postgres server explicitly, got %q", path, service, command)
			continue
		}
		for _, setting := range []string{"jit=off", "log_parameter_max_length=0"} {
			index := slices.Index(command, setting)
			if index < 1 || command[index-1] != "-c" {
				t.Errorf("%s: %s must pass -c %s on its command line, got %q", path, service, setting, command)
			}
		}
	}
}
