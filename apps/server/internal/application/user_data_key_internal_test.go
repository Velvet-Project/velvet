package application

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// The Plugins page sends the administrator to the startup log when sync has no key.
func TestStartupSaysThatTheUserDataKeyIsMissing(t *testing.T) {
	empty, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = empty.Close() })
	installed := registryWithDisabledUserData(t)
	key := bytes.Repeat([]byte{7}, 32)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	const missing = "VELVET_USER_DATA_KEY is not set"
	for _, test := range []struct {
		name          string
		registry      *extensions.Registry
		configuration config.Config
		warnings      int
	}{
		{"not installed", empty, config.Config{}, 0},
		{"no key", installed, config.Config{}, 1},
		{"an unusable key has its own warning", installed, config.Config{UserDataKeyRefused: true}, 0},
		{"key set", installed, config.Config{UserDataKey: key}, 0},
	} {
		logs.Reset()
		configureUserDataPrivacy(context.Background(), test.registry, test.configuration)
		if got := strings.Count(logs.String(), missing); got != test.warnings {
			t.Errorf("%s: %d warnings, want %d: %s", test.name, got, test.warnings, logs.String())
		}
		if strings.Contains(logs.String(), base64.StdEncoding.EncodeToString(key)) {
			t.Errorf("%s: the log holds the key", test.name)
		}
	}

	// Once a key was used, its loss is the older, more serious warning, not this one.
	logs.Reset()
	configureUserDataPrivacy(context.Background(), installed, config.Config{})
	if got := logs.String(); !strings.Contains(got, "User Data sync disabled") || strings.Contains(got, missing) {
		t.Errorf("a key that went missing logged %s", got)
	}
}
