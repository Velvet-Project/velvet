package extensions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

type recordingUserDataAudit struct {
	mu     sync.Mutex
	events []extensionbroker.AuditEvent
}

func (audit *recordingUserDataAudit) RecordExtensionBrokerAudit(_ context.Context, event extensionbroker.AuditEvent) error {
	audit.mu.Lock()
	defer audit.mu.Unlock()
	audit.events = append(audit.events, event)
	return nil
}

func userDataProviderManifest(id string) Manifest {
	return Manifest{ID: id, Name: "Fake user data", Version: "1.0.0", ContractRange: ContractVersion,
		Executable: "home-rails-fake.wasm", Permissions: []Permission{PermissionUserData},
		Resources: []string{UserDataResource},
		Limits: Limits{TimeoutSeconds: testTimeoutSeconds(10), MaxConcurrentTasks: 1, MaxEventRetries: 0,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
}

// userDataTestHost drives a registry through the userdata catalog, as the
// application does.
type userDataTestHost struct {
	*Registry
	catalog *userdata.Catalog
}

func userDataCatalogFor(registry *Registry) *userDataTestHost {
	return &userDataTestHost{Registry: registry, catalog: userdata.New(registry.UserDataHost())}
}

func (host *userDataTestHost) InvokeUserData(ctx context.Context, subject, role string, request userdata.Request) (userdata.Result, error) {
	return host.catalog.Invoke(ctx, subject, role, request)
}

func (host *userDataTestHost) SetUserDataTimeout(timeout time.Duration) {
	host.catalog.SetTimeout(timeout)
}

// enabledUserDataProvider installs a provider that declares home-rails.v6,
// which every user operation needs.
func enabledUserDataProvider(t *testing.T, grants []Permission) (*userDataTestHost, *recordingUserDataAudit) {
	t.Helper()
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.ResourceContracts = map[string][]string{UserDataResource: {userdata.ContractV6}}
	return enabledUserDataProviderWith(t, manifest, grants)
}

// enabledUserDataProviderV2 installs a provider that declares home-rails v1
// and v2 only.
func enabledUserDataProviderV2(t *testing.T) (*userDataTestHost, *recordingUserDataAudit) {
	t.Helper()
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.ResourceContracts = map[string][]string{UserDataResource: {userdata.ContractV1, userdata.ContractV2}}
	return enabledUserDataProviderWith(t, manifest, []Permission{PermissionUserData})
}

func enabledUserDataProviderWith(t *testing.T, manifest Manifest, grants []Permission) (*userDataTestHost, *recordingUserDataAudit) {
	t.Helper()
	base, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := userDataCatalogFor(base)
	audit := &recordingUserDataAudit{}
	registry.catalog.SetAuditRecorder(audit)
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
	registry.SetUserDataTimeout(successDeadline(userdata.DefaultTimeout))
	return registry, audit
}

func listContinueRequest(library string) userdata.Request {
	return userdata.Request{Operation: userdata.OpListContinue, LibraryIDs: []string{library}, Limit: 7}
}

func TestUserDataForwardsTypedRequestWithPseudonymousActor(t *testing.T) {
	registry, audit := enabledUserDataProvider(t, []Permission{PermissionUserData})
	subject := ActorSubject(true, "https://issuer.example", "private-subject-alice")
	result, err := registry.InvokeUserData(context.Background(), subject, "user", listContinueRequest("library-a"))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Resume) != 1 || result.Resume[0].LibraryID != "library-a" || result.Resume[0].PositionMS != 7 {
		t.Fatalf("typed request was not forwarded: %#v", result)
	}
	if result.HasMore {
		t.Fatal("the raw subject, a non-user role, the method or a contract other than v6 crossed the boundary")
	}
	if !result.ClearGenerations.Valid() || result.ClearGenerations[userdata.CategoryHistory] != 1 {
		t.Fatalf("a v6 answer carries the account's clear generations: %#v", result.ClearGenerations)
	}
	pseudonym := result.Resume[0].SceneID
	if len(pseudonym) != 64 || strings.Contains(pseudonym, "alice") {
		t.Fatalf("actor is not an HMAC pseudonym: %q", pseudonym)
	}
	again, err := registry.InvokeUserData(context.Background(), subject, "user", listContinueRequest("library-a"))
	if err != nil || again.Resume[0].SceneID != pseudonym {
		t.Fatalf("pseudonym must be stable: %#v %v", again, err)
	}
	for _, other := range []string{
		ActorSubject(true, "https://issuer.example", "private-subject-bob"),
		ActorSubject(true, "https://other-issuer.example", "private-subject-alice"),
		ActorSubject(false, "", "private-subject-alice"),
	} {
		otherResult, err := registry.InvokeUserData(context.Background(), other, "user", listContinueRequest("library-a"))
		if err != nil || otherResult.Resume[0].SceneID == pseudonym {
			t.Fatalf("distinct subject namespace %q must map to a distinct pseudonym: %#v %v", other, otherResult, err)
		}
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if len(audit.events) == 0 {
		t.Fatal("user-data invocations must be audited")
	}
	for _, event := range audit.events {
		if event.Outcome != "completed" || event.Method != userdata.OpListContinue || event.Host != "user-data" ||
			strings.Contains(event.RequestID+event.Method+event.Host, "alice") {
			t.Fatalf("unexpected user-data audit event: %#v", event)
		}
	}
}

func TestUserDataUnavailableWithoutEnabledGrantedProvider(t *testing.T) {
	t.Parallel()
	empty, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	subject := ActorSubject(true, "issuer", "subject")
	if _, err := userDataCatalogFor(empty).InvokeUserData(context.Background(), subject, "user", listContinueRequest("library-a")); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("no provider must be unavailable, got %v", err)
	}
	var nilRegistry *Registry
	if _, err := nilRegistry.UserDataProvider(context.Background()); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("an unconfigured registry must be unavailable, got %v", err)
	}

	registry, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
	if _, err := registry.UserDataProvider(context.Background()); err != nil {
		t.Fatalf("enabled provider not found: %v", err)
	}
	if _, err := registry.Disable(context.Background(), UserDataPluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.InvokeUserData(context.Background(), subject, "user", listContinueRequest("library-a")); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("a disabled provider must be unavailable, got %v", err)
	}

	ungranted, _ := enabledUserDataProvider(t, []Permission{})
	if _, err := ungranted.UserDataProvider(context.Background()); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("a provider without the user-data:store grant must be unavailable, got %v", err)
	}
}

