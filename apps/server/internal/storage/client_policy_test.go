package storage_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func boolPointer(value bool) *bool          { return &value }
func policyInt64Pointer(value int64) *int64 { return &value }

func TestClientPolicyCombinesApplicableScopesRestrictivelyAndKeepsEnvironmentsIsolated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Policy library"})
	if err != nil {
		t.Fatal(err)
	}
	installation, err := database.UpsertClientPolicyScope(ctx, "production", "installation", "default",
		storage.ClientPolicyPatch{MaxDownloadItems: policyInt64Pointer(12), CastingAllowed: boolPointer(false),
			PassthroughAllowed: boolPointer(false), InteractiveDevicesAllowed: boolPointer(false)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.UpsertClientPolicyScope(ctx, "production", "library", library.ID,
		storage.ClientPolicyPatch{ImagesAllowed: boolPointer(false), MaxDownloadItems: policyInt64Pointer(4)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	classes := []string{"stream"}
	_, err = database.UpsertClientPolicyScope(ctx, "production", "role", "user",
		storage.ClientPolicyPatch{AllowedRenditionClasses: &classes}, 0)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := database.ResolveClientPolicy(ctx, storage.ClientPolicyContext{Environment: "production",
		LibraryID: library.ID, Roles: []string{"user"}, SubjectDigest: storage.SubjectDigest("person"), DeviceClass: "ios"})
	if err != nil {
		t.Fatal(err)
	}
	if policy.Rules.ImagesAllowed || policy.Rules.CastingAllowed || policy.Rules.PassthroughAllowed ||
		policy.Rules.InteractiveDevicesAllowed || policy.Rules.MaxDownloadItems != 4 ||
		len(policy.Rules.AllowedRenditionClasses) != 1 || policy.Rules.AllowedRenditionClasses[0] != "stream" ||
		policy.Revision < installation.Revision || len(policy.AppliedScopes) != 4 {
		t.Fatalf("unexpected effective policy: %#v", policy)
	}
	demo, err := database.ResolveClientPolicy(ctx, storage.ClientPolicyContext{Environment: "demo", LibraryID: library.ID,
		Roles: []string{"user"}, SubjectDigest: storage.SubjectDigest("person"), DeviceClass: "ios"})
	if err != nil {
		t.Fatal(err)
	}
	if !demo.Rules.ImagesAllowed || !demo.Rules.CastingAllowed || !demo.Rules.ImmersivePlaybackAllowed ||
		!demo.Rules.PassthroughAllowed || !demo.Rules.MixedRealityAllowed || !demo.Rules.SpatialSensingAllowed ||
		!demo.Rules.InteractiveDevicesAllowed || demo.Revision != 0 {
		t.Fatalf("demo policy crossed the production boundary: %#v", demo)
	}
}

func TestClientPolicyUsesOptimisticRevisionAndDownloadQuotas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, _ := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Quota library"})
	scope, err := database.UpsertClientPolicyScope(ctx, "production", "installation", "default",
		storage.ClientPolicyPatch{MaxDownloadItems: policyInt64Pointer(1), MaxDownloadBytes: policyInt64Pointer(10)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpsertClientPolicyScope(ctx, "production", "installation", "default",
		storage.ClientPolicyPatch{ImagesAllowed: boolPointer(true)}, scope.Revision-1); !errors.Is(err, storage.ErrClientPolicyConflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	policy, _ := database.ResolveClientPolicy(ctx, storage.ClientPolicyContext{Environment: "production"})
	subject := storage.SubjectDigest("quota-user")
	if err := database.AuthorizeClientDownload(ctx, "production", subject, library.ID,
		"00000000-0000-4000-8000-000000000011", 8, policy); err != nil {
		t.Fatal(err)
	}
	if err := database.AuthorizeClientDownload(ctx, "production", subject, library.ID,
		"00000000-0000-4000-8000-000000000011", 8, policy); err != nil {
		t.Fatalf("repeat grant counted twice: %v", err)
	}
	if err := database.AuthorizeClientDownload(ctx, "production", subject, library.ID,
		"00000000-0000-4000-8000-000000000011", 11, policy); !errors.Is(err, storage.ErrClientPolicyDenied) {
		t.Fatalf("changed rendition bypassed byte quota on renewal: %v", err)
	}
	if err := database.AuthorizeClientDownload(ctx, "production", subject, library.ID,
		"00000000-0000-4000-8000-000000000012", 1, policy); !errors.Is(err, storage.ErrClientPolicyDenied) {
		t.Fatalf("expected item quota denial, got %v", err)
	}
}

func TestClientPolicyAcceptsMacOSDeviceClassAndRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	castingAllowed := false
	scope, err := database.UpsertClientPolicyScope(ctx, "production", "device_class", "macos",
		storage.ClientPolicyPatch{CastingAllowed: &castingAllowed}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if scope.Kind != "device_class" || scope.ID != "macos" || scope.Patch.CastingAllowed == nil || *scope.Patch.CastingAllowed {
		t.Fatalf("macos device_class did not persist: %#v", scope)
	}
	items, err := database.ListClientPolicyScopes(ctx, "production")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range items {
		if item.Kind == "device_class" && item.ID == "macos" && item.Patch.CastingAllowed != nil && !*item.Patch.CastingAllowed {
			found = true
		}
	}
	if !found {
		t.Fatalf("macos device_class did not round-trip: %#v", items)
	}
}

func TestClientPolicyTranscodeLimitsDefaultToAutoAndKeepTheLowest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	resolve := func(roles ...string) storage.ClientPolicyRules {
		t.Helper()
		policy, err := database.ResolveClientPolicy(ctx, storage.ClientPolicyContext{Environment: "production",
			Roles: roles, SubjectDigest: storage.SubjectDigest("person"), DeviceClass: "web"})
		if err != nil {
			t.Fatal(err)
		}
		return policy.Rules
	}
	rules := resolve()
	if rules.MaxTranscodeHeight != storage.TranscodeLimitAuto || rules.MaxVRTranscodeWidth != storage.TranscodeLimitAuto ||
		rules.AutoTranscodeHeight || rules.AutoVRTranscodeWidth {
		t.Fatalf("default = %#v", rules)
	}
	// The installation's own value replaces the Auto default, no limit included.
	if _, err := database.UpsertClientPolicyScope(ctx, "production", "installation", "default",
		storage.ClientPolicyPatch{MaxTranscodeHeight: policyInt64Pointer(0), MaxVRTranscodeWidth: policyInt64Pointer(5760)},
		0); err != nil {
		t.Fatal(err)
	}
	rules = resolve()
	if rules.MaxTranscodeHeight != 0 || rules.MaxVRTranscodeWidth != 5760 || rules.AutoVRTranscodeWidth {
		t.Fatalf("installation = %#v", rules)
	}
	// An explicit limit is lower than no limit. Auto stays beside an explicit limit.
	if _, err := database.UpsertClientPolicyScope(ctx, "production", "role", "user",
		storage.ClientPolicyPatch{MaxTranscodeHeight: policyInt64Pointer(1440),
			MaxVRTranscodeWidth: policyInt64Pointer(storage.TranscodeLimitAuto)}, 0); err != nil {
		t.Fatal(err)
	}
	rules = resolve("user")
	if rules.MaxTranscodeHeight != 1440 || rules.AutoTranscodeHeight || rules.MaxVRTranscodeWidth != 5760 ||
		!rules.AutoVRTranscodeWidth {
		t.Fatalf("role = %#v", rules)
	}
	// The lowest explicit limit wins.
	if _, err := database.UpsertClientPolicyScope(ctx, "production", "device_class", "web",
		storage.ClientPolicyPatch{MaxTranscodeHeight: policyInt64Pointer(1080)}, 0); err != nil {
		t.Fatal(err)
	}
	if rules = resolve("user"); rules.MaxTranscodeHeight != 1080 {
		t.Fatalf("device class = %#v", rules)
	}
	// Only the menu values are accepted.
	for _, patch := range []storage.ClientPolicyPatch{{MaxTranscodeHeight: policyInt64Pointer(720)},
		{MaxTranscodeHeight: policyInt64Pointer(-2)}, {MaxVRTranscodeWidth: policyInt64Pointer(3000)}} {
		if _, err := database.UpsertClientPolicyScope(ctx, "production", "role", "guest", patch, 0); !errors.Is(err,
			storage.ErrInvalidClientPolicy) {
			t.Fatalf("patch %#v: %v", patch, err)
		}
	}
}
