package pluginid

import (
	"strings"
	"testing"
)

func TestCanonicalMovesOnlyLegacyOfficialIDs(t *testing.T) {
	for _, test := range []struct {
		id, want string
		moved    bool
	}{
		{"app.velvet.user-data", "app.velvetproject.user-data", true},
		{"app.velvet.metadata.tmdb", "app.velvetproject.metadata.tmdb", true},
		{"app.velvetproject.user-data", "app.velvetproject.user-data", false},
		{"app.velvet.", "app.velvet.", false},
		{"app.velvetx.tool", "app.velvetx.tool", false},
		{"com.example.plugin", "com.example.plugin", false},
		{"app.velvet." + strings.Repeat("a", 149), "app.velvet." + strings.Repeat("a", 149), false},
	} {
		got, moved := Canonical(test.id)
		if got != test.want || moved != test.moved {
			t.Errorf("Canonical(%q) = %q, %v; want %q, %v", test.id, got, moved, test.want, test.moved)
		}
	}
}

func TestCanonicalSubjectMovesSystemSubjects(t *testing.T) {
	if got := CanonicalSubject("system:extension:app.velvet.user-data"); got != "system:extension:app.velvetproject.user-data" {
		t.Fatalf("legacy system subject = %q", got)
	}
	for _, subject := range []string{"system:extension:com.example.plugin", "user:1", "system:extension:app.velvetproject.user-data"} {
		if got := CanonicalSubject(subject); got != subject {
			t.Fatalf("CanonicalSubject(%q) = %q", subject, got)
		}
	}
}
