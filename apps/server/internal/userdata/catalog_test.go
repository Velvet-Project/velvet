package userdata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

// memoryHost is an in-memory transport: no registry, no WASM. It records each
// call and answers with reply.
type memoryHost struct {
	mu          sync.Mutex
	activated   bool
	provider    Provider
	providerErr error
	reply       func(context.Context, Call) (Reply, error)
	calls       []Call
	persisted   int
	persistErr  error
}

func (host *memoryHost) Activated(context.Context) bool { return host.activated }

func (host *memoryHost) Provider(context.Context) (Provider, error) {
	if host.providerErr != nil {
		return Provider{}, host.providerErr
	}
	return host.provider, nil
}

func (host *memoryHost) Invoke(ctx context.Context, _ Provider, call Call) (Reply, error) {
	host.mu.Lock()
	host.calls = append(host.calls, call)
	host.mu.Unlock()
	if host.reply == nil {
		return Reply{OK: true, Payload: echoContract(call)}, nil
	}
	return host.reply(ctx, call)
}

func (host *memoryHost) Persist(context.Context, Provider) error {
	host.mu.Lock()
	defer host.mu.Unlock()
	host.persisted++
	return host.persistErr
}

func (host *memoryHost) sent() []Call {
	host.mu.Lock()
	defer host.mu.Unlock()
	return append([]Call(nil), host.calls...)
}

// echoContract answers a call with the contract it was sent under and, for
// home-rails.v6, the clear generations every v6 answer carries.
func echoContract(call Call) json.RawMessage {
	var sent struct {
		Contract         string           `json:"contract"`
		ClearGenerations ClearGenerations `json:"clearGenerations,omitempty"`
	}
	_ = json.Unmarshal(call.Payload, &sent)
	if sent.Contract == ContractV6 || sent.Contract == ContractV7 || sent.Contract == ContractV8 ||
		sent.Contract == ContractV9 || sent.Contract == ContractV10 || sent.Contract == ContractV11 || sent.Contract == ContractV12 || sent.Contract == ContractV13 {
		sent.ClearGenerations = zeroGenerationsFor(sent.Contract)
	}
	encoded, _ := json.Marshal(sent)
	return encoded
}

// zeroGenerations is a never-cleared home-rails.v6 account's full map.
func zeroGenerations() ClearGenerations { return zeroGenerationsFor(ContractV6) }

// zeroGenerationsFor is a never-cleared account's full map under contract:
// the 10 v6 categories, or all 11 under home-rails.v7.
func zeroGenerationsFor(contract string) ClearGenerations {
	generations := ClearGenerations{}
	for _, category := range CategoriesFor(contract) {
		generations[category] = 0
	}
	return generations
}

type recordingAudit struct {
	mu     sync.Mutex
	events []extensionbroker.AuditEvent
}

func (audit *recordingAudit) RecordExtensionBrokerAudit(_ context.Context, event extensionbroker.AuditEvent) error {
	audit.mu.Lock()
	defer audit.mu.Unlock()
	audit.events = append(audit.events, event)
	return nil
}

func (audit *recordingAudit) outcomes() []string {
	audit.mu.Lock()
	defer audit.mu.Unlock()
	outcomes := []string{}
	for _, event := range audit.events {
		outcomes = append(outcomes, event.Outcome)
	}
	return outcomes
}

