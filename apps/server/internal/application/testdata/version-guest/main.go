// Command version-guest is a test-only plugin. A task answers which build ran it, and a migration takes longer
// than the recovery loop's interval.
package main

import (
	"encoding/json"
	"os"
	"time"
)

var version = "unknown" // Set by the linker.

func main() {
	var input struct {
		Version   string `json:"version"`
		RequestID string `json:"requestId"`
		Kind      string `json:"kind"`
	}
	_ = json.NewDecoder(os.Stdin).Decode(&input)
	if input.Kind == "migration" {
		for started := hostTime(); hostTime().Sub(started) < 7*time.Second; {
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"version": input.Version, "requestId": input.RequestID,
		"ok": true, "payload": map[string]any{"build": version}})
}

// hostTime is the host's time, from a file written now: the sandbox's own clock only moves when it is asked.
func hostTime() time.Time {
	const clock = "/data/clock"
	if err := os.WriteFile(clock, []byte("now"), 0o600); err != nil {
		_, _ = os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	defer os.Remove(clock)
	info, err := os.Stat(clock)
	if err != nil {
		os.Exit(1)
	}
	return info.ModTime()
}
