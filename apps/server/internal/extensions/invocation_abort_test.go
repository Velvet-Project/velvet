package extensions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDisablePersistsAfterRealMalformedDirectInvocation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	manifest.ID = peopleIdentificationExtensionID
	manifest.Tasks = []string{"fail", "healthy"}
	digest := strings.Repeat("d", 64)
	if _, err = registry.Install(ctx, testOrigin, manifest, buildTestGuest(t, "abort-guest"), digest); err != nil {
		t.Fatal(err)
	}
	_, credential, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	request := Request{Version: ContractVersion, RequestID: "real-malformed", Kind: "task", Name: "fail", Payload: json.RawMessage(`{}`)}
	if _, err = NewRunner(registry).Invoke(ctx, manifest.ID, credential, PermissionTasksRun, request); err == nil {
		t.Fatal("malformed guest succeeded")
	}
	journal, err := os.ReadFile(registry.durableInvocationPath(manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(journal, []byte(`"phase":"module-pending"`)) {
		t.Fatalf("not a real module-pending journal: %s", journal)
	}
	disabled, err := registry.Disable(ctx, manifest.ID)
	if err != nil {
		t.Fatalf("Disable after real malformed guest must persist disabled authority: %v", err)
	}
	reopened, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	items, err := reopened.List(ctx)
	if err != nil || len(items) != 1 || items[0].State != StateDisabled {
		t.Fatalf("disabled authority lost on reopen: %+v %v", items, err)
	}
	repeated, err := reopened.Disable(ctx, manifest.ID)
	if err != nil || !repeated.UpdatedAt.Equal(disabled.UpdatedAt) {
		t.Fatalf("Disable retry changed generation: %+v %v", repeated, err)
	}
	after, err := os.ReadFile(registry.durableInvocationPath(manifest.ID))
	if err != nil || !bytes.Equal(journal, after) {
		t.Fatal("Disable changed journal bytes")
	}
	marker, err := os.ReadFile(filepath.Join(registry.extensionRoot(manifest.ID), "data", "partial.txt"))
	if err != nil || string(marker) != "preserved-direct-write" {
		t.Fatalf("direct marker changed: %q %v", marker, err)
	}
	if reopened.VerifyCredential(ctx, manifest.ID, credential, PermissionTasksRun) {
		t.Fatal("disabled credential accepted")
	}
	hash := sha256.Sum256(journal)
	input := AbortInvocationRequest{ExpectedDigest: disabled.Digest, ExpectedUpdatedAt: disabled.UpdatedAt, JournalToken: hex.EncodeToString(hash[:]), AcknowledgePreservedEffects: true}
	if _, err := reopened.AbortInvocation(ctx, manifest.ID, input); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Enable(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	request.Name = "healthy"
	request.RequestID = "after-abort"
	if response, err := NewRunner(reopened).Invoke(ctx, manifest.ID, credential, PermissionTasksRun, request); err != nil || !response.OK {
		t.Fatalf("same credential healthy control: %+v %v", response, err)
	}

}

func recoveryFixture(t *testing.T, payload []byte) (*Registry, Installation, AbortInvocationRequest) {
	t.Helper()
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	manifest.ID = peopleIdentificationExtensionID
	digest := strings.Repeat("e", 64)
	if _, err := registry.Install(ctx, testOrigin, manifest, []byte("never-executed"), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry.durableInvocationPath(manifest.ID), payload, 0600); err != nil {
		t.Fatal(err)
	}
	item, err := registry.Disable(ctx, manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(payload)
	return registry, item, AbortInvocationRequest{ExpectedDigest: item.Digest, ExpectedUpdatedAt: item.UpdatedAt, JournalToken: hex.EncodeToString(hash[:]), AcknowledgePreservedEffects: true}
}

func TestRecoveryInspectionDoesNotWaitForWorkspace(t *testing.T) {
	registry, item, _ := recoveryFixture(t, []byte(`{"phase":"module-pending"}`))
	lock := registry.workspaceLock(item.Manifest.ID)
	lock.Lock()
	defer lock.Unlock()
	result := make(chan *InvocationRecovery, 1)
	go func() {
		result <- registry.InspectInvocationRecovery(context.Background(), item)
	}()
	select {
	case inspection := <-result:
		if inspection != nil {
			t.Fatalf("busy workspace projected recovery: %+v", inspection)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("recovery inspection waited for a busy workspace")
	}
}

func TestAbortEvidenceAndExactRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, payload := range []string{`{"phase":"module-pending"}`, `{"phase":"broker-pending"}`, `{"phase":"resume"}`, `{"phase":"unknown"}`, `corrupt regular bytes`} {
		t.Run(payload, func(t *testing.T) {
			registry, item, input := recoveryFixture(t, []byte(payload))
			id := item.Manifest.ID
			if _, err := registry.Enable(ctx, id); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("Enable not fenced: %v", err)
			}
			if _, _, err := registry.Activate(ctx, id, item.Digest, item.Manifest.Permissions); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("Activate not fenced: %v", err)
			}
			if _, err := registry.CompleteActivation(ctx, id); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("completion not fenced: %v", err)
			}
			if err := registry.recordMigration(ctx, id, item.Digest, "20261106000000_probe"); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("ledger not fenced: %v", err)
			}
			replacement := item.Manifest
			replacement.Version = "2.0.0"
			if _, err := registry.Upgrade(ctx, testOrigin, replacement, []byte("replacement"), strings.Repeat("f", 64)); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("upgrade not fenced: %v", err)
			}
			if err := registry.Export(ctx, id, &bytes.Buffer{}); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("export not fenced: %v", err)
			}
			if err := registry.ImportOwnedData(ctx, id, strings.NewReader("invalid zip")); !errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("import not fenced: %v", err)
			}
			for _, remove := range []bool{false, true} {
				if err := registry.Uninstall(ctx, id, remove); !errors.Is(err, ErrRecoveryRequired) {
					t.Fatalf("uninstall not fenced: %v", err)
				}
			}
			if err := registry.ExportBackupPackage(ctx, id, &bytes.Buffer{}); err != nil {
				t.Fatalf("package-only export fenced: %v", err)
			}
			inspection := registry.InspectInvocationRecovery(ctx, item)
			if inspection == nil || inspection.JournalToken != input.JournalToken {
				t.Fatalf("missing diagnostic: %+v", inspection)
			}
			receipt, err := registry.AbortInvocation(ctx, id, input)
			if err != nil {
				t.Fatal(err)
			}
			if receipt.StateAtResolution != StateDisabled || receipt.Effects != "unknown_or_partial" {
				t.Fatalf("wrong receipt: %+v", receipt)
			}
			directory := filepath.Join(registry.root, "recovery", id, input.JournalToken)
			archived, err := os.ReadFile(filepath.Join(directory, "invocation.json"))
			if err != nil || string(archived) != payload {
				t.Fatalf("changed archive: %s %v", archived, err)
			}
			stored, err := os.ReadFile(filepath.Join(directory, "receipt.json"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(registry.durableInvocationPath(id)); !os.IsNotExist(err) {
				t.Fatalf("live fence remains: %v", err)
			}
			if _, err := registry.Enable(ctx, id); err != nil {
				t.Fatal(err)
			}
			again, err := registry.AbortInvocation(ctx, id, input)
			if err != nil || again != receipt {
				t.Fatalf("exact receipt retry after Enable: %+v %v", again, err)
			}
			after, _ := os.ReadFile(filepath.Join(directory, "receipt.json"))
			if !bytes.Equal(stored, after) {
				t.Fatal("completed receipt rewritten")
			}
			wrong := input
			wrong.ExpectedUpdatedAt = wrong.ExpectedUpdatedAt.Add(time.Nanosecond)
			if _, err := registry.AbortInvocation(ctx, id, wrong); !errors.Is(err, ErrRecoveryConflict) {
				t.Fatalf("wrong receipt precondition: %v", err)
			}
			if err := os.WriteFile(registry.durableInvocationPath(id), []byte(payload), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.AbortInvocation(ctx, id, input); !errors.Is(err, ErrRecoveryConflict) {
				t.Fatalf("old receipt cleared identical newer live evidence: %v", err)
			}
		})
	}
}