// declarations mirror the WASM characterization in the extensions package.
var declarations = map[string]Provider{
	"undeclared": {},
	"v1":         homeRailsProvider(ContractV1),
	"v2":         homeRailsProvider(ContractV2),
	"v3":         homeRailsProvider(ContractV3),
	"v4":         homeRailsProvider(ContractV4),
	"v5":         homeRailsProvider(ContractV5),
	"v6":         homeRailsProvider(ContractV6),
	"v1-v2":      homeRailsProvider(ContractV1, ContractV2),
	"v1-v3":      homeRailsProvider(ContractV1, ContractV2, ContractV3),
	"v1-v5":      homeRailsProvider(ContractV1, ContractV2, ContractV3, ContractV4, ContractV5),
	"v1-v6":      homeRailsProvider(ContractV1, ContractV2, ContractV3, ContractV4, ContractV5, ContractV6),
	"v7":         homeRailsProvider(ContractV7),
	"v1-v7": homeRailsProvider(ContractV1, ContractV2, ContractV3, ContractV4, ContractV5, ContractV6,
		ContractV7),
	"v8": homeRailsProvider(ContractV8),
	"v1-v8": homeRailsProvider(ContractV1, ContractV2, ContractV3, ContractV4, ContractV5, ContractV6,
		ContractV7, ContractV8),
	"v9": homeRailsProvider(ContractV9),
	"v1-v9": homeRailsProvider(ContractV1, ContractV2, ContractV3, ContractV4, ContractV5, ContractV6,
		ContractV7, ContractV8, ContractV9),
	"v10":    homeRailsProvider(ContractV10),
	"v1-v10": homeRailsProvider(contracts[:sinceV11]...),
}

// homeRailsProvider declares contracts for home-rails only.
func homeRailsProvider(contracts ...string) Provider {
	return Provider{Resources: map[string][]string{Resource: contracts}}
}

func newMemoryCatalog(provider Provider) (*Catalog, *memoryHost, *recordingAudit) {
	provider.ID = PluginID
	if provider.Timeout == 0 {
		provider.Timeout = 10 * time.Second
	}
	host := &memoryHost{activated: true, provider: provider}
	audit := &recordingAudit{}
	catalog := New(host)
	catalog.SetAuditRecorder(audit)
	return catalog, host, audit
}

