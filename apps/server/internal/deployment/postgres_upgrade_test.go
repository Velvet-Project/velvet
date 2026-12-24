package deployment

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The official entrypoint recursively changes ownership before it checks for
// an existing cluster. Exercise our wrapper before any such change can run.
func TestBundledPostgresUpgradeGuard(t *testing.T) {
	for path, service := range map[string]string{
		"../../../../deploy/compose/compose.yaml": "postgres",
		"../../compose.yaml":                      "postgres",
		"../../demo/compose.yaml":                 "postgres-demo",
	} {
		t.Run(path, func(t *testing.T) {
			var config struct {
				Services map[string]struct {
					Entrypoint []string `yaml:"entrypoint"`
					Command    []string `yaml:"command"`
				} `yaml:"services"`
			}
			if err := yaml.Unmarshal(mustRead(t, path), &config); err != nil {
				t.Fatal(err)
			}
			pg := config.Services[service]
			if len(pg.Entrypoint) < 2 || len(pg.Command) == 0 {
				t.Fatal("expected PostgreSQL entrypoint and arguments")
			}
			var args []string
			for _, arg := range pg.Entrypoint[1:] {
				args = append(args, strings.ReplaceAll(arg, "$$", "$"))
			}
			dir := t.TempDir()
			for name, script := range map[string]string{
				"stat": `[ "$*" = "-c %u $PGDATA/PG_VERSION" ] || exit 2
echo "$OWNER"`,
				"id": `[ "$*" = "-u postgres" ] || exit 2
echo "$DBUSER"`,
				"docker-entrypoint.sh": `printf '%s\n' "$@"`,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, tc := range []struct {
				name, owner, user string
				block             bool
			}{
				{"fresh", "", "999", false},
				{"legacy", "70", "999", true},
				{"restart", "999", "999", false},
				{"original image", "70", "70", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					data := t.TempDir()
					if tc.owner != "" {
						if err := os.WriteFile(filepath.Join(data, "PG_VERSION"), []byte("17\n"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					cmd := exec.Command(pg.Entrypoint[0], append(args, pg.Command...)...)
					cmd.Env = []string{"PATH=" + dir, "PGDATA=" + data, "OWNER=" + tc.owner, "DBUSER=" + tc.user}
					out, err := cmd.CombinedOutput()
					if tc.block {
						if err == nil || !strings.Contains(string(out), "Alpine PostgreSQL data detected") {
							t.Fatalf("expected migration instructions before starting postgres, got %q (%v)", out, err)
						}
					} else if err != nil || string(out) != strings.Join(pg.Command, "\n")+"\n" {
						t.Fatalf("expected unmodified postgres arguments, got %q (%v)", out, err)
					}
				})
			}
		})
	}
}
