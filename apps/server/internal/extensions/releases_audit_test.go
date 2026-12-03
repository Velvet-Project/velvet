package extensions

import (
	"context"
	"encoding/hex"
	"errors"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/releases"
)

// Release invocations record the same bounded, redacted broker audit event as
// user-data invocations: extension, request ID, surface, operation and
// outcome only. Every case below names its surface (follow-state, schedule or
// source) and whether the failure happens before the runner is invoked.
// Follow-state and schedule go through the userdata catalog, the source
// through the registry; both record into the same audit.

const releaseAuditSubject = "oidc\x00https://issuer.example\x00private-subject-alice"

func releaseFollowingManifest(contracts []string, tasks []string) Manifest {
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.Resources = []string{UserDataResource, userdata.ReleaseResource}
	manifest.ResourceContracts = map[string][]string{UserDataResource: {userdata.ContractV1}}
	if len(contracts) > 0 {
		manifest.ResourceContracts[userdata.ReleaseResource] = contracts
	}
	manifest.Tasks = tasks
	return manifest
}

func releaseSourceManifest() Manifest {
	return Manifest{ID: releaseSourcePlugin, Name: "Release source fake", Version: "1.0.0", ContractRange: ContractVersion,
		Executable: "home-rails-fake.wasm", Permissions: []Permission{PermissionHTTPFetch},
		Resources:         []string{"performer-releases"},
		ResourceContracts: map[string][]string{"performer-releases": {releases.SourceContract}},
		HTTPBroker: &HTTPBrokerDeclaration{AllowedHosts: []string{"javdb.example"}, AllowedMethods: []string{http.MethodGet},
			MaxRequests: 1, MaxResponseBytes: 4096, TimeoutSeconds: 5},
		Limits: Limits{TimeoutSeconds: testTimeoutSeconds(10), MaxConcurrentTasks: 1, MaxResponseBytes: 1 << 20}}
}

func emptyReleaseRegistry(t *testing.T) (*userDataTestHost, *recordingUserDataAudit) {
	t.Helper()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := userDataCatalogFor(registry)
	// The race build runs WASM well past the interactive budget.
	host.SetUserDataTimeout(successDeadline(userdata.DefaultTimeout))
	audit := &recordingUserDataAudit{}
	registry.SetCapabilityAuditRecorder(audit)
	host.catalog.SetAuditRecorder(audit)
	return host, audit
}

func installReleaseFixture(t *testing.T, registry *Registry, manifest Manifest, grants []Permission) {
	t.Helper()
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, buildExampleWASM(t, "home-rails-fake"), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest, grants); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
}

// removeRuntimeCredential makes the next invocation fail after the provider is
// selected but before the runner is invoked.
func removeRuntimeCredential(t *testing.T, registry *Registry, id string) {
	t.Helper()
	if err := os.Remove(filepath.Join(registry.extensionRoot(id), "runtime", "credential")); err != nil {
		t.Fatal(err)
	}
}

func (audit *recordingUserDataAudit) take() []extensionbroker.AuditEvent {
	audit.mu.Lock()
	defer audit.mu.Unlock()
	events := audit.events
	audit.events = nil
	return events
}

// assertOneReleaseAudit checks that exactly one redacted event was recorded.
func assertOneReleaseAudit(t *testing.T, audit *recordingUserDataAudit, extensionID, host, method, outcome string) {
	t.Helper()
	events := audit.take()
	if len(events) != 1 {
		t.Fatalf("want one %s %s audit event, got %d: %#v", host, method, len(events), events)
	}
	event := events[0]
	if event.ContractVersion != extensionbroker.ContractVersion || event.ExtensionID != extensionID ||
		event.Host != host || event.Method != method || event.Outcome != outcome || event.StatusCode != 0 ||
		event.OccurredAt.IsZero() || !strings.HasPrefix(event.RequestID, "user-data-") || len(event.RequestID) > 64 {
		t.Fatalf("want %s/%s/%s/%s, got %#v", extensionID, host, method, outcome, event)
	}
	serialized := event.ExtensionID + event.RequestID + event.Method + event.Host + event.Outcome
	for _, private := range []string{"alice", "issuer", "ActorA", "follow-1", "lease-1", "https://", "javdb.example", "Secret"} {
		if strings.Contains(serialized, private) {
			t.Fatalf("release audit exposed %q: %#v", private, event)
		}
	}
}

func TestReleaseFollowStateInvocationsAreAudited(t *testing.T) {
	ctx := context.Background()
	get := releases.Command{Operation: "get", At: time.Now()}

	t.Run("no provider, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		if _, err := releaseFollowingFor(registry).InvokeReleaseFollowing(ctx, releaseAuditSubject, "user", get); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, userdata.ReleaseResource, "get", "denied")
	})
	t.Run("undeclared contract, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseFollowingManifest(nil, nil), []Permission{PermissionUserData})
		if _, err := releaseFollowingFor(registry).InvokeReleaseFollowing(ctx, releaseAuditSubject, "user", get); !errors.Is(err, userdata.ErrUpgradeRequired) {
			t.Fatalf("want upgrade required, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, userdata.ReleaseResource, "get", "denied")
	})
	t.Run("invalid command, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		bad := releases.Command{Operation: "drop table alice", At: time.Now()}
		if _, err := releaseFollowingFor(registry).InvokeReleaseFollowing(ctx, releaseAuditSubject, "user", bad); !errors.Is(err, userdata.ErrInvalid) {
			t.Fatalf("want invalid, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, userdata.ReleaseResource, "invalid", "rejected")
	})
	t.Run("credential unavailable, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseFollowingManifest([]string{releases.Contract, userdata.ReleaseContractV2}, nil), []Permission{PermissionUserData})
		removeRuntimeCredential(t, registry.Registry, UserDataPluginID)
		if _, err := releaseFollowingFor(registry).InvokeReleaseFollowing(ctx, releaseAuditSubject, "user", get); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, userdata.ReleaseResource, "get", "failed")
	})
	t.Run("provider rejects, after runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseFollowingManifest([]string{releases.Contract, userdata.ReleaseContractV2}, nil), []Permission{PermissionUserData})
		if _, err := releaseFollowingFor(registry).InvokeReleaseFollowing(ctx, releaseAuditSubject, "admin", get); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, userdata.ReleaseResource, "get", "rejected")
	})
}

