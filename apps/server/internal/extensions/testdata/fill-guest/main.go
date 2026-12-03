package main

import (
	"encoding/json"
	"os"
)

// main writes /data/fill in 64 KiB chunks until a write fails or 64 MiB are
// written, and reports how far it got.
func main() {
	var request struct{ Version, RequestID string }
	_ = json.NewDecoder(os.Stdin).Decode(&request)
	file, err := os.Create("/data/fill")
	chunk := make([]byte, 64<<10)
	written := 0
	for err == nil && written < 64<<20 {
		var n int
		n, err = file.Write(chunk)
		written += n
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"version": request.Version, "requestId": request.RequestID, "ok": true,
		"payload": map[string]any{"written": written, "failed": err != nil},
	})
}