func readFixture(t *testing.T, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func fixtureRequests(t *testing.T) map[string]Request {
	t.Helper()
	var requests map[string]Request
	readFixture(t, "requests.json", &requests)
	return requests
}

const subject = "oidc\x00https://issuer.example\x00private-subject"

// TestContractGatingMatchesTheProviderDeclaration checks, through the catalog
// and an in-memory transport, the contract every operation travels under for
// every declaration: every operation but Core's import needs home-rails.v6
// and is refused without invoking a provider that does not declare it, and
// the import keeps the oldest declared contract that carries it (undeclared
// home-rails means v1).
func TestContractGatingMatchesTheProviderDeclaration(t *testing.T) {
	requests := fixtureRequests(t)
	var want map[string]map[string]string
	readFixture(t, "gating.json", &want)
	if len(want) != len(declarations) {
		t.Fatalf("gating fixture covers %d declarations, want %d", len(want), len(declarations))
	}
	for declaration, operations := range want {
		catalog, host, audit := newMemoryCatalog(declarations[declaration])
		if len(operations) != len(requests) {
			t.Fatalf("%s: fixture covers %d requests, want %d", declaration, len(operations), len(requests))
		}
		for name, expected := range operations {
			before := len(host.sent())
			_, err := catalog.Invoke(context.Background(), subject, "user", requests[name])
			calls := host.sent()
			got := ""
			switch {
			case errors.Is(err, ErrInvalid):
				t.Fatalf("%s/%s: the fixture request is invalid", declaration, name)
			case errors.Is(err, ErrUpgradeRequired):
				got = "upgrade_required"
				if len(calls) != before {
					t.Fatalf("%s/%s: an undeclared contract must not invoke the provider", declaration, name)
				}
			case len(calls) == before:
				t.Fatalf("%s/%s: not invoked: %v", declaration, name, err)
			default:
				// The contract-only answer may not decode for a read; only
				// what was sent matters here.
				var sent struct {
					Contract string `json:"contract"`
				}
				_ = json.Unmarshal(calls[len(calls)-1].Payload, &sent)
				got = sent.Contract
			}
			if got != expected {
				t.Errorf("%s/%s: %q, want %q", declaration, name, got, expected)
			}
		}
		if served := len(host.sent()); len(audit.outcomes()) != served {
			t.Fatalf("%s: %d audit events for %d invocations", declaration, len(audit.outcomes()), served)
		}
	}
}

var (
	wireRequestID = regexp.MustCompile(`^user-data-[0-9a-f]{24}$`)
	wireEnvelope  = regexp.MustCompile(`"method":"([A-Z]+)".*"payload":(\{.*\}),"host":`)
)

// TestWirePayloadsMatchTheWASMCharacterization compares the payload bytes and
// method the catalog hands the transport with the bytes the WASM fake read.
func TestWirePayloadsMatchTheWASMCharacterization(t *testing.T) {
	requests := fixtureRequests(t)
	var wires map[string]map[string]string
	readFixture(t, "wire.json", &wires)
	for declaration, operations := range wires {
		catalog, host, _ := newMemoryCatalog(declarations[declaration])
		for name, wire := range operations {
			_, err := catalog.Invoke(context.Background(), subject, "admin", requests[name])
			if wire == "upgrade_required" {
				if !errors.Is(err, ErrUpgradeRequired) {
					t.Fatalf("%s/%s: %v", declaration, name, err)
				}
				continue
			}
			calls := host.sent()
			if len(calls) == 0 || errors.Is(err, ErrUpgradeRequired) || errors.Is(err, ErrInvalid) {
				t.Fatalf("%s/%s: not invoked: %v", declaration, name, err)
			}
			call := calls[len(calls)-1]
			host.calls = nil
			match := wireEnvelope.FindStringSubmatch(wire)
			if match == nil {
				t.Fatalf("%s/%s: unreadable wire fixture %s", declaration, name, wire)
			}
			if call.Method != match[1] || string(call.Payload) != match[2] {
				t.Errorf("%s/%s:\n got %s %s\nwant %s %s", declaration, name, call.Method, call.Payload, match[1], match[2])
			}
			if !wireRequestID.MatchString(call.RequestID) || call.Subject != subject || call.Role != "admin" {
				t.Errorf("%s/%s: call identity %#v", declaration, name, call)
			}
		}
	}
}

type responseCase struct {
	Name     string          `json:"name"`
	Request  string          `json:"request"`
	Contract string          `json:"contract"`
	Payload  json.RawMessage `json:"payload"`
	Expect   json.RawMessage `json:"expect"`
}

// TestResponsesDecodeAsCharacterized pins result decoding, error mapping and
// null or omitted fields against answers shaped like the first-party plugin's.
func TestResponsesDecodeAsCharacterized(t *testing.T) {
	requests := fixtureRequests(t)
	var cases []responseCase
	readFixture(t, "responses.json", &cases)
	for _, item := range cases {
		catalog, host, audit := newMemoryCatalog(homeRailsProvider(item.Contract))
		host.reply = func(context.Context, Call) (Reply, error) { return Reply{OK: true, Payload: item.Payload}, nil }
		result, err := catalog.Invoke(context.Background(), subject, "user", requests[item.Request])
		got := []byte(`"unavailable"`)
		var cleared *ErrCleared
		switch {
		case err == nil:
			got, _ = json.Marshal(result)
		case errors.As(err, &cleared):
			if errors.Is(err, ErrUnavailable) {
				t.Fatalf("%s: a refusal is not unavailability", item.Name)
			}
			got, _ = json.Marshal(map[string]any{"cleared": cleared.Category, "ClearGenerations": cleared.ClearGenerations})
		case !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRejected) || errors.Is(err, ErrUpgradeRequired):
			t.Fatalf("%s: %v", item.Name, err)
		}
		if !bytes.Equal(canonical(t, got), canonical(t, item.Expect)) {
			t.Errorf("%s:\n got %s\nwant %s", item.Name, got, item.Expect)
		}
		if outcomes := audit.outcomes(); len(outcomes) != 1 || outcomes[0] != "completed" {
			t.Errorf("%s: an answered call audits as completed, got %v", item.Name, outcomes)
		}
	}
}

// canonical re-encodes raw with object keys sorted, so a map's order does not
// matter.
func canonical(t *testing.T, raw []byte) []byte {
	t.Helper()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	encoded, _ := json.Marshal(value)
	return encoded
}

