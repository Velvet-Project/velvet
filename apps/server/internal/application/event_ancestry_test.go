package application

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/extensionjobs"
	"github.com/Velvet-Project/velvet-server/internal/extensionrelationships"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 4 && os.Args[1] == "extension-worker" {
		if err := extensions.RunWorkerCommand(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			_, _ = os.Stderr.WriteString(err.Error())
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type ancestryAudit struct{}

func (ancestryAudit) RecordExtensionBrokerAudit(context.Context, extensionbroker.AuditEvent) error {
	return nil
}

// The owning regression covers both synchronous mutations and durable scheduled
// descendants. It supplies no trace; the worker, mux and host must produce it.
func TestBrokerDescendantDoesNotReturnToOriginatingSubscriber(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Second)
	defer cancel()
	module := filepath.Join(t.TempDir(), "guest.wasm")
	command := exec.CommandContext(ctx, "go", "build", "-o", module, "./testdata/event-ancestry-guest")
	command.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v %s", err, output)
	}
	executable, err := os.ReadFile(module)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"direct", "job"} {
		t.Run(mode, func(t *testing.T) {
			dsn := storagetest.DSN(t)
			database, err := storage.Open(ctx, storage.Config{DSN: dsn})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Ancestry"})
			if err != nil {
				t.Fatal(err)
			}
			source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Scratch", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "one.jpg", SHA256: strings.Repeat("1", 64), Size: 12, ModifiedAt: now, ObservedAt: now}}); err != nil {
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
			app := &Application{database: database, extensions: registry}
			app.dispatchCatalogEvents(ctx) // Dispose only of fixture setup events before installing subscribers.
			var repository jobs.Repository = database
			if mode == "job" {
				repository = ancestryClaimGate{Database: database}
			}
			service, err := jobs.New(repository)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = service.Close() })
			configureAncestryBrokers(t, database, registry, service)
			for _, id := range []string{"app.velvetproject.ancestry-a", "app.velvetproject.ancestry-b", "app.velvetproject.ancestry-c"} {
				manifest := extensions.Manifest{ID: id, Name: "Ancestry", Version: "1.0.0", ContractRange: extensions.ContractVersion, Executable: "guest.wasm", Permissions: []extensions.Permission{extensions.PermissionEventsRead, extensions.PermissionTasksRun}, Events: []string{"catalog.changed"}, Tasks: []string{"mutate"}, RequiredBrokers: []extensions.BrokerCapability{extensions.BrokerRelationshipProposalWrite, extensions.BrokerJobSubmit}, Limits: extensions.Limits{TimeoutSeconds: 60, MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
				if strings.HasSuffix(id, "-a") {
					manifest.Events = append(manifest.Events, "seed.changed")
				}
				digest := strings.Repeat("a", 64)
				guest := executable
				if mode == "job" && id == "app.velvetproject.ancestry-b" {
					next, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Second person"})
					if err != nil {
						t.Fatal(err)
					}
					// Keep setup outside the subscriber stream.
					setup, err := database.ListPendingCatalogEvents(ctx, 10)
					if err != nil {
						t.Fatal(err)
					}
					for _, event := range setup {
						if err := database.MarkCatalogEventDispatched(ctx, event.ID); err != nil {
							t.Fatal(err)
						}
					}
					observerModule := filepath.Join(t.TempDir(), "scheduler.wasm")
					build := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.nextEntity="+next.ID, "-o", observerModule, "./testdata/event-ancestry-guest")
					build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
					if output, err := build.CombinedOutput(); err != nil {
						t.Fatalf("build scheduling observer: %v %s", err, output)
					}
					guest, err = os.ReadFile(observerModule)
					if err != nil {
						t.Fatal(err)
					}
				}
				if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, guest, digest); err != nil {
					t.Fatal(err)
				}
				if _, _, err := registry.Activate(ctx, id, digest, manifest.Permissions); err != nil {
					t.Fatal(err)
				}
				if _, err := registry.CompleteActivation(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			payload, _ := json.Marshal(map[string]any{"mode": "direct", "libraryId": library.ID, "proposals": []map[string]any{{"libraryId": library.ID, "targetKind": "image", "targetId": image.ID, "entityId": performer.ID, "detectionId": "face-one", "evidenceDigest": strings.Repeat("b", 64), "confidence": .99, "separation": .4, "status": "auto_apply_requested"}}})
			if err := registry.PublishCommitted(ctx, extensions.Event{ID: "seed", Type: "seed.changed", Origin: "core", Transaction: "seed", OrderingKey: "seed", Sequence: 1, OccurredAt: now, Payload: payload}); err != nil {
				t.Fatal(err)
			}
			if n, err := registry.DeliverEvents(ctx, "app.velvetproject.ancestry-a"); err != nil || n != 1 {
				t.Fatalf("seed delivery: %d %v", n, err)
			}
			if mode == "job" {
				app.dispatchCatalogEvents(ctx)
				if n, err := registry.DeliverEvents(ctx, "app.velvetproject.ancestry-b"); err != nil || n != 1 {
					t.Fatalf("B scheduling descendant: %d %v", n, err)
				}
			}
			if err := service.Close(); err != nil {
				t.Fatal(err)
			}
			if mode == "job" {
				queued, err := database.ListRunnableJobs(ctx, storage.JobTypeExtensionTask, 10)
				if err != nil || len(queued) != 1 {
					t.Fatalf("durable task: %v %v", queued, err)
				}
				// Reopen everything before executing the queued job, so caller context cannot carry ancestry.
				if err := database.Close(); err != nil {
					t.Fatal(err)
				}
				database, err = storage.Open(ctx, storage.Config{DSN: dsn})
				if err != nil {
					t.Fatal(err)
				}
				registry, err = extensions.NewRegistry(root)
				if err != nil {
					t.Fatal(err)
				}
				service, err = jobs.New(database)
				if err != nil {
					t.Fatal(err)
				}
				configureAncestryBrokers(t, database, registry, service)
				defer service.Close()
				if err := service.Recover(ctx); err != nil {
					t.Fatal(err)
				}
				for {
					job, err := database.GetJob(ctx, library.ID, queued[0].ID)
					if err != nil {
						t.Fatal(err)
					}
					if job.Status == storage.JobSucceeded {
						break
					}
					if job.Status == storage.JobFailed || job.Status == storage.JobCancelled {
						t.Fatalf("scheduled mutation failed: %+v", job)
					}
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			updated, err := database.GetCatalogImage(ctx, library.ID, image.ID)
			wantRelationships := 1
			if mode == "job" {
				wantRelationships = 2
			}
			if err != nil || len(updated.Relationships) != wantRelationships {
				t.Fatalf("relation did not commit: %+v %v", updated, err)
			}
			events, err := database.ListPendingCatalogEvents(ctx, 10)
			if err != nil || len(events) != 1 || events[0].OrderingKey != "catalog.relationships" || events[0].Origin != "core" {
				t.Fatalf("descendant outbox: %+v %v", events, err)
			}
			if err := service.Close(); err != nil {
				t.Fatal(err)
			}
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}
			database, err = storage.Open(ctx, storage.Config{DSN: dsn})
			if err != nil {
				t.Fatal(err)
			}
			registry, err = extensions.NewRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			app.database, app.extensions = database, registry
			app.dispatchCatalogEvents(ctx)
			// First prove independent delivery so discarding the event cannot pass.
			observer, wantDeliveries := "app.velvetproject.ancestry-b", 1
			if mode == "job" {
				observer, wantDeliveries = "app.velvetproject.ancestry-c", 2
			}
			if n, err := registry.DeliverEvents(ctx, observer); err != nil || n != wantDeliveries {
				t.Fatalf("independent observer lost descendant: %d %v", n, err)
			}
			if mode == "job" {
				if n, err := registry.DeliverEvents(ctx, "app.velvetproject.ancestry-b"); err != nil || n != 0 {
					t.Fatalf("descendant returned to B: %d %v", n, err)
				}
			}
			if n, err := registry.DeliverEvents(ctx, "app.velvetproject.ancestry-a"); err != nil || n != 0 {
				t.Fatalf("descendant returned to A: delivered=%d err=%v", n, err)
			}
			events, err = database.ListPendingCatalogEvents(ctx, 10)
			if err != nil || len(events) != 0 {
				t.Fatalf("handoff not acknowledged: %+v %v", events, err)
			}
		})
	}
}

func configureAncestryBrokers(t *testing.T, database *storage.Database, registry *extensions.Registry, service *jobs.Service) {
	t.Helper()
	relation, err := extensionrelationships.NewBroker(database)
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err := extensionjobs.NewBroker(service)
	if err != nil {
		t.Fatal(err)
	}
	mux := extensions.NewCapabilityMux()
	if err := mux.Register(extensions.BrokerRelationshipProposalWrite, relation.Operations()...); err != nil {
		t.Fatal(err)
	}
	if err := mux.Register(extensions.BrokerJobSubmit, scheduler.Operations()...); err != nil {
		t.Fatal(err)
	}
	registry.SetCapabilityMux(mux)
	registry.SetCapabilityAuditRecorder(ancestryAudit{})
	service.SetExtensionTaskRunner(extensionjobs.Runner{Registry: registry})
}

// Hold only execution admission. Submission still writes the real job row;
// canceling the first service leaves it queued for a fresh service to recover.
type ancestryClaimGate struct{ *storage.Database }

func (gate ancestryClaimGate) ClaimJob(ctx context.Context, _, _ string, _ time.Duration) (storage.Job, error) {
	<-ctx.Done()
	return storage.Job{}, ctx.Err()
}
