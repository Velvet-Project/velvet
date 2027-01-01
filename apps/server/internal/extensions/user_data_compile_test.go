package extensions

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// userDataServer has User Data installed and enabled, and has compiled nothing. compiled receives each version that is asked
// for; its compile ends once letGo is closed, or when it is canceled, which ended receives.
func userDataServer(t *testing.T) (registry *Registry, compiled chan string, letGo chan struct{}, ended chan error) {
	t.Helper()
	compiled, letGo, ended = make(chan string, 8), make(chan struct{}), make(chan error, 8)
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry.compiler.compile = func(ctx context.Context, module, _ string, _ Limits) error {
		compiled <- module
		select {
		case <-letGo:
		case <-ctx.Done():
		}
		ended <- ctx.Err()
		return ctx.Err()
	}
	t.Cleanup(func() { _ = registry.Close() })
	approveUserData(t, registry, "1.0.0")
	return registry, compiled, letGo, ended
}

func approveUserData(t *testing.T, registry *Registry, version string) (digest string) {
	t.Helper()
	manifest, wasm, digest := compilePlugin(t, version)
	manifest.ID, manifest.Migrations = UserDataPluginID, nil
	var err error
	if version == "1.0.0" {
		if _, err = registry.Install(t.Context(), BundledOrigin(), manifest, wasm, digest); err == nil {
			_, err = registry.Approve(t.Context(), manifest.ID, digest, manifest.Permissions)
		}
	} else {
		_, err = registry.ApplyUpdate(t.Context(), BundledOrigin(), manifest, wasm, digest, manifest.Permissions)
	}
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func nothingCompiled(t *testing.T, registry *Registry, compiled chan string, when string) {
	t.Helper()
	registry.compiler.mu.Lock()
	defer registry.compiler.mu.Unlock()
	if len(compiled) != 0 || registry.compiler.current != nil || len(registry.compiler.waiting) != 0 {
		t.Fatal("it compiles", when)
	}
}

func TestUserDataIsCompiledBeforeAnyoneAsks(t *testing.T) {
	registry, compiled, letGo, ended := userDataServer(t)
	nothingCompiled(t, registry, compiled, "before the server runs")
	registry.StartDelivery()
	module := <-compiled
	// Whoever asks meanwhile waits for the same compile.
	asked := inBackground(func() error {
		return registry.compiler.wait(t.Context(), Manifest{ID: UserDataPluginID}, module, "cache", func() bool { return false })
	})
	close(letGo)
	if err := errors.Join(<-ended, <-asked); err != nil {
		t.Fatal(err)
	}
	digest := approveUserData(t, registry, "1.1.0")
	if module := <-compiled; !strings.Contains(module, digest) {
		t.Fatal("not the new version:", module)
	}
	if err := <-ended; err != nil || len(compiled) != 0 {
		t.Fatal(err, len(compiled), "more compiles")
	}
}

func TestAStopEndsTheCompileNobodyAskedFor(t *testing.T) {
	registry, compiled, _, ended := userDataServer(t)
	registry.StartDelivery()
	<-compiled
	_ = registry.Close()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestOnlyEnabledUserDataIsCompiledUnasked(t *testing.T) {
	registry, compiled, _, _ := userDataServer(t)
	if _, err := registry.Disable(t.Context(), UserDataPluginID); err != nil {
		t.Fatal(err)
	}
	manifest, wasm, digest := compilePlugin(t, "1.0.0")
	if _, err := registry.Install(t.Context(), uploadOrigin, manifest, wasm, digest); err != nil {
		t.Fatal(err)
	}
	registry.StartDelivery()
	if _, err := registry.Approve(t.Context(), manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	registry.compileUserData()
	nothingCompiled(t, registry, compiled, "another plugin, or a disabled one")
}

// A compile nobody asked for can fail because of its moment. That must not cost who asks first.
func TestAFailureNobodyWaitedForCausesNoPause(t *testing.T) {
	for _, joined := range []bool{false, true} {
		registry, _, _, _ := userDataServer(t)
		begun, result := make(chan bool, 8), make(chan error)
		registry.compiler.compile = func(context.Context, string, string, Limits) error {
			begun <- true
			return <-result
		}
		items, err := registry.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		module := filepath.Join(registry.extensionRoot(UserDataPluginID), "package", items[0].Digest, items[0].Manifest.Executable)
		ask := func() error {
			return registry.compiler.wait(t.Context(), items[0].Manifest, module, "cache", func() bool { return true })
		}
		failed := errors.New("not enough memory")
		registry.StartDelivery()
		<-begun
		if joined {
			asked := inBackground(ask)
			waitRecoveryCondition(t, func() bool {
				registry.compiler.mu.Lock()
				defer registry.compiler.mu.Unlock()
				return registry.compiler.current != nil && !registry.compiler.current.speculative
			})
			// A late startup or approval hook must not mark a joined job speculative again.
			registry.compileUserData()
			result <- failed
			if err := <-asked; !errors.Is(err, failed) {
				t.Fatal(err)
			}
			// Somebody met it, so the pause counts, as after any other compile.
			if err := ask(); !errors.Is(err, failed) || len(begun) != 0 {
				t.Fatal(err, len(begun), "more compiles")
			}
			continue
		}
		result <- failed
		waitRecoveryCondition(t, func() bool {
			registry.compiler.mu.Lock()
			defer registry.compiler.mu.Unlock()
			return registry.compiler.current == nil
		})
		first := inBackground(ask)
		select {
		case <-begun:
		case err := <-first:
			t.Fatal("it is not tried again:", err)
		}
		result <- nil
		if err := <-first; err != nil {
			t.Fatal(err)
		}
	}
}