func compact(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, raw); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return buffer.Bytes()
}

func TestInvalidRequestsFailBeforeChoosingAProvider(t *testing.T) {
	catalog, host, audit := newMemoryCatalog(declarations["v1-v6"])
	host.providerErr = errors.New("the provider must not be consulted")
	requests := fixtureRequests(t)
	if _, err := catalog.Invoke(context.Background(), "", "user", requests["list_playlists"]); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an empty subject: %v", err)
	}
	for _, request := range []Request{
		{Operation: "drop_tables"},
		{Operation: OpPutFavorite, LibraryID: "library", SceneID: "scene"},
		{Operation: OpListFavorites, Limit: 201},
		{Operation: OpGetResume, LibraryID: "library-a", SceneID: "../scene"},
		{Operation: OpPutHistory, At: time.Now(), SceneID: "scene-a"},
	} {
		request.ClearGeneration = generation(0)
		if _, err := catalog.Invoke(context.Background(), subject, "user", request); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%#v: %v", request, err)
		}
	}
	if len(host.sent()) != 0 || len(audit.outcomes()) != 0 {
		t.Fatal("invalid requests must not reach the transport or the audit")
	}
}

func generation(value int64) *int64 { return &value }

// A checked write must carry its category's generation, in range, and nothing
// else may carry one; clear_categories takes a non-empty list of unique known
// categories. Each is refused before a provider is chosen.
func TestClearFieldsAreCheckedBeforeChoosingAProvider(t *testing.T) {
	catalog, host, audit := newMemoryCatalog(declarations["v1-v6"])
	host.providerErr = errors.New("the provider must not be consulted")
	requests := fixtureRequests(t)
	without := func(name string) Request {
		request := requests[name]
		request.ClearGeneration = nil
		return request
	}
	with := func(name string, value int64) Request {
		request := requests[name]
		request.ClearGeneration = generation(value)
		return request
	}
	clear := func(categories ...string) Request {
		return Request{Operation: OpClearCategories, Categories: categories}
	}
	for name, request := range map[string]Request{
		"a write without a generation":       without("put_resume"),
		"a removal without a generation":     without("delete_playlist"),
		"a sync apply without a generation":  without("sync_apply_delete"),
		"a feedback change without one":      without("put_recommendation_feedback"),
		"a negative generation":              with("put_history", -1),
		"a generation past 15 digits":        with("put_history", MaximumClearGeneration+1),
		"a read with a generation":           with("list_history", 0),
		"a clear with a generation":          with("clear_history", 0),
		"an erase with a generation":         with("erase_user_data", 0),
		"a feedback reset with a generation": with("put_recommendation_feedback_reset", 0),
		"a sync read with a generation":      with("sync_get", 0),
		"an import with a generation":        with("import", 0),
		"an import without generations": func() Request {
			r := requests["import"]
			r.ClearGenerations = nil
			return r
		}(),
		"an import without scene_favorites": func() Request {
			r := requests["import_partial"]
			r.ClearGenerations = ClearGenerations{CategoryResume: 0}
			return r
		}(),
		"an import with an unknown category": func() Request {
			r := requests["import_partial"]
			r.ClearGenerations = ClearGenerations{CategoryResume: 0, CategorySceneFavorites: 0, "playback": 0}
			return r
		}(),
		"an import with a generation out of range": func() Request {
			r := requests["import_partial"]
			r.ClearGenerations = ClearGenerations{CategoryResume: -1, CategorySceneFavorites: 0}
			return r
		}(),
		"generations on another operation": func() Request {
			r := requests["put_history"]
			r.ClearGenerations = zeroGenerations()
			return r
		}(),
		"no categories":                       clear(),
		"an unknown category":                 clear("history", "playback"),
		"a repeated category":                 clear("history", "history"),
		"an empty category":                   clear(""),
		"categories on another operation":     {Operation: OpEraseAll, Categories: []string{"history"}},
		"categories on a write":               func() Request { r := requests["put_history"]; r.Categories = []string{"history"}; return r }(),
		"a generation and categories at once": {Operation: OpClearCategories, Categories: []string{"history"}, ClearGeneration: generation(0)},
	} {
		if Valid(request) {
			t.Errorf("%s: Valid accepted it", name)
		}
		if _, err := catalog.Invoke(context.Background(), subject, "user", request); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(host.sent()) != 0 || len(audit.outcomes()) != 0 {
		t.Fatal("invalid requests must not reach the transport or the audit")
	}
	if !Valid(clear(Categories...)) || !Valid(with("put_history", MaximumClearGeneration)) {
		t.Fatal("every category at once, and the largest generation, are valid")
	}
}

// Every checked write maps to the category whose generation it carries;
// reads, clears, the import and a feedback reset map to none.
func TestCheckedCategoriesFollowTheOperation(t *testing.T) {
	requests := fixtureRequests(t)
	want := map[string]string{
		"put_resume": CategoryResume, "delete_resume": CategoryResume,
		"put_favorite": CategorySceneFavorites, "delete_favorite": CategorySceneFavorites,
		"put_entity_favorite": CategoryEntityFavoritesStudios, "put_entity_favorite_no_image": CategoryEntityFavoritesTags,
		"delete_entity_favorite": CategoryEntityFavoritesTags,
		"put_setting":            CategorySettings, "delete_setting": CategorySettings,
		"put_playlist": CategoryPlaylists, "put_playlist_described_empty": CategoryPlaylists, "delete_playlist": CategoryPlaylists,
		"put_history": CategoryHistory, "put_history_minimal": CategoryHistory, "put_history_measured": CategoryHistory,
		"put_recommendation_feedback": CategoryRecommendationFeedback,
		"sync_apply":                  CategoryPlaylists, "sync_apply_delete": CategorySettings,
		"put_saved_search": CategorySavedSearches, "put_saved_search_minimal": CategorySavedSearches,
		"delete_saved_search": CategorySavedSearches,
		"put_clip":            CategoryClips, "put_clip_from_zero": CategoryClips, "delete_clip": CategoryClips,
		"put_timed_action_choice": CategorySettings, "put_timed_action_choice_unnamed": CategorySettings,
		"delete_timed_action_choice": CategorySettings, "put_rating": CategoryRatings, "delete_rating": CategoryRatings,
	}
	for name, request := range requests {
		if got := CheckedCategory(request); got != want[name] {
			t.Errorf("%s: %q, want %q", name, got, want[name])
		}
	}
	for kind, category := range map[string]string{"resume": CategoryResume, "scene_favorite": CategorySceneFavorites,
		"playlist": CategoryPlaylists, "history": CategoryHistory, "setting": CategorySettings, "unknown": ""} {
		if got := SyncCategory(SyncTarget{Kind: kind}); got != category {
			t.Errorf("sync %s: %q", kind, got)
		}
	}
	for _, kind := range EntityFavoriteKinds {
		if got := SyncCategory(SyncTarget{Kind: "entity_favorite", EntityKind: kind}); got != "entity_favorites."+kind {
			t.Errorf("sync entity %s: %q", kind, got)
		}
	}
	if got := SyncCategory(SyncTarget{Kind: "entity_favorite", EntityKind: "scenes"}); got != "" {
		t.Errorf("sync entity of an unknown kind: %q", got)
	}
}

// The header lists every category in canonical order, the way RFC 8941
// serializes a Dictionary of Integers.
func TestClearGenerationsHeaderIsCanonical(t *testing.T) {
	generations := zeroGenerations()
	generations[CategorySceneFavorites] = 2
	generations[CategoryEntityFavoritesTags] = 1
	generations[CategoryHistory] = 3
	want := "resume=0, scene_favorites=2, entity_favorites.performers=0, entity_favorites.studios=0, " +
		"entity_favorites.tags=1, playlists=0, history=3, settings=0, recommendation_feedback=0, release_following=0"
	if got := generations.Header(); got != want {
		t.Fatalf("header:\n got %s\nwant %s", got, want)
	}
	if !generations.Valid() {
		t.Fatal("a full map is valid")
	}
	delete(generations, CategorySettings)
	if generations.Valid() {
		t.Fatal("a map missing a category is not valid")
	}
}

// A refusal is its own error, never unavailability, and it carries the map.
func TestARefusalIsErrClearedWithTheAccountsGenerations(t *testing.T) {
	catalog, host, audit := newMemoryCatalog(declarations["v6"])
	generations := zeroGenerations()
	generations[CategoryHistory] = 4
	answer, _ := json.Marshal(map[string]any{"contract": ContractV6, "status": "erased", "category": CategoryHistory,
		"clearGenerations": generations})
	host.reply = func(context.Context, Call) (Reply, error) { return Reply{OK: true, Payload: answer}, nil }
	_, err := catalog.Invoke(context.Background(), subject, "user", fixtureRequests(t)["put_history"])
	var cleared *ErrCleared
	if !errors.As(err, &cleared) || errors.Is(err, ErrUnavailable) || cleared.Category != CategoryHistory ||
		cleared.ClearGenerations[CategoryHistory] != 4 || !cleared.ClearGenerations.Valid() {
		t.Fatalf("refusal: %#v %v", cleared, err)
	}
	if outcomes := audit.outcomes(); strings.Join(outcomes, ",") != "completed" {
		t.Fatalf("a refusal is an answered call: %v", outcomes)
	}
}

func TestProviderUnavailabilityPassesThroughUnaudited(t *testing.T) {
	catalog, host, audit := newMemoryCatalog(declarations["v1-v6"])
	cause := errors.Join(ErrUnavailable, errors.New("registry listing failed"))
	host.providerErr = cause
	_, err := catalog.Invoke(context.Background(), subject, "user", fixtureRequests(t)["list_continue"])
	if err != cause || catalog.Available(context.Background()) != cause {
		t.Fatalf("provider errors pass through unchanged, got %v", err)
	}
	if len(host.sent()) != 0 || len(audit.outcomes()) != 0 {
		t.Fatal("no provider means no invocation and no audit")
	}
}

func TestTransportOutcomesMapToUnavailableAndAreAudited(t *testing.T) {
	requests := fixtureRequests(t)
	for _, item := range []struct {
		name    string
		reply   func(context.Context, Call) (Reply, error)
		outcome string
		message string
	}{
		{"transport failure", func(context.Context, Call) (Reply, error) { return Reply{}, errors.New("runner failed") },
			"failed", "user data provider unavailable"},
		{"deadline", func(ctx context.Context, _ Call) (Reply, error) { <-ctx.Done(); return Reply{}, ctx.Err() },
			"deadline_exceeded", "user data provider unavailable"},
		{"deadline reported as another error", func(ctx context.Context, _ Call) (Reply, error) {
			<-ctx.Done()
			return Reply{}, errors.New("sandbox stopped")
		}, "deadline_exceeded", "user data provider unavailable"},
		{"rejection", func(context.Context, Call) (Reply, error) { return Reply{Error: "quota exceeded"}, nil },
			"rejected", "user data provider unavailable: user data provider rejected the operation: quota exceeded"},
		{"rejection without detail", func(context.Context, Call) (Reply, error) { return Reply{}, nil },
			"rejected", "user data provider unavailable: user data provider rejected the operation: request rejected"},
		{"answer outside the contract", func(context.Context, Call) (Reply, error) {
			return Reply{OK: true, Payload: json.RawMessage(`{"contract":"home-rails.v9"}`)}, nil
		}, "completed", "user data provider unavailable"},
	} {
		catalog, host, audit := newMemoryCatalog(declarations["v1-v6"])
		catalog.SetTimeout(50 * time.Millisecond)
		host.reply = item.reply
		_, err := catalog.Invoke(context.Background(), subject, "user", requests["list_continue"])
		if !errors.Is(err, ErrUnavailable) || err.Error() != item.message {
			t.Fatalf("%s: %v", item.name, err)
		}
		if errors.Is(err, ErrRejected) != (item.outcome == "rejected") {
			t.Fatalf("%s: rejection classification %v", item.name, err)
		}
		if outcomes := audit.outcomes(); strings.Join(outcomes, ",") != item.outcome {
			t.Fatalf("%s: audited %v", item.name, outcomes)
		}
	}
}

func TestAuditEventsAreBoundedAndRedacted(t *testing.T) {
	catalog, _, audit := newMemoryCatalog(declarations["v1-v6"])
	if _, err := catalog.Invoke(context.Background(), subject, "user", fixtureRequests(t)["put_history"]); err != nil {
		t.Fatal(err)
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if len(audit.events) != 1 {
		t.Fatalf("one invocation, one event: %#v", audit.events)
	}
	event := audit.events[0]
	if event.ContractVersion != extensionbroker.ContractVersion || event.ExtensionID != PluginID || event.Method != OpPutHistory ||
		event.Host != "user-data" || event.Outcome != "completed" || !wireRequestID.MatchString(event.RequestID) || event.OccurredAt.IsZero() {
		t.Fatalf("unexpected audit event: %#v", event)
	}
	encoded, _ := json.Marshal(event)
	for _, private := range []string{"private-subject", "scene-a", "studio-1", "Title"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("audit event carries %q: %s", private, encoded)
		}
	}
}

func TestRolesOtherThanAdminReachTheProviderAsUser(t *testing.T) {
	catalog, host, _ := newMemoryCatalog(declarations["v1-v6"])
	for _, role := range []string{"user", "admin", "system", ""} {
		if _, err := catalog.Invoke(context.Background(), subject, role, fixtureRequests(t)["clear_history"]); err != nil {
			t.Fatal(err)
		}
	}
	roles := []string{}
	for _, call := range host.sent() {
		roles = append(roles, call.Role)
	}
	if strings.Join(roles, ",") != "user,admin,user,user" {
		t.Fatalf("roles: %v", roles)
	}
}

func TestTimeoutIsTheSmallerOfTheCatalogAndProviderLimits(t *testing.T) {
	deadlineOf := func(catalogTimeout, providerTimeout time.Duration) time.Duration {
		catalog, host, _ := newMemoryCatalog(Provider{Resources: map[string][]string{Resource: contracts}, Timeout: providerTimeout})
		catalog.SetTimeout(catalogTimeout)
		var remaining time.Duration
		host.reply = func(ctx context.Context, call Call) (Reply, error) {
			deadline, _ := ctx.Deadline()
			remaining = time.Until(deadline)
			return Reply{OK: true, Payload: echoContract(call)}, nil
		}
		if _, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: OpEraseAll}); err != nil {
			t.Fatal(err)
		}
		return remaining
	}
	near := func(got, want time.Duration) bool { return got <= want && got > want-time.Second }
	if got := deadlineOf(0, time.Minute); !near(got, DefaultTimeout) {
		t.Fatalf("default timeout: %s", got)
	}
	if got := deadlineOf(30*time.Second, 10*time.Second); !near(got, 10*time.Second) {
		t.Fatalf("the provider limit caps the catalog timeout: %s", got)
	}
	if got := deadlineOf(2*time.Second, 10*time.Second); !near(got, 2*time.Second) {
		t.Fatalf("an override below the provider limit: %s", got)
	}
}