func TestUserDataTimeoutRejectionAndContractDriftAreUnavailable(t *testing.T) {
	registry, audit := enabledUserDataProvider(t, []Permission{PermissionUserData})
	registry.SetUserDataTimeout(300 * time.Millisecond)
	subject := ActorSubject(true, "issuer", "subject")
	started := time.Now()
	if _, err := registry.InvokeUserData(context.Background(), subject, "user", listContinueRequest("hang")); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("a hung provider must be unavailable, got %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("user-data timeout was not enforced: %s", elapsed)
	}
	registry.SetUserDataTimeout(successDeadline(userdata.DefaultTimeout))
	for _, library := range []string{"reject", "drift"} {
		if _, err := registry.InvokeUserData(context.Background(), subject, "user", listContinueRequest(library)); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("%s must be unavailable, got %v", library, err)
		}
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	outcomes := []string{}
	for _, event := range audit.events {
		outcomes = append(outcomes, event.Outcome)
	}
	if strings.Join(outcomes, ",") != "deadline_exceeded,rejected,completed" {
		t.Fatalf("unexpected audited outcomes: %v", outcomes)
	}
}

func TestUserDataRejectsMalformedRequestsBeforeInvocation(t *testing.T) {
	t.Parallel()
	registry, audit := enabledUserDataProvider(t, []Permission{PermissionUserData})
	subject := ActorSubject(true, "issuer", "subject")
	for _, request := range []userdata.Request{
		{Operation: "drop_tables"},
		{Operation: userdata.OpPutFavorite, LibraryID: "library", SceneID: "scene"},
		{Operation: userdata.OpPutResume, At: time.Now(), LibraryID: "../library", SceneID: "scene"},
		{Operation: userdata.OpListFavorites, Limit: 201},
		{Operation: userdata.OpImport},
	} {
		if _, err := registry.InvokeUserData(context.Background(), subject, "user", request); !errors.Is(err, userdata.ErrInvalid) {
			t.Fatalf("expected %#v to be rejected, got %v", request, err)
		}
	}
	if _, err := registry.InvokeUserData(context.Background(), "", "user", listContinueRequest("library")); !errors.Is(err, userdata.ErrInvalid) {
		t.Fatalf("an empty subject must be rejected, got %v", err)
	}
	if len(audit.events) != 0 {
		t.Fatalf("rejected requests must not reach the provider: %#v", audit.events)
	}
}

