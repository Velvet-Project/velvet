package inspector

import (
	"strings"
	"testing"
)

func TestProbeDiagnostic(t *testing.T) {
	for input, want := range map[string]string{"Permission denied": "source_permission_denied", "No such file or directory": "source_missing", "moov atom not found": "invalid_media_header", "Invalid data found when processing input": "invalid_media_header", "unknown": "probe_failed"} {
		var d probeDiagnostic
		raw := "/private/name.mp4: " + input + strings.Repeat(" ", 6000) + "Permission denied"
		n, err := d.Write([]byte(raw))
		failure := d.failure()
		if err != nil || n != len(raw) || len(d.prefix) != 4096 || failure.code != want || strings.Contains(failure.message, "private") {
			t.Errorf("%s: %v", input, failure)
		}
	}
}