func TestImportIsPersistedBeforeItIsAcknowledged(t *testing.T) {
	requests := fixtureRequests(t)
	catalog, host, _ := newMemoryCatalog(declarations["v1-v6"])
	if _, err := catalog.Invoke(context.Background(), subject, "user", requests["import"]); err != nil || host.persisted != 1 {
		t.Fatalf("import must be persisted: %v %d", err, host.persisted)
	}
	if _, err := catalog.Invoke(context.Background(), subject, "user", requests["put_resume"]); err != nil || host.persisted != 1 {
		t.Fatalf("only an import is persisted: %v %d", err, host.persisted)
	}
	host.persistErr = errors.New("fsync failed")
	if _, err := catalog.Invoke(context.Background(), subject, "user", requests["import"]); err != ErrUnavailable {
		t.Fatalf("an unpersisted import is unavailable: %v", err)
	}
	host.persistErr = nil
	host.reply = func(context.Context, Call) (Reply, error) { return Reply{Error: "rejected"}, nil }
	if _, err := catalog.Invoke(context.Background(), subject, "user", requests["import"]); !errors.Is(err, ErrRejected) || host.persisted != 2 {
		t.Fatalf("a rejected import is not persisted: %v %d", err, host.persisted)
	}
}

func TestCapabilitiesFollowTheDeclaredContracts(t *testing.T) {
	// Every user operation needs home-rails.v6, so no feature is offered
	// without it.
	for declaration, want := range map[string]Capabilities{
		"undeclared": {Enabled: true, Available: true},
		"v1-v3":      {Enabled: true, Available: true},
		"v4":         {Enabled: true, Available: true},
		"v1-v5":      {Enabled: true, Available: true},
		"v6":         {Enabled: true, Available: true, Sync: true, MeasuredHistory: true, RecommendationFeedback: true},
		"v1-v6":      {Enabled: true, Available: true, Sync: true, MeasuredHistory: true, RecommendationFeedback: true},
	} {
		catalog, _, _ := newMemoryCatalog(declarations[declaration])
		if got := catalog.Capabilities(context.Background()); got != want {
			t.Errorf("%s: %#v, want %#v", declaration, got, want)
		}
	}
	catalog, host, _ := newMemoryCatalog(declarations["v1-v6"])
	host.providerErr = ErrUnavailable
	if got := catalog.Capabilities(context.Background()); got != (Capabilities{Enabled: true}) {
		t.Fatalf("browser-only activation: %#v", got)
	}
	host.activated = false
	if got := catalog.Capabilities(context.Background()); got != (Capabilities{}) {
		t.Fatalf("inactive plugin: %#v", got)
	}
}