func TestActorSubjectNamespacesIdentities(t *testing.T) {
	t.Parallel()
	if ActorSubject(true, "issuer", "") != "" {
		t.Fatal("an empty subject must stay empty")
	}
	if ActorSubject(true, "", "subject") == ActorSubject(false, "", "subject") ||
		ActorSubject(true, "issuer-a", "subject") == ActorSubject(true, "issuer-b", "subject") {
		t.Fatal("OIDC issuers and device subjects must not share a namespace")
	}
}

func getResumeRequest(scene string) userdata.Request {
	return userdata.Request{Operation: userdata.OpGetResume, LibraryID: "library-a", SceneID: scene}
}

func TestManifestResourceContractsAreWellFormedAndDeclared(t *testing.T) {
	t.Parallel()
	base := userDataProviderManifest(UserDataPluginID)
	base.Resources = []string{UserDataResource, "state"}
	valid := []map[string][]string{
		nil,
		{UserDataResource: {"home-rails.v1", "home-rails.v2"}},
		{UserDataResource: {"home-rails.v2"}, "state": {"state.v1"}},
	}
	for _, contracts := range valid {
		manifest := base
		manifest.ResourceContracts = contracts
		if err := ValidateManifest(manifest); err != nil {
			t.Fatalf("expected %#v to be valid: %v", contracts, err)
		}
	}
	invalid := []map[string][]string{
		{},                                // declared but empty
		{"undeclared": {"undeclared.v1"}}, // must reference a declared resource
		{UserDataResource: {}},            // no contracts for the resource
		{UserDataResource: {"home-rails.v1", "home-rails.v1"}}, // duplicate
		{UserDataResource: {"state.v1"}},                       // names another resource
		{UserDataResource: {"home-rails"}},                     // no version
		{UserDataResource: {"home-rails.v0"}},                  // versions start at 1
		{UserDataResource: {"home-rails.v01"}},                 // no leading zero
		{UserDataResource: {"home-rails.V2"}},                  // lower case only
		{UserDataResource: {"home-rails.v2 "}},                 // no padding
		{UserDataResource: {"home-rails.v1.1"}},                // one integer version
		{UserDataResource: {"home-rails.v100000"}},             // bounded version
	}
	for _, contracts := range invalid {
		manifest := base
		manifest.ResourceContracts = contracts
		if err := ValidateManifest(manifest); err == nil {
			t.Fatalf("expected %#v to be rejected", contracts)
		}
	}
	tooMany := make([]string, 0, 17)
	for version := 1; version <= 17; version++ {
		tooMany = append(tooMany, "home-rails.v"+strconv.Itoa(version))
	}
	manifest := base
	manifest.ResourceContracts = map[string][]string{UserDataResource: tooMany}
	if err := ValidateManifest(manifest); err == nil {
		t.Fatal("a resource must declare a bounded number of contracts")
	}
}

func TestManifestDecodesResourceContracts(t *testing.T) {
	t.Parallel()
	var manifest Manifest
	if err := json.Unmarshal([]byte(`{"resources":["home-rails"],"resourceContracts":{"home-rails":["home-rails.v1","home-rails.v2"]}}`), &manifest); err != nil {
		t.Fatal(err)
	}
	if strings.Join(manifest.ResourceContracts[UserDataResource], ",") != "home-rails.v1,home-rails.v2" {
		t.Fatalf("resourceContracts did not decode: %#v", manifest)
	}
	encoded, err := json.Marshal(userDataProviderManifest(UserDataPluginID))
	if err != nil || strings.Contains(string(encoded), "resourceContracts") {
		t.Fatalf("an undeclared field must stay absent from the manifest: %s %v", encoded, err)
	}
}

