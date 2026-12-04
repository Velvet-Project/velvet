package extensions_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/extensionrelationships"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type abortBrokerAudit struct{ attempts int }

func (audit *abortBrokerAudit) RecordExtensionBrokerAudit(_ context.Context, event extensionbroker.AuditEvent) error {
	if event.Outcome == "attempted" {
		audit.attempts++
	}
	return nil
}

func TestAbortPreservesRealCommittedRelationshipWithoutReplay(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	module := filepath.Join(t.TempDir(), "guest.wasm")
	command := exec.CommandContext(ctx, "go", "build", "-o", module, "./testdata/abort-broker-guest")
	command.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v %s", err, output)
	}
	executable, err := os.ReadFile(module)
	if err != nil {
		t.Fatal(err)
	}
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "partial-batch"}[partial], func(t *testing.T) {
			database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scratch"})
			if err != nil {
				t.Fatal(err)
			}
			source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Scratch", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "one.jpg", SHA256: strings.Repeat("1", 64), Size: 12, ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
				t.Fatal(err)
			}
			locations, err := database.ListFileLocations(ctx, library.ID)
			if err != nil || len(locations) != 1 {
				t.Fatalf("locations: %v %v", locations, err)
			}
			image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID, BlobID: locations[0].BlobID, IdentityNamespace: "fixture", IdentityKey: "one", Title: "Scratch"})
			if err != nil {
				t.Fatal(err)
			}
			performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Scratch person"})
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			registry, err := extensions.NewRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			broker, err := extensionrelationships.NewBroker(database)
			if err != nil {
				t.Fatal(err)
			}
			mux := extensions.NewCapabilityMux()
			if err := mux.Register(extensions.BrokerRelationshipProposalWrite, broker.Operations()...); err != nil {
				t.Fatal(err)
			}
			registry.SetCapabilityMux(mux)
			audit := &abortBrokerAudit{}
			registry.SetCapabilityAuditRecorder(audit)
			manifest := extensions.Manifest{ID: "app.velvetproject.people-identification", Name: "Abort fixture", Version: "1.0.0", ContractRange: extensions.ContractVersion, Executable: "fixture.wasm",
				Permissions: []extensions.Permission{extensions.PermissionTasksRun}, Tasks: []string{"mutate"}, RequiredBrokers: []extensions.BrokerCapability{extensions.BrokerRelationshipProposalWrite},
				Limits: extensions.Limits{TimeoutSeconds: 30, MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
			digest := strings.Repeat("a", 64)
			if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, executable, digest); err != nil {
				t.Fatal(err)
			}
			if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
				t.Fatal(err)
			}
			proposals := []map[string]any{{"libraryId": library.ID, "targetKind": "image", "targetId": image.ID, "entityId": performer.ID, "detectionId": "face-one", "evidenceDigest": strings.Repeat("b", 64), "confidence": .99, "separation": .4, "status": "auto_apply_requested"}}
			if partial {
				proposals = append(proposals, map[string]any{"libraryId": library.ID, "targetKind": "image", "targetId": "absent-image", "entityId": performer.ID, "detectionId": "face-two", "evidenceDigest": strings.Repeat("c", 64), "confidence": .99, "separation": .4, "status": "auto_apply_requested"})
			}
			payload, _ := json.Marshal(map[string]any{"proposals": proposals})
			if _, err := registry.InvokeCapability(ctx, manifest.ID, "task", "mutate", extensions.Invocation{Payload: payload}); err == nil {
				t.Fatal("guest should fail after real broker commit")
			}
			journalPath := filepath.Join(root, "installed", manifest.ID, "runtime", "invocation.json")
			journal, err := os.ReadFile(journalPath)
			if err != nil {
				t.Fatal(err)
			}
			var phase struct {
				Phase   string
				Request struct{ BrokerResult *extensions.BrokerResult }
			}
			if err := json.Unmarshal(journal, &phase); err != nil || phase.Phase != "resume" || phase.Request.BrokerResult == nil {
				t.Fatalf("not real resume: %s %v", journal, err)
			}
			if (phase.Request.BrokerResult.Error != "") != partial {
				t.Fatalf("broker outcome: %+v", phase.Request.BrokerResult)
			}
			beforeImage, err := database.GetCatalogImage(ctx, library.ID, image.ID)
			if err != nil || len(beforeImage.Relationships) != 1 {
				t.Fatalf("real relationship not committed: %+v %v", beforeImage, err)
			}
			beforeProposals, err := database.ListExtensionRelationshipProposals(ctx, library.ID, manifest.ID, "confirmed", 10)
			if err != nil || len(beforeProposals) != 1 {
				t.Fatalf("real proposal not committed: %+v %v", beforeProposals, err)
			}
			beforeEvents, err := database.ListPendingCatalogEvents(ctx, 100)
			if err != nil || len(beforeEvents) == 0 {
				t.Fatalf("real outbox not committed: %v %v", beforeEvents, err)
			}
			launchesPath := filepath.Join(root, "installed", manifest.ID, "data", "launches")
			launches, err := os.ReadFile(launchesPath)
			if err != nil || string(launches) != "launch\nlaunch\n" || audit.attempts != 1 {
				t.Fatalf("dispatch oracle: %q attempts=%d %v", launches, audit.attempts, err)
			}
			disabled, err := registry.Disable(ctx, manifest.ID)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(journal)
			input := extensions.AbortInvocationRequest{ExpectedDigest: disabled.Digest, ExpectedUpdatedAt: disabled.UpdatedAt, JournalToken: hex.EncodeToString(hash[:]), AcknowledgePreservedEffects: true}
			receipt, err := registry.AbortInvocation(ctx, manifest.ID, input)
			if err != nil {
				t.Fatal(err)
			}
			again, err := registry.AbortInvocation(ctx, manifest.ID, input)
			if err != nil || again != receipt {
				t.Fatalf("exact retry: %+v %v", again, err)
			}
			archived, err := os.ReadFile(filepath.Join(root, "recovery", manifest.ID, input.JournalToken, "invocation.json"))
			if err != nil || !bytes.Equal(journal, archived) {
				t.Fatal("archive changed")
			}
			afterLaunches, _ := os.ReadFile(launchesPath)
			if !bytes.Equal(launches, afterLaunches) || audit.attempts != 1 {
				t.Fatalf("abort replayed guest or broker: %q attempts=%d", afterLaunches, audit.attempts)
			}
			afterImage, err := database.GetCatalogImage(ctx, library.ID, image.ID)
			if err != nil || !reflect.DeepEqual(beforeImage, afterImage) {
				t.Fatal("abort changed catalog")
			}
			afterProposals, err := database.ListExtensionRelationshipProposals(ctx, library.ID, manifest.ID, "confirmed", 10)
			if err != nil || !reflect.DeepEqual(beforeProposals, afterProposals) {
				t.Fatal("abort changed proposals")
			}
			afterEvents, err := database.ListPendingCatalogEvents(ctx, 100)
			if err != nil || !reflect.DeepEqual(beforeEvents, afterEvents) {
				t.Fatal("abort changed outbox")
			}
			marker, err := os.ReadFile(filepath.Join(root, "installed", manifest.ID, "data", "partial.txt"))
			if err != nil || string(marker) != "preserved marker" {
				t.Fatal("abort changed direct marker")
			}
		})
	}
}