func TestHideContinueV11WireAndClearRefusal(t *testing.T) {
	catalog, host, _ := newMemoryCatalog(homeRailsProvider(ContractV10, ContractV11))
	generation := int64(2)
	input := Request{Operation: OpHideContinue, LibraryID: "library-a", SceneID: "scene-a", ClearGeneration: &generation}
	generations := zeroGenerationsFor(ContractV10)
	generations[CategoryResume] = generation
	host.reply = func(_ context.Context, _ Call) (Reply, error) {
		return Reply{OK: true, Payload: echoContractV11(t, generations, false)}, nil
	}
	result, err := catalog.Invoke(context.Background(), subject, "user", input)
	if err != nil || len(result.ClearGenerations) != 13 || result.ClearGenerations[CategoryResume] != 2 {
		t.Fatalf("hide answer: %#v, %v", result, err)
	}
	got := host.sent()
	const wire = `{"contract":"home-rails.v11","operation":"hide_continue","libraryId":"library-a","sceneId":"scene-a","clearGeneration":2}`
	if len(got) != 1 || got[0].Name != Resource || got[0].Method != http.MethodDelete || string(got[0].Payload) != wire {
		t.Fatalf("hide calls: %#v", got)
	}

	generations[CategoryResume]++
	host.reply = func(_ context.Context, _ Call) (Reply, error) {
		return Reply{OK: true, Payload: echoContractV11(t, generations, true)}, nil
	}
	_, err = catalog.Invoke(context.Background(), subject, "user", input)
	var cleared *ErrCleared
	if !errors.As(err, &cleared) || cleared.Category != CategoryResume || cleared.ClearGenerations[CategoryResume] != 3 {
		t.Fatalf("hide refusal: %v", err)
	}
}

func echoContractV11(t *testing.T, generations ClearGenerations, refused bool) json.RawMessage {
	t.Helper()
	answer := map[string]any{"contract": "home-rails.v11", "clearGenerations": generations}
	if refused {
		answer["status"] = "erased"
		answer["category"] = "resume"
	}
	payload, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}