func TestAbortReplacesInertReceiptAfterLostRenameAndGenerationChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	registry, item, input := recoveryFixture(t, []byte("legacy malformed bytes"))
	receipt, err := registry.AbortInvocation(ctx, item.Manifest.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Enable(ctx, item.Manifest.ID); err != nil {
		t.Fatal(err)
	}
	// Model a lost rename, not a claim to simulate host power loss: the synced
	// receipt remains but the journal name is restored and its archive is absent.
	directory := filepath.Join(registry.root, "recovery", item.Manifest.ID, input.JournalToken)
	if err := os.Rename(filepath.Join(directory, "invocation.json"), registry.durableInvocationPath(item.Manifest.ID)); err != nil {
		t.Fatal(err)
	}
	disabled, err := registry.Disable(ctx, item.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.UpdatedAt.Equal(receipt.ExpectedUpdatedAt) {
		t.Fatal("fixture did not change generation")
	}
	wrong := input
	wrong.JournalToken = strings.Repeat("0", 64)
	wrong.ExpectedUpdatedAt = disabled.UpdatedAt
	if _, err := registry.AbortInvocation(ctx, item.Manifest.ID, wrong); !errors.Is(err, ErrRecoveryConflict) {
		t.Fatalf("wrong token accepted: %v", err)
	}
	if _, err := registry.AbortInvocation(ctx, item.Manifest.ID, input); !errors.Is(err, ErrRecoveryConflict) {
		t.Fatalf("old generation accepted: %v", err)
	}
	input.ExpectedUpdatedAt = disabled.UpdatedAt
	retry, err := registry.AbortInvocation(ctx, item.Manifest.ID, input)
	if err != nil || !retry.ExpectedUpdatedAt.Equal(disabled.UpdatedAt) {
		t.Fatalf("inert receipt bricked new generation: %+v %v", retry, err)
	}
}

func TestAbortRefusesUnsafeEvidenceWithoutRepair(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"absent-data", "symlink-data", "protected", "dangling-protected", "dangling-journal", "linked-journal", "journal-directory", "archive-directory", "archive-link", "missing-evidence", "wrong-token", "wrong-time", "no-ack", "busy"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			payload := []byte("unparseable evidence")
			registry, item, input := recoveryFixture(t, payload)
			id := item.Manifest.ID
			data := filepath.Join(registry.extensionRoot(id), "data")
			previous := filepath.Join(registry.extensionRoot(id), "runtime", "previous-data")
			if err := os.MkdirAll(previous, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(previous, "only-store"), []byte("only store"), 0600); err != nil {
				t.Fatal(err)
			}
			protected, _ := registry.protectedRestorePaths(id)
			switch scenario {
			case "absent-data":
				if err := os.RemoveAll(data); err != nil {
					t.Fatal(err)
				}
			case "symlink-data":
				os.RemoveAll(data)
				if err := os.Symlink(previous, data); err != nil {
					t.Fatal(err)
				}
			case "protected":
				if err := os.WriteFile(protected, []byte(`{"version":"protected-extension-restore-v1","phase":"prepared"}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "dangling-protected":
				if err := os.Symlink("absent", protected); err != nil {
					t.Fatal(err)
				}
			case "dangling-journal", "linked-journal", "journal-directory", "missing-evidence":
				os.Remove(registry.durableInvocationPath(id))
				switch scenario {
				case "dangling-journal":
					os.Symlink("absent", registry.durableInvocationPath(id))
				case "linked-journal":
					os.Symlink(filepath.Join(previous, "only-store"), registry.durableInvocationPath(id))
				case "journal-directory":
					os.Mkdir(registry.durableInvocationPath(id), 0700)
				}
			case "archive-directory", "archive-link":
				directory := filepath.Join(registry.root, "recovery", id, input.JournalToken)
				os.MkdirAll(directory, 0700)
				if scenario == "archive-directory" {
					os.Mkdir(filepath.Join(directory, "invocation.json"), 0700)
				} else {
					os.Symlink(registry.durableInvocationPath(id), filepath.Join(directory, "invocation.json"))
				}
			case "wrong-token":
				input.JournalToken = strings.Repeat("0", 64)
			case "wrong-time":
				input.ExpectedUpdatedAt = input.ExpectedUpdatedAt.Add(time.Nanosecond)
			case "no-ack":
				input.AcknowledgePreservedEffects = false
			case "busy":
				runner := registry.sharedRunner()
				runner.admit(id, 1)
				defer runner.release(id)
			}
			if scenario == "protected" || scenario == "dangling-protected" {
				if err := registry.Export(ctx, id, &bytes.Buffer{}); !errors.Is(err, ErrRecoveryRequired) {
					t.Fatalf("export recovered protected restore before invocation fence: %v", err)
				}
				if err := registry.Uninstall(ctx, id, true); !errors.Is(err, ErrRecoveryRequired) {
					t.Fatalf("uninstall crossed invocation fence: %v", err)
				}
			}
			if scenario == "dangling-journal" || scenario == "linked-journal" || scenario == "journal-directory" {
				if _, err := registry.Enable(ctx, id); !errors.Is(err, ErrRecoveryRequired) {
					t.Fatalf("nonregular/dangling journal did not fence Enable: %v", err)
				}
				if _, _, err := registry.readDurableInvocation(item, StateDisabled); err == nil {
					t.Fatal("executable recovery followed or ignored unsafe journal")
				}
			}
			before, statErr := os.Lstat(registry.durableInvocationPath(id))
			_, err := registry.AbortInvocation(ctx, id, input)
			expected := ErrRecoveryConflict
			if scenario == "no-ack" {
				expected = ErrInvalidRecovery
			}
			if scenario == "busy" {
				expected = ErrRecoveryBusy
			}
			if !errors.Is(err, expected) {
				t.Fatalf("%s: expected %v, got %v", scenario, expected, err)
			}
			after, afterErr := os.Lstat(registry.durableInvocationPath(id))
			if statErr == nil && (afterErr != nil || !os.SameFile(before, after)) {
				t.Fatal("refusal changed live evidence")
			}
			if scenario == "absent-data" {
				if _, err := os.Lstat(data); !os.IsNotExist(err) {
					t.Fatal("abort created empty data")
				}
			}
			marker, err := os.ReadFile(filepath.Join(previous, "only-store"))
			if err != nil || string(marker) != "only store" {
				t.Fatal("abort changed previous store")
			}
			if scenario != "missing-evidence" && scenario != "wrong-token" && scenario != "wrong-time" && scenario != "no-ack" && scenario != "busy" && !strings.HasPrefix(scenario, "archive") {
				projection := registry.InspectInvocationRecovery(ctx, item)
				if projection == nil || projection.Status != "invalid" || projection.JournalToken != "" {
					t.Fatalf("unsafe evidence actionable: %+v", projection)
				}
			}
		})
	}
}

func waitRecoveryCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Duration(testTimeoutSeconds(15)) * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("fixture schedule was not observed")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestQueuedAdmissionRejectsDisabledAuthorityBeforeRecovery(t *testing.T) {
	// Mutexes are not FIFO. Observe admission and the actual returned authority
	// rejection; retry bounded scratch schedules if Disable loses the race.
	guest := buildTestGuest(t, "abort-guest")
	for attempt := 0; attempt < 12; attempt++ {
		registry, item, _ := recoveryFixture(t, []byte("temporary journal"))
		enabled, err := func() (Installation, error) {
			// Restore enabled authority solely to set up the pre-existing fence. Enable
			// correctly refuses this fixture, so publish the captured row under lock.
			registry.mu.Lock()
			defer registry.mu.Unlock()
			items, err := registry.load()
			if err != nil {
				return Installation{}, err
			}
			items[0].State = StateEnabled
			items[0].UpdatedAt = time.Now().UTC()
			return items[0], registry.save(items)
		}()
		if err != nil {
			t.Fatal(err)
		}
		module := filepath.Join(registry.extensionRoot(item.Manifest.ID), "package", item.Digest, item.Manifest.Executable)
		if err := os.Chmod(module, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(module, guest, 0o600); err != nil {
			t.Fatal(err)
		}
		// A call is admitted only once its module is compiled, which the time limit below is not for.
		if err := registry.compiler.wait(t.Context(), item.Manifest, module, registry.compilationCacheDir(), func() bool { return true }); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		request := Request{Version: ContractVersion, RequestID: "prior", Kind: "task", Name: "fail", Payload: json.RawMessage(`{}`)}
		if err := registry.writeDurableInvocation(enabled, StateEnabled, filepath.Join(registry.extensionRoot(item.Manifest.ID), "runtime", "workspaces", "queued"), "module-pending", request, nil); err != nil {
			cancel()
			t.Fatal(err)
		}
		journalBefore, err := os.ReadFile(registry.durableInvocationPath(item.Manifest.ID))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		credential, err := registry.runtimeCredential(ctx, item.Manifest.ID)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		lock := registry.workspaceLock(item.Manifest.ID)
		lock.Lock()
		disabled := make(chan error, 1)
		go func() { _, err := registry.Disable(ctx, item.Manifest.ID); disabled <- err }()
		// Give the first lock waiter a chance to queue. Correctness is established
		// below from active admission and an exact stale-authority rejection.
		time.Sleep(3 * time.Millisecond)
		invoked := make(chan error, 1)
		go func() {
			_, err := NewRunner(registry).Invoke(ctx, item.Manifest.ID, credential, PermissionTasksRun, Request{Version: ContractVersion, RequestID: "queued", Kind: "task", Name: "rebuild", Payload: json.RawMessage(`{}`)})
			invoked <- err
		}()
		runner := registry.sharedRunner()
		waitRecoveryCondition(t, func() bool { runner.mu.Lock(); defer runner.mu.Unlock(); return runner.active[item.Manifest.ID] == 1 })
		lock.Unlock()
		disableErr := <-disabled
		invokeErr := <-invoked
		cancel()
		if disableErr != nil {
			t.Fatal(disableErr)
		}
		// If Invoke won, its valid journal runs the guest and writes a marker.
		// That schedule cannot prove the stale-admission guard.
		if _, markerErr := os.Lstat(filepath.Join(registry.extensionRoot(item.Manifest.ID), "data", "partial.txt")); markerErr == nil || invokeErr != ErrInvalid {
			continue
		} else if !os.IsNotExist(markerErr) {
			t.Fatal(markerErr)
		}
		items, err := registry.List(context.Background())
		if err != nil || items[0].State != StateDisabled || !items[0].UpdatedAt.After(enabled.UpdatedAt) {
			t.Fatalf("Disable did not commit: %v %v", items, err)
		}
		journal, err := os.ReadFile(registry.durableInvocationPath(item.Manifest.ID))
		if err != nil || !bytes.Equal(journal, journalBefore) {
			t.Fatal("stale call touched journal")
		}
		if _, err := os.Lstat(filepath.Join(registry.extensionRoot(item.Manifest.ID), "runtime", "workspaces")); !os.IsNotExist(err) {
			t.Fatalf("stale call prepared workspace: %v", err)
		}
		return
	}
	t.Fatal("could not observe Disable winning the bounded lock schedule")
}

func TestAbortBusyLetsRealNonpersistingWorkerDrain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(testTimeoutSeconds(30))*time.Second)
	defer cancel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	manifest.ID = peopleIdentificationExtensionID
	digest := strings.Repeat("a", 64)
	if _, err := registry.Install(ctx, testOrigin, manifest, buildTestGuest(t, "abort-guest"), digest); err != nil {
		t.Fatal(err)
	}
	_, credential, err := registry.Activate(ctx, manifest.ID, digest, []Permission{PermissionCatalogRead, PermissionTasksRun})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(registry.extensionRoot(manifest.ID), "package", digest, manifest.Executable)
	gate := module + ".test-continuation-gate"
	if err := os.WriteFile(gate, []byte("pause real worker"), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(gate)
	done := make(chan error, 1)
	go func() {
		_, err := NewRunner(registry).Invoke(ctx, manifest.ID, credential, PermissionCatalogRead, Request{Version: ContractVersion, RequestID: "nonpersistent", Kind: "route", Name: manifest.Routes[0], Payload: json.RawMessage(`{}`)})
		done <- err
	}()
	waitRecoveryCondition(t, func() bool { _, err := os.Stat(gate + ".ready"); return err == nil })
	journal := []byte(`{"phase":"broker-pending"}`)
	if err := os.WriteFile(registry.durableInvocationPath(manifest.ID), journal, 0600); err != nil {
		t.Fatal(err)
	}
	disabled, err := registry.Disable(ctx, manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(journal)
	input := AbortInvocationRequest{ExpectedDigest: disabled.Digest, ExpectedUpdatedAt: disabled.UpdatedAt, JournalToken: hex.EncodeToString(hash[:]), AcknowledgePreservedEffects: true}
	if _, err := registry.AbortInvocation(ctx, manifest.ID, input); !errors.Is(err, ErrRecoveryBusy) {
		t.Fatalf("active worker did not report busy: %v", err)
	}
	os.Remove(gate)
	select {
	case err := <-done:
		if err != ErrInvalid {
			t.Fatalf("stale worker published: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("busy abort retained a lock needed to drain")
	}
	if _, err := registry.AbortInvocation(ctx, manifest.ID, input); err != nil {
		t.Fatalf("drained worker remained busy: %v", err)
	}
}

func TestEnabledAndMigratingInvocationRetainAutomaticRecovery(t *testing.T) {
	guest := buildTestGuest(t, "abort-guest")
	for _, state := range []State{StateEnabled, StateMigrating} {
		t.Run(string(state), func(t *testing.T) {
			ctx := context.Background()
			registry, err := NewRegistry(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			manifest := testManifest()
			manifest.ID = peopleIdentificationExtensionID
			manifest.Tasks = []string{"healthy"}
			digest := strings.Repeat("c", 64)
			item, err := registry.Install(ctx, testOrigin, manifest, guest, digest)
			if err != nil {
				t.Fatal(err)
			}
			item, credential, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions)
			if err != nil {
				t.Fatal(err)
			}
			if state == StateEnabled {
				item, err = registry.CompleteActivation(ctx, manifest.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			kind := "task"
			if state == StateMigrating {
				kind = "migration"
			}
			request := Request{Version: ContractVersion, RequestID: "interrupted-healthy", Kind: kind, Name: "healthy", Payload: json.RawMessage(`{}`)}
			data := filepath.Join(registry.extensionRoot(manifest.ID), "data")
			if err := registry.writeDurableInvocation(item, state, data, "module-pending", request, nil); err != nil {
				t.Fatal(err)
			}
			if projection := registry.InspectInvocationRecovery(ctx, item); projection != nil {
				t.Fatalf("healthy authority exposed abort: %+v", projection)
			}
			request.RequestID = "next-healthy"
			if result, err := NewRunner(registry).Invoke(ctx, manifest.ID, credential, PermissionTasksRun, request); err != nil || !result.OK {
				t.Fatalf("current recovery changed: %+v %v", result, err)
			}
			if _, err := os.Lstat(registry.durableInvocationPath(manifest.ID)); !os.IsNotExist(err) {
				t.Fatalf("recovery left live journal: %v", err)
			}
		})
	}
}

func TestFailedApprovalStaysPendingAfterAbortAndTwoMigrationsStillApprove(t *testing.T) {
	guest := buildTestGuest(t, "abort-guest")
	for _, fail := range []bool{true, false} {
		t.Run(map[bool]string{true: "failed-migration", false: "two-migrations"}[fail], func(t *testing.T) {
			ctx := context.Background()
			registry, err := NewRegistry(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			manifest := testManifest()
			manifest.ID = peopleIdentificationExtensionID
			manifest.Tasks = []string{"fail", "healthy"}
			task := "healthy"
			if fail {
				task = "fail"
			}
			manifest.Migrations = []Migration{{ID: "20261106000000_first", Task: task}, {ID: "20261106000001_second", Task: "healthy"}}
			digest := strings.Repeat("c", 64)
			if _, err := registry.Install(ctx, testOrigin, manifest, guest, digest); err != nil {
				t.Fatal(err)
			}
			_, err = registry.Approve(ctx, manifest.ID, digest, manifest.Permissions)
			if !fail {
				if err != nil {
					t.Fatal(err)
				}
				items, _ := registry.List(ctx)
				if items[0].State != StateEnabled || len(items[0].AppliedMigrations) != 2 {
					t.Fatalf("two-migration control: %+v", items)
				}
				return
			}
			if err == nil {
				t.Fatal("malformed migration approved")
			}
			items, err := registry.List(ctx)
			if err != nil || items[0].State != StateDisabled || len(items[0].AppliedMigrations) != 0 {
				t.Fatalf("failed approval authority: %+v %v", items, err)
			}
			item := items[0]
			journal, err := os.ReadFile(registry.durableInvocationPath(manifest.ID))
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(journal)
			input := AbortInvocationRequest{ExpectedDigest: item.Digest, ExpectedUpdatedAt: item.UpdatedAt, JournalToken: hex.EncodeToString(hash[:]), AcknowledgePreservedEffects: true}
			if _, err := registry.AbortInvocation(ctx, manifest.ID, input); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.Enable(ctx, manifest.ID); !errors.Is(err, ErrConflict) {
				t.Fatalf("Enable bypassed pending migration after abort: %v", err)
			}
		})
	}
}

func TestAbortPreparedReceiptResumesAndSurvivesRuntimeRemoval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	payload := []byte("readable corrupt journal")
	registry, item, input := recoveryFixture(t, payload)
	id := item.Manifest.ID
	receipt, err := registry.AbortInvocation(ctx, id, input)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(registry.root, "recovery", id, input.JournalToken)
	stored, err := os.ReadFile(filepath.Join(directory, "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Exact pre-rename cut: journal present, already synced receipt, same row.
	if err := os.Rename(filepath.Join(directory, "invocation.json"), registry.durableInvocationPath(id)); err != nil {
		t.Fatal(err)
	}
	temporary := filepath.Join(directory, ".receipt-interrupted")
	if err := os.WriteFile(temporary, []byte("incomplete receipt"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewRegistry(registry.root)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.AbortInvocation(ctx, id, input)
	if err != nil || again != receipt {
		t.Fatalf("prepared exact retry: %+v %v", again, err)
	}
	if _, err := os.Lstat(temporary); !os.IsNotExist(err) {
		t.Fatalf("incomplete receipt temp retained: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(directory, "receipt.json"))
	if !bytes.Equal(stored, after) {
		t.Fatal("exact prepared receipt rewritten")
	}
	replacement := item.Manifest
	replacement.Version = "2.0.0"
	if _, err := reopened.Upgrade(ctx, testOrigin, replacement, []byte("upgraded package"), strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if result, err := reopened.AbortInvocation(ctx, id, input); err != nil || result != receipt {
		t.Fatalf("retry after Upgrade: %+v %v", result, err)
	}
	if err := reopened.Uninstall(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if result, err := reopened.AbortInvocation(ctx, id, input); err != nil || result != receipt {
		t.Fatalf("retry after runtime removal: %+v %v", result, err)
	}
	if _, err := os.Lstat(filepath.Join(registry.extensionRoot(id), "runtime")); !os.IsNotExist(err) {
		t.Fatal("historical retry recreated runtime")
	}
}

func TestAbortRefusesLegacyMissingLiveDataWithoutMovingAnyTree(t *testing.T) {
	t.Parallel()
	registry, item, input := recoveryFixture(t, []byte("initial evidence"))
	id := item.Manifest.ID
	root := registry.extensionRoot(id)
	previous := filepath.Join(root, "runtime", "previous-data")
	workspace := filepath.Join(root, "runtime", "workspaces", "legacy-workspace")
	for _, directory := range []string{previous, workspace} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "retained"), []byte(directory), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, "data")); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(durableInvocationJournal{Version: durableInvocationJournalVersion, ExtensionID: id, PackageDigest: item.Digest,
		Installation: item.UpdatedAt.Add(-time.Second), ExpectedState: StateEnabled, Workspace: "legacy-workspace", Phase: "resume",
		Request: Request{Version: ContractVersion, RequestID: "legacy-interrupted", Kind: "task", Name: "rebuild", Payload: json.RawMessage(`{}`)}})
	if err != nil {
		t.Fatal(err)
	}
	name := registry.durableInvocationPath(id)
	if err := os.WriteFile(name, payload, 0600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(payload)
	input.JournalToken = hex.EncodeToString(hash[:])
	paths := []string{name, previous, workspace, filepath.Join(previous, "retained"), filepath.Join(workspace, "retained")}
	infos := make([]os.FileInfo, len(paths))
	for index, name := range paths {
		infos[index], err = os.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registry.AbortInvocation(context.Background(), id, input); !errors.Is(err, ErrRecoveryConflict) {
		t.Fatalf("legacy absent-data abort: %v", err)
	}
	for index, name := range paths {
		after, err := os.Lstat(name)
		if err != nil || !os.SameFile(infos[index], after) || !infos[index].ModTime().Equal(after.ModTime()) {
			t.Fatalf("abort changed %s: %v", name, err)
		}
	}
	after, err := os.ReadFile(name)
	if err != nil || !bytes.Equal(after, payload) {
		t.Fatal("legacy journal changed")
	}
	if _, err := os.Lstat(filepath.Join(root, "data")); !os.IsNotExist(err) {
		t.Fatal("legacy abort manufactured empty live data")
	}
}

func TestDisableDoesNotApproveAnAwaitingReviewInstallation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	item, err := registry.Install(ctx, testOrigin, manifest, []byte("not-executed"), strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Disable(ctx, manifest.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("Disable bypassed review: %v", err)
	}
	if _, err := registry.Enable(ctx, manifest.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("Enable bypassed review: %v", err)
	}
	items, err := registry.List(ctx)
	if err != nil || len(items) != 1 || items[0].State != StateAwaitingReview || items[0].CredentialDigest != "" || !items[0].UpdatedAt.Equal(item.UpdatedAt) {
		t.Fatalf("review authority changed: %+v %v", items, err)
	}
}

func TestPermanentUninstallPurgesRawEvidenceAndOldAbortConflicts(t *testing.T) {
	t.Parallel()
	registry, item, input := recoveryFixture(t, []byte("sensitive raw journal"))
	ctx := context.Background()
	if _, err := registry.AbortInvocation(ctx, item.Manifest.ID, input); err != nil {
		t.Fatal(err)
	}
	if err := registry.Uninstall(ctx, item.Manifest.ID, true); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(registry.root, "recovery", item.Manifest.ID, input.JournalToken, "invocation.json")
	if _, err := os.Lstat(archive); !os.IsNotExist(err) {
		t.Fatalf("permanent uninstall retained raw journal: %v", err)
	}
	if _, err := registry.AbortInvocation(ctx, item.Manifest.ID, input); !errors.Is(err, ErrRecoveryConflict) {
		t.Fatalf("purged evidence retry must conflict: %v", err)
	}
}
