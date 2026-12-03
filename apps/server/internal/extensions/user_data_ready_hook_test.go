package extensions

import (
	"context"
	"encoding/hex"
	"sync/atomic"
	"testing"
)

func TestUserDataReadyHookFiresWhenThePluginIsUsable(t *testing.T) {
	t.Parallel()
	wasm := buildExampleWASM(t, "home-rails-fake")
	digest := hex.EncodeToString(make([]byte, 32))

	ungranted, calls := registryWithUserDataHook(t)
	other := userDataProviderManifest("app.example.other")
	if _, err := ungranted.Install(context.Background(), testOrigin, other, wasm, digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ungranted.Activate(context.Background(), other.ID, digest, []Permission{PermissionUserData}); err != nil {
		t.Fatal(err)
	}
	if _, err := ungranted.CompleteActivation(context.Background(), other.ID); err != nil {
		t.Fatal(err)
	}
	manifest := userDataProviderManifest(UserDataPluginID)
	if _, err := ungranted.Install(context.Background(), testOrigin, manifest, wasm, digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ungranted.Activate(context.Background(), manifest.ID, digest, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ungranted.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ungranted.Disable(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ungranted.Enable(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("hook fired %d times without a usable user-data plugin", got)
	}

	granted, calls := registryWithUserDataHook(t)
	if _, err := granted.Install(context.Background(), testOrigin, manifest, wasm, digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := granted.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData}); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("activation fired the hook before the plugin was enabled: %d", got)
	}
	if _, err := granted.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("completing activation fired the hook %d times", got)
	}
	if _, err := granted.Disable(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("disable fired the hook: %d", got)
	}
	if _, err := granted.Enable(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("enable fired the hook %d times, want 2", got)
	}
}

func registryWithUserDataHook(t *testing.T) (*Registry, *atomic.Int32) {
	t.Helper()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	calls := &atomic.Int32{}
	registry.SetUserDataReadyHook(func() { calls.Add(1) })
	return registry, calls
}