func TestReleaseScheduleInvocationsAreAudited(t *testing.T) {
	ctx := context.Background()
	job := &releases.Job{ActorID: strings.Repeat("a", 64), FollowID: "follow-1", SourceActorID: "ActorA", Lease: "lease-1"}
	result := releases.Result{Outcome: "ok", Items: []releases.Entry{}}

	t.Run("no provider, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		if _, err := releaseFollowingFor(registry).TakeDueReleaseCheck(ctx, time.Now()); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, "release-schedule", "due", "denied")
	})
	t.Run("undeclared task, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseFollowingManifest([]string{releases.Contract, userdata.ReleaseContractV2}, nil), []Permission{PermissionUserData})
		if err := releaseFollowingFor(registry).CompleteReleaseCheck(ctx, time.Now(), job, result); !errors.Is(err, userdata.ErrUpgradeRequired) {
			t.Fatalf("want upgrade required, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, "release-schedule", "complete", "denied")
	})
	t.Run("invalid completion, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		if err := releaseFollowingFor(registry).CompleteReleaseCheck(ctx, time.Now(), nil, result); !errors.Is(err, userdata.ErrInvalid) {
			t.Fatalf("want invalid, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, "release-schedule", "complete", "rejected")
	})
	t.Run("credential unavailable, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseFollowingManifest([]string{releases.Contract, userdata.ReleaseContractV2}, []string{"release-schedule"}), []Permission{PermissionUserData})
		removeRuntimeCredential(t, registry.Registry, UserDataPluginID)
		if _, err := releaseFollowingFor(registry).TakeDueReleaseCheck(ctx, time.Now()); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, "release-schedule", "due", "failed")
	})
	t.Run("provider rejects, after runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseFollowingManifest([]string{releases.Contract, userdata.ReleaseContractV2}, []string{"release-schedule"}), []Permission{PermissionUserData})
		if err := releaseFollowingFor(registry).CompleteReleaseCheck(ctx, time.Now(), job, result); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, "release-schedule", "complete", "rejected")
	})
}

func TestReleaseSourceInvocationsAreAudited(t *testing.T) {
	ctx := context.Background()

	t.Run("no source, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		if _, err := registry.FetchPerformerReleases(ctx, "ActorA"); !errors.Is(err, releases.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, releaseSourcePlugin, "performer-releases", "fetch", "denied")
	})
	t.Run("invalid actor, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		if _, err := registry.FetchPerformerReleases(ctx, "../../alice"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("want invalid, got %v", err)
		}
		assertOneReleaseAudit(t, audit, releaseSourcePlugin, "performer-releases", "fetch", "rejected")
	})
	t.Run("credential unavailable, before runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseSourceManifest(), []Permission{PermissionHTTPFetch})
		removeRuntimeCredential(t, registry.Registry, releaseSourcePlugin)
		if _, err := registry.FetchPerformerReleases(ctx, "ActorA"); !errors.Is(err, releases.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, releaseSourcePlugin, "performer-releases", "fetch", "failed")
	})
	t.Run("source rejects, after runner", func(t *testing.T) {
		registry, audit := emptyReleaseRegistry(t)
		installReleaseFixture(t, registry.Registry, releaseSourceManifest(), []Permission{PermissionHTTPFetch})
		if _, err := registry.FetchPerformerReleases(ctx, "ActorA"); !errors.Is(err, releases.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
		assertOneReleaseAudit(t, audit, releaseSourcePlugin, "performer-releases", "fetch", "rejected")
	})
}

// The home-rails fake rejects every unscripted source call, so the runner
// outcomes it cannot produce are pinned here: success, runner error and
// deadline. The catalog pins the same classification for follow-state and
// schedule.
func TestReleaseInvocationClassifiesRunnerOutcomes(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		response Response
		err      error
		want     string
	}{
		{"completed", context.Background(), Response{OK: true}, nil, "completed"},
		{"rejected", context.Background(), Response{OK: false}, nil, "rejected"},
		{"runner error", context.Background(), Response{}, errors.New("trap"), "failed"},
		{"deadline", expired, Response{}, context.DeadlineExceeded, "deadline_exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry, audit := emptyReleaseRegistry(t)
			invocation := registry.beginReleaseInvocation(releaseSourcePlugin, releaseAuditSource, "fetch")
			invocation.ran(tc.ctx, tc.response, tc.err)
			invocation.finish(tc.ctx)
			assertOneReleaseAudit(t, audit, releaseSourcePlugin, "performer-releases", "fetch", tc.want)
		})
	}
}
