package extensions

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadOnlyRouteCannotPersistOrReadPeopleStore(t *testing.T) {
	guest := buildTestGuest(t, "storage-guest")
	for _, id := range []string{peopleIdentificationExtensionID, "app.velvetproject.disposable-control"} {
		t.Run(id, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			registry, err := NewRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			manifest := Manifest{ID: id, Name: "Route Fixture", Version: "1.0.0", ContractRange: ContractVersion,
				Executable: "fixture.wasm", Permissions: []Permission{PermissionCatalogRead},
				Routes: []string{"/extensions/fixture/probe"}, Limits: Limits{TimeoutSeconds: testTimeoutSeconds(15), MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20, MaxResponseBytes: 4096}}
			digest := strings.Repeat("a", 64)
			if _, err := registry.Install(ctx, testOrigin, manifest, guest, digest); err != nil {
				t.Fatal(err)
			}
			if _, _, err := registry.Activate(ctx, id, digest, manifest.Permissions); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.CompleteActivation(ctx, id); err != nil {
				t.Fatal(err)
			}
			// Only the special direct-store path promises an empty view. Ordinary
			// disposable calls retain their existing snapshot-read behavior.
			if id == peopleIdentificationExtensionID {
				if err := os.WriteFile(filepath.Join(registry.extensionRoot(id), "data", "private.txt"), []byte("private-store"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for attempt := 0; attempt < 2; attempt++ {
				response, err := registry.InvokeCapability(ctx, id, "route", manifest.Routes[0], Invocation{
					Method: "GET", Subject: "reader", Role: "user", Payload: json.RawMessage(`{}`)})
				if err != nil || !response.OK {
					t.Fatalf("route failed: %+v %v", response, err)
				}
				var payload struct {
					Previous bool
					Private  string
				}
				if err := json.Unmarshal(response.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				if payload.Previous || payload.Private != "" {
					t.Errorf("route received persistent store contents: %+v", payload)
				}
				registry, err = NewRegistry(root)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(filepath.Join(registry.extensionRoot(id), "data", "retained.txt")); !os.IsNotExist(err) {
				t.Errorf("route persisted a file: %v", err)
			}
			var exported bytes.Buffer
			if err := registry.Export(ctx, id, &exported); err != nil {
				t.Fatal(err)
			}
			archive, err := zip.NewReader(bytes.NewReader(exported.Bytes()), int64(exported.Len()))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range archive.File {
				if entry.Name == "data/retained.txt" {
					t.Fatal("route write survived export/restart")
				}
			}
		})
	}
}

func TestGrantedPeopleStoreWritesSurviveRestartWithoutWorkspaceCopy(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{ID: peopleIdentificationExtensionID, Name: "Store Fixture", Version: "1.0.0", ContractRange: ContractVersion,
		Executable: "fixture.wasm", Permissions: []Permission{PermissionTasksRun}, Tasks: []string{"write"},
		Limits: Limits{TimeoutSeconds: testTimeoutSeconds(15), MaxConcurrentTasks: 1, MaxStorageBytes: 500 << 30, MaxResponseBytes: 4096}}
	digest := strings.Repeat("b", 64)
	if _, err := registry.Install(ctx, testOrigin, manifest, buildTestGuest(t, "storage-guest"), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		response, err := registry.InvokeCapability(ctx, manifest.ID, "task", "write", Invocation{Payload: json.RawMessage(`{}`)})
		if err != nil || !response.OK {
			t.Fatalf("authorized task: %+v %v", response, err)
		}
		var payload struct{ Previous bool }
		if err := json.Unmarshal(response.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Previous != (attempt == 1) {
			t.Fatalf("authorized store did not survive restart: %+v", payload)
		}
		entries, err := os.ReadDir(filepath.Join(registry.extensionRoot(manifest.ID), "runtime", "workspaces"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("direct store created copied workspaces: %v", entries)
		}
		registry, err = NewRegistry(root)
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(registry.extensionRoot(manifest.ID), "data", "retained.txt"))
	if err != nil || string(data) != "retained" {
		t.Fatalf("authorized write lost: %q %v", data, err)
	}
}