func TestUserDataGetResumeUsesV6(t *testing.T) {
	registry, audit := enabledUserDataProvider(t, []Permission{PermissionUserData})
	subject := ActorSubject(true, "issuer", "subject")
	result, err := registry.InvokeUserData(context.Background(), subject, "user", getResumeRequest("scene-a"))
	if err != nil {
		t.Fatal(err)
	}
	item := result.ResumeItem
	if item == nil || item.LibraryID != "library-a" || item.SceneID != "scene-a" || item.PositionMS != 4242 ||
		item.DurationMS != 60000 || item.UpdatedAt.IsZero() || !result.ClearGenerations.Valid() {
		t.Fatalf("get_resume did not return the provider row: %#v", result)
	}
	absent, err := registry.InvokeUserData(context.Background(), subject, "user", getResumeRequest("absent"))
	if err != nil || absent.ResumeItem != nil {
		t.Fatalf("a null item must read as no resume: %#v %v", absent, err)
	}
	for _, scene := range []string{"drift", "foreign", "reject"} {
		if _, err := registry.InvokeUserData(context.Background(), subject, "user", getResumeRequest(scene)); !errors.Is(err, userdata.ErrUnavailable) ||
			errors.Is(err, userdata.ErrUpgradeRequired) {
			t.Fatalf("%s must be unavailable, got %v", scene, err)
		}
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if len(audit.events) == 0 || audit.events[0].Method != userdata.OpGetResume {
		t.Fatalf("get_resume must be audited by operation: %#v", audit.events)
	}
}

// Every user operation needs home-rails.v6, reads included: the clear
// generations are carried by every v6 answer and checked on every v6 write.
// A provider that declares only older contracts is never invoked for one, and
// still receives Core's handoff import under the oldest contract that carries
// it.
func TestUserDataEveryOperationRequiresV6WithoutInvokingAnOlderProvider(t *testing.T) {
	now := time.Now().UTC()
	active := 12.0
	generation := int64(0)
	for name, contracts := range map[string][]string{
		"undeclared": nil,
		"v1-v2":      {userdata.ContractV1, userdata.ContractV2},
		"v3":         {userdata.ContractV3},
		"v1-v5":      {userdata.ContractV1, userdata.ContractV2, userdata.ContractV3, userdata.ContractV4, userdata.ContractV5},
	} {
		manifest := userDataProviderManifest(UserDataPluginID)
		if contracts != nil {
			manifest.ResourceContracts = map[string][]string{UserDataResource: contracts}
		}
		registry, audit := enabledUserDataProviderWith(t, manifest, []Permission{PermissionUserData})
		subject := ActorSubject(true, "issuer", "subject")
		for _, request := range []userdata.Request{
			listContinueRequest("library-a"),
			getResumeRequest("scene-a"),
			{Operation: userdata.OpPutResume, At: now, LibraryID: "library-a", SceneID: "scene-a", ClearGeneration: &generation},
			{Operation: userdata.OpListEntityFavorites, Kind: "performers"},
			{Operation: userdata.OpListPlaylists},
			{Operation: userdata.OpEraseAll},
			{Operation: userdata.OpGetRecommendationFeedback},
			{Operation: userdata.OpPutRecommendationFeedback, At: now, ClearGeneration: &generation,
				Feedback: &userdata.FeedbackCommand{Action: "dismiss", Kind: "scene", ID: "scene-a", LibraryID: "library-a"}},
			{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a", ClearGeneration: &generation,
				History: &userdata.HistoryInput{WatchedSeconds: 90, ActiveWatchSeconds: &active}},
			{Operation: userdata.OpGetClearGenerations},
		} {
			_, err := registry.InvokeUserData(context.Background(), subject, "user", request)
			if !errors.Is(err, userdata.ErrUpgradeRequired) || !errors.Is(err, userdata.ErrUnavailable) {
				t.Fatalf("%s: %s must require an upgrade, got %v", name, request.Operation, err)
			}
		}
		audit.mu.Lock()
		events := len(audit.events)
		audit.mu.Unlock()
		if events != 0 {
			t.Fatalf("%s: Core must not invoke a provider with a contract it does not declare", name)
		}
		if got := registry.catalog.Capabilities(context.Background()); got != (userdata.Capabilities{Enabled: true, Available: true}) {
			t.Fatalf("%s: capabilities %#v", name, got)
		}
		if _, err := registry.InvokeUserData(context.Background(), subject, "user", userdata.Request{Operation: userdata.OpImport,
			Favorites:        []userdata.Favorite{{LibraryID: "library-a", SceneID: "scene-a", CreatedAt: now}},
			ClearGenerations: userdata.ClearGenerations{userdata.CategoryResume: 0, userdata.CategorySceneFavorites: 0}}); err != nil {
			t.Fatalf("%s: the handoff import keeps the oldest contract that carries it: %v", name, err)
		}
	}
	if _, err := (func() (userdata.Result, error) {
		registry, _ := enabledUserDataProviderV2(t)
		return registry.InvokeUserData(context.Background(), ActorSubject(true, "issuer", "subject"), "user",
			userdata.Request{Operation: userdata.OpGetResume, LibraryID: "library-a", SceneID: "../scene"})
	})(); !errors.Is(err, userdata.ErrInvalid) {
		t.Fatalf("a malformed request must be invalid before the provider check, got %v", err)
	}
}

func TestUserDataCollectionsForwardUnderV6AndValidateAnswers(t *testing.T) {
	registry, audit := enabledUserDataProvider(t, []Permission{PermissionUserData})
	subject := ActorSubject(true, "issuer", "subject")
	now := time.Now().UTC()
	invoke := func(request userdata.Request) (userdata.Result, error) {
		return registry.InvokeUserData(context.Background(), subject, "user", request)
	}
	current := func() *int64 { value := int64(0); return &value }

	favorites, err := invoke(userdata.Request{Operation: userdata.OpListEntityFavorites, Kind: "performers"})
	if err != nil || len(favorites.EntityFavorites) != 1 || favorites.EntityFavorites[0].ID != "performers-1" {
		t.Fatalf("entity favorites were not read: %#v %v", favorites, err)
	}
	visual, err := invoke(userdata.Request{Operation: userdata.OpGetSetting, Document: "visual"})
	if err != nil || visual.Setting == nil || string(visual.Setting.Value) != `{"thumbnailSize":"small"}` {
		t.Fatalf("the settings document was not read: %#v %v", visual, err)
	}
	preferences, err := invoke(userdata.Request{Operation: userdata.OpGetSetting, Document: "preferences"})
	if err != nil || preferences.Setting != nil {
		t.Fatalf("a null settings item must read as absent: %#v %v", preferences, err)
	}
	playlists, err := invoke(userdata.Request{Operation: userdata.OpListPlaylists})
	if err != nil || len(playlists.Playlists) != 1 || playlists.Playlists[0].ItemCount != 1 {
		t.Fatalf("playlists were not listed: %#v %v", playlists, err)
	}
	stored, err := invoke(userdata.Request{Operation: userdata.OpPutPlaylist, At: now, PlaylistID: "list-9", ClearGeneration: current(),
		Playlist: &userdata.PlaylistInput{Name: "Evening", Items: []userdata.PlaylistItemInput{{ID: "item-1", SceneID: "scene-a"}}}})
	if err != nil || stored.Playlist == nil || stored.Playlist.ID != "list-9" || stored.Playlist.Name != "Evening" {
		t.Fatalf("put_playlist must return the stored playlist: %#v %v", stored, err)
	}
	absent, err := invoke(userdata.Request{Operation: userdata.OpGetPlaylist, PlaylistID: "absent"})
	if err != nil || absent.Playlist != nil {
		t.Fatalf("a null playlist must read as absent: %#v %v", absent, err)
	}
	history, err := invoke(userdata.Request{Operation: userdata.OpListHistory})
	if err != nil || len(history.History) != 1 || history.History[0].SceneID != "scene-a" {
		t.Fatalf("history was not listed: %#v %v", history, err)
	}
	status, err := invoke(userdata.Request{Operation: userdata.OpGetClearGenerations})
	if err != nil || !status.ClearGenerations.Valid() || status.ClearGenerations[userdata.CategoryHistory] != 1 {
		t.Fatalf("the clear generations were not read: %#v %v", status, err)
	}
	for _, request := range []userdata.Request{
		{Operation: userdata.OpPutEntityFavorite, At: now, Kind: "tags", EntityID: "tag-1", Name: "Tag", ClearGeneration: current()},
		{Operation: userdata.OpDeleteEntityFavorite, Kind: "tags", EntityID: "tag-1", ClearGeneration: current()},
		{Operation: userdata.OpClearEntityFavorites, Kind: "tags"},
		{Operation: userdata.OpPutSetting, At: now, Document: "visual", Value: json.RawMessage(`{"thumbnailSize":"large"}`), ClearGeneration: current()},
		{Operation: userdata.OpDeleteSetting, Document: "visual", ClearGeneration: current()},
		{Operation: userdata.OpDeletePlaylist, PlaylistID: "list-1", ClearGeneration: current()},
		{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a", History: &userdata.HistoryInput{Plays: 1, WatchedSeconds: 12}, ClearGeneration: current()},
		{Operation: userdata.OpClearHistory},
		{Operation: userdata.OpClearCategories, Categories: []string{userdata.CategoryHistory, userdata.CategoryPlaylists}},
		{Operation: userdata.OpEraseAll},
	} {
		result, err := invoke(request)
		if err != nil || !result.ClearGenerations.Valid() {
			t.Fatalf("%s must be forwarded and answer the generations: %#v %v", request.Operation, result, err)
		}
	}
	// A write made against an earlier generation is refused, not failed.
	stale := int64(7)
	_, err = invoke(userdata.Request{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a",
		History: &userdata.HistoryInput{Plays: 1, WatchedSeconds: 12}, ClearGeneration: &stale})
	var cleared *userdata.ErrCleared
	if !errors.As(err, &cleared) || errors.Is(err, userdata.ErrUnavailable) || cleared.Category != userdata.CategoryHistory ||
		!cleared.ClearGenerations.Valid() {
		t.Fatalf("a stale write must be refused for its category: %#v %v", cleared, err)
	}
	// Answers outside the contract are unavailable, never passed through.
	for _, request := range []userdata.Request{
		{Operation: userdata.OpListEntityFavorites, Kind: "studios"},
		{Operation: userdata.OpGetPlaylist, PlaylistID: "foreign"},
	} {
		if _, err := invoke(request); !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("%#v must be unavailable, got %v", request, err)
		}
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if len(audit.events) == 0 || audit.events[0].Method != userdata.OpListEntityFavorites {
		t.Fatalf("collections operations must be audited by operation: %#v", audit.events)
	}
}

func TestUserDataCollectionsRejectUnboundedRequestsBeforeInvocation(t *testing.T) {
	t.Parallel()
	registry, audit := enabledUserDataProvider(t, []Permission{PermissionUserData})
	zero := int64(0)
	tooLarge := userdata.MaximumClearGeneration + 1
	subject := ActorSubject(true, "issuer", "subject")
	now := time.Now().UTC()
	later := now.Add(time.Hour)
	tooManyItems := make([]userdata.PlaylistItemInput, userdata.MaximumPlaylistItems+1)
	for index := range tooManyItems {
		tooManyItems[index] = userdata.PlaylistItemInput{ID: "item-" + strconv.Itoa(index), SceneID: "scene-a"}
	}
	for _, request := range []userdata.Request{
		{Operation: userdata.OpListEntityFavorites, Kind: "scenes"},
		{Operation: userdata.OpPutEntityFavorite, Kind: "tags", EntityID: "tag-1", Name: "Tag"},
		{Operation: userdata.OpPutEntityFavorite, At: now, Kind: "tags", EntityID: "../tag", Name: "Tag"},
		{Operation: userdata.OpPutEntityFavorite, At: now, Kind: "tags", EntityID: "tag-1", Name: "  "},
		{Operation: userdata.OpPutEntityFavorite, At: now, Kind: "tags", EntityID: "tag-1", Name: "Tag",
			ImageURL: strings.Repeat("u", userdata.MaximumURLLength+1)},
		{Operation: userdata.OpGetSetting, Document: "secrets"},
		{Operation: userdata.OpPutSetting, At: now, Document: "visual", Value: json.RawMessage(`[1,2]`)},
		{Operation: userdata.OpPutSetting, At: now, Document: "visual",
			Value: json.RawMessage(`{"x":"` + strings.Repeat("v", userdata.MaximumSettingBytes) + `"}`)},
		{Operation: userdata.OpGetPlaylist, PlaylistID: "../list"},
		{Operation: userdata.OpPutPlaylist, At: now, PlaylistID: "list-1"},
		{Operation: userdata.OpPutPlaylist, At: now, PlaylistID: "list-1", Playlist: &userdata.PlaylistInput{Name: "List", Items: tooManyItems}},
		{Operation: userdata.OpPutPlaylist, At: now, PlaylistID: "list-1", Playlist: &userdata.PlaylistInput{Name: "List",
			Items: []userdata.PlaylistItemInput{{ID: "same", SceneID: "scene-a"}, {ID: "same", SceneID: "scene-b"}}}},
		{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a"},
		{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a", History: &userdata.HistoryInput{Plays: -1}},
		{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a", History: &userdata.HistoryInput{ViewedAt: &later}},
		{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a", History: &userdata.HistoryInput{
			Tags: make([]userdata.EntityRef, userdata.MaximumHistoryTags+1)}},
		// Clear generations: a checked write carries one in range, nothing
		// else carries one, and clear_categories names known categories once.
		{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a", History: &userdata.HistoryInput{Plays: 1}},
		{Operation: userdata.OpPutHistory, At: now, SceneID: "scene-a", History: &userdata.HistoryInput{Plays: 1}, ClearGeneration: &tooLarge},
		{Operation: userdata.OpListHistory, ClearGeneration: &zero},
		{Operation: userdata.OpClearHistory, ClearGeneration: &zero},
		{Operation: userdata.OpClearCategories},
		{Operation: userdata.OpClearCategories, Categories: []string{"history", "history"}},
		{Operation: userdata.OpClearCategories, Categories: []string{"playback"}},
	} {
		if _, err := registry.InvokeUserData(context.Background(), subject, "user", request); !errors.Is(err, userdata.ErrInvalid) {
			t.Fatalf("expected %s to be rejected, got %v", request.Operation, err)
		}
	}
	if len(audit.events) != 0 {
		t.Fatalf("rejected requests must not reach the provider: %#v", audit.events)
	}
}

func TestUserDataStorageChoiceSurvivesRestartAndPackageUpgrade(t *testing.T) {
	t.Parallel()
	for _, server := range []bool{false, true} {
		t.Run(fmt.Sprintf("server=%v", server), func(t *testing.T) {
			grants := []Permission{}
			mode := "browser"
			if server {
				grants = []Permission{PermissionUserData}
				mode = "server"
			}
			registry, _ := enabledUserDataProvider(t, grants)
			assertChoice := func(item Installation) {
				t.Helper()
				body, err := json.Marshal(item)
				var document map[string]any
				if err != nil || json.Unmarshal(body, &document) != nil || document["userDataStorage"] != mode {
					t.Fatalf("storage choice not retained: %s %v", body, err)
				}
			}
			restarted, err := NewRegistry(registry.root)
			if err != nil {
				t.Fatal(err)
			}
			items, err := restarted.List(context.Background())
			if err != nil || len(items) != 1 || items[0].State != StateEnabled {
				t.Fatalf("enabled choice lost: %#v %v", items, err)
			}
			assertChoice(items[0])
			manifest := items[0].Manifest
			manifest.Version = "2.0.0"
			digest := strings.Repeat("a", 64)
			upgraded, err := restarted.Upgrade(context.Background(), testOrigin, manifest, buildExampleWASM(t, "home-rails-fake"), digest)
			if err != nil {
				t.Fatal(err)
			}
			assertChoice(upgraded)
			if _, err := restarted.UserDataProvider(context.Background()); !errors.Is(err, userdata.ErrUnavailable) {
				t.Fatalf("unreviewed update usable: %v", err)
			}
			afterUpgrade, err := NewRegistry(registry.root)
			if err != nil {
				t.Fatal(err)
			}
			items, err = afterUpgrade.List(context.Background())
			if err != nil || len(items) != 1 {
				t.Fatal(err)
			}
			assertChoice(items[0])
			if _, _, err := afterUpgrade.Activate(context.Background(), manifest.ID, digest, grants); err != nil {
				t.Fatal(err)
			}
			if _, err := afterUpgrade.CompleteActivation(context.Background(), manifest.ID); err != nil {
				t.Fatal(err)
			}
			_, err = afterUpgrade.UserDataProvider(context.Background())
			if server && err != nil || !server && !errors.Is(err, userdata.ErrUnavailable) {
				t.Fatalf("wrong storage authority after reactivation: %v", err)
			}
		})
	}
}

// The host reports browser-only activation separately from a usable provider,
// and maps the manifest declaration without applying the catalog's default.
func TestUserDataHostReportsActivationAndDeclarations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	browser, _ := enabledUserDataProvider(t, []Permission{})
	host := browser.UserDataHost()
	if _, err := host.Provider(ctx); !host.Activated(ctx) || !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("browser-only activation: activated=%v %v", host.Activated(ctx), err)
	}
	if got := browser.catalog.Capabilities(ctx); got != (userdata.Capabilities{Enabled: true}) {
		t.Fatalf("browser-only capabilities: %#v", got)
	}
	if _, err := browser.Disable(ctx, UserDataPluginID); err != nil {
		t.Fatal(err)
	}
	if host.Activated(ctx) {
		t.Fatal("a disabled plugin is not activated")
	}
	undeclared, _ := enabledUserDataProviderWith(t, userDataProviderManifest(UserDataPluginID), []Permission{PermissionUserData})
	provider, err := undeclared.UserDataHost().Provider(ctx)
	if err != nil || provider.ID != UserDataPluginID || len(provider.Resources) != 0 || provider.Timeout <= 0 {
		t.Fatalf("undeclared provider: %#v %v", provider, err)
	}
	declared, _ := enabledUserDataProviderV2(t)
	provider, err = declared.UserDataHost().Provider(ctx)
	if err != nil || strings.Join(provider.Resources[UserDataResource], ",") != "home-rails.v1,home-rails.v2" {
		t.Fatalf("declared provider: %#v %v", provider, err)
	}
	if got := declared.catalog.Capabilities(ctx); got != (userdata.Capabilities{Enabled: true, Available: true}) {
		t.Fatalf("v2 capabilities: %#v", got)
	}
	var unconfigured *Registry
	if unconfigured.UserDataHost().Activated(ctx) {
		t.Fatal("an unconfigured registry has no activated plugin")
	}
}

func TestContinueReadsDoNotReplaceLiveData(t *testing.T) {
	host, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
	data := filepath.Join(host.extensionRoot(UserDataPluginID), "data")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	subject := ActorSubject(true, "https://issuer.example", "reader")
	actor, err := host.extensionActor(UserDataPluginID, subject, "user")
	if err != nil || host.establishedActor(actor) {
		t.Fatalf("unexpected initialized actor: %v", err)
	}
	writeOwned(t, host.Registry, "clear-generations-established/"+actor.ID+".json", `{"highWater":0}`)
	before, err := os.Stat(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.InvokeUserData(t.Context(), subject, "user", listContinueRequest("library-a")); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(data)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("Continue replaced the data directory: %v", err)
	}
}

func TestOnlyPureRailLookupsUseLiveData(t *testing.T) {
	host, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
	actor := &Actor{ID: "reader"}
	writeOwned(t, host.Registry, "clear-generations-established/reader.json", `{"highWater":0}`)
	call := userdata.Call{Kind: "resource", Name: userdata.Resource, Method: "GET"}
	for _, op := range []string{userdata.OpListContinue, userdata.OpGetResume, userdata.OpListFavorites} {
		call.Operation = op
		if !host.readOnlyRail(&call, actor) {
			t.Fatalf("expected read-only %s", op)
		}
	}
	for _, op := range []string{userdata.OpListEntityFavorites, userdata.OpGetRecommendationFeedback} {
		call.Operation = op
		if host.readOnlyRail(&call, actor) {
			t.Fatal("collection reads can migrate legacy data")
		}
	}
	writeOwned(t, host.Registry, "collections/reader.json", `{}`)
	writeOwned(t, host.Registry, "collections/new.json", `{}`)
	for _, op := range []string{userdata.OpListEntityFavorites, userdata.OpGetRecommendationFeedback} {
		call.Operation = op
		if !host.readOnlyRail(&call, actor) || host.readOnlyRail(&call, &Actor{ID: "new"}) || host.readOnlyRail(&call, nil) {
			t.Fatalf("wrong workspace for %s", op)
		}
	}
	call.Operation = userdata.OpPutRecommendationFeedback
	if host.readOnlyRail(&call, actor) {
		t.Fatal("feedback update received live data")
	}
	call.Operation = userdata.OpListContinue
	call.Method = "PUT"
	if host.readOnlyRail(&call, actor) {
		t.Fatal("write received a live mount")
	}
}

func TestRecommendationReadsKeepEstablishedCollectionsInPlace(t *testing.T) {
	host, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
	subject := ActorSubject(true, "issuer", "subject")
	actor, err := host.extensionActor(UserDataPluginID, subject, "user")
	if err != nil {
		t.Fatal(err)
	}
	writeOwned(t, host.Registry, "clear-generations-established/"+actor.ID+".json", `{"highWater":0}`)
	writeOwned(t, host.Registry, "collections/"+actor.ID+".json", `{}`)
	data := filepath.Join(host.extensionRoot(UserDataPluginID), "data")
	before, err := os.Stat(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []userdata.Request{{Operation: userdata.OpListEntityFavorites, Kind: "performers"}, {Operation: userdata.OpGetRecommendationFeedback}} {
		if _, err := host.InvokeUserData(t.Context(), subject, "user", command); err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(data)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("%s replaced live data: %v", command.Operation, err)
		}
	}
}
