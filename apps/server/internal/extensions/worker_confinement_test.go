package extensions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func buildTestGuest(t *testing.T, name string) []byte {
	t.Helper()
	return builtGuest(t, "./testdata/"+name, time.Minute)
}

func TestWorkerConfinesGuestSymlinkReadsAndWritesDuringExecution(t *testing.T) {
	if !rootedPlatformSupported {
		err := RunWorker(context.Background(), "unused-module", t.TempDir(), "", 0, nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "unsupported on this platform") {
			t.Fatalf("unsupported host did not fail closed: %v", err)
		}
		return
	}
	scratch := t.TempDir()
	workspace := filepath.Join(scratch, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte(hex.EncodeToString(secret))
	sentinelPath := filepath.Join(scratch, "sentinel")
	if err := os.WriteFile(sentinelPath, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(scratch, "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "workspace-guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	if err := RunWorker(ctx, module, workspace, "", 0, nil, &stdout, &stderr); err != nil {
		t.Fatalf("worker: %v: %s", err, &stderr)
	}
	var result struct {
		IOOK                                                        bool
		IOError                                                     string
		Inside                                                      string
		InsideOK, LinkCreated, ReadDenied, WriteDenied, LinkRemoved bool
		Outside                                                     string
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("guest response: %s: %v", &stdout, err)
	}
	if !result.InsideOK || result.Inside != "inside" || !result.LinkCreated || !result.LinkRemoved {
		t.Fatalf("ordinary I/O or guest symlink lifecycle failed: %+v", result)
	}
	if !result.IOOK {
		t.Fatalf("ordinary writable WASI filesystem contract failed: %s", result.IOError)
	}
	after, err := os.ReadFile(sentinelPath)
	if err != nil || !bytes.Equal(after, sentinel) || !result.ReadDenied || !result.WriteDenied || result.Outside != "" || bytes.Contains(stdout.Bytes(), sentinel) {
		t.Fatalf("guest escaped during execution: readDenied=%v writeDenied=%v outside=%q sentinelUnchanged=%v err=%v", result.ReadDenied, result.WriteDenied, result.Outside, bytes.Equal(after, sentinel), err)
	}
	if _, err := os.Lstat(filepath.Join(workspace, "escape")); !os.IsNotExist(err) {
		t.Fatalf("guest did not remove escape link: %v", err)
	}
}
