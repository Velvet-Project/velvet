package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
)

// main answers with 32 bytes from crypto/rand, which WASI serves through
// random_get.
func main() {
	var request struct{ Version, RequestID string }
	_ = json.NewDecoder(os.Stdin).Decode(&request)
	random := make([]byte, 32)
	_, err := rand.Read(random)
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"version": request.Version, "requestId": request.RequestID, "ok": err == nil,
		"payload": map[string]any{"random": hex.EncodeToString(random)},
	})
}
