package extensions

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain-only synchronization. Execute the real guest and retain its actual
// response, then pause delivery to Runner. The marker is next to the immutable
// module, outside the copied/deleted workspace; no production hook is needed.
func runTestWorkerCommand(arguments []string) error {
	positional, _, err := parseWorkerArguments(arguments)
	if err != nil || len(positional) < 2 || positional[1] == compileOnly { // No guest runs then.
		return RunWorkerCommand(context.Background(), arguments, os.Stdin, os.Stdout, os.Stderr)
	}
	gate := positional[0] + ".test-continuation-gate"
	if _, err := os.Stat(gate); os.IsNotExist(err) {
		return RunWorkerCommand(context.Background(), arguments, os.Stdin, os.Stdout, os.Stderr)
	}
	var stdout bytes.Buffer
	if err := RunWorkerCommand(context.Background(), arguments, os.Stdin, &stdout, os.Stderr); err != nil {
		return err
	}
	if err := os.WriteFile(gate+".ready", []byte("guest-completed"), 0o600); err != nil {
		return err
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(gate); os.IsNotExist(err) {
			break
		} else if err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return errors.New("test continuation gate timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, err = os.Stdout.Write(stdout.Bytes())
	return err
}

func TestLazyHTTPBrokerRejectsCapturedAAfterBApproval(t *testing.T) {
	manifestA := metadataFixtureManifest()
	fixture := newMetadataFixture(t, manifestA, []Permission{PermissionHTTPFetch})
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(testTimeoutSeconds(30))*time.Second)
	defer cancel()
	items, err := fixture.registry.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	itemA := items[findInstallation(items, manifestA.ID)]
	moduleA := filepath.Join(fixture.registry.extensionRoot(manifestA.ID), "package", itemA.Digest, manifestA.Executable)
	gate := moduleA + ".test-continuation-gate"
	if err := os.WriteFile(gate, []byte("pause"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(gate); _ = os.Remove(gate + ".ready") })
	type completed struct {
		result MetadataProviderResult
		err    error
	}
	// A already has a Core-bound dummy credential but only HTTPFetch authority.
	resultA := make(chan completed, 1)
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		result, err := fixture.registry.InvokeMetadataProvider(ctx, metadataFixtureID, metadataCall("fetch", "selected-by-a", "a-row-secret"))
		resultA <- completed{result, err}
	}()
	defer func() {
		_ = os.Remove(gate)
		cancel()
		select {
		case <-doneA:
		case <-time.After(5 * time.Second):
		}
	}()
	for {
		if _, err := os.Stat(gate + ".ready"); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case completed := <-resultA:
			t.Fatalf("A did not reach its real guest continuation: %+v %v", completed.result, completed.err)
		case <-ctx.Done():
			t.Fatal("A never reached its guest continuation")
		case <-time.After(5 * time.Millisecond):
		}
	}
	manifestB := manifestA
	manifestB.Version = "1.2.4"
	digestB := strings.Repeat("b", 64)
	module, err := os.ReadFile(moduleA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.registry.Upgrade(ctx, testOrigin, manifestB, module, digestB); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixture.registry.Activate(ctx, manifestB.ID, digestB, []Permission{PermissionHTTPFetch, PermissionProviderCredential}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.registry.CompleteActivation(ctx, manifestB.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	select {
	case completed := <-resultA:
		if !errors.Is(completed.err, ErrMetadataProviderFailed) {
			t.Errorf("stale A was not rejected: %+v %v", completed.result, completed.err)
		}
	case <-ctx.Done():
		t.Fatal("A invocation did not finish")
	}
	seenA := fixture.seen()
	if len(seenA) != 0 {
		t.Errorf("stale A crossed B's approval: recorder got %d request(s), first URL=%s credential=%q", len(seenA), seenA[0].URL, seenA[0].Header.Get("Authorization"))
	}
	resultB, err := fixture.registry.InvokeMetadataProvider(ctx, metadataFixtureID, metadataCall("fetch", "selected-by-b", "b-row-secret"))
	if err != nil || resultB.Outcome != MetadataOutcomeMatched {
		t.Fatalf("fresh B control: %+v %v", resultB, err)
	}
	seen := fixture.seen()
	if len(seen) != len(seenA)+1 || seen[len(seen)-1].URL.Path != "/lookup/selected-by-b" || seen[len(seen)-1].Header.Get("Authorization") != "Bearer b-row-secret" {
		t.Fatalf("fresh B did not retain its own broker authority: %v", seen)
	}
}
