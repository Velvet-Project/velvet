package storage_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestNormalizeServerName(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"":                       "",
		"   ":                    "",
		"  Den  ":                "Den",
		"\u00a0Den\u3000":        "Den",
		strings.Repeat("é", 64):  strings.Repeat("é", 64),
		"Family 👨\u200d👩\u200d👧": "Family 👨\u200d👩\u200d👧",
	} {
		if got, err := storage.NormalizeServerName(raw); err != nil || got != want {
			t.Errorf("NormalizeServerName(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{strings.Repeat("e", 65), "a\x00b", "a\nb", "a\rb", "a\u0085b", "a\u2028b",
		"a\u200fb", "a\u2066b", "\xff"} {
		if _, err := storage.NormalizeServerName(raw); !errors.Is(err, storage.ErrServerNameInvalid) {
			t.Errorf("NormalizeServerName(%q) = %v, want ErrServerNameInvalid", raw, err)
		}
	}
}
