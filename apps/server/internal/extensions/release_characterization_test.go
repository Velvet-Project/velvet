package extensions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// These tests characterize release following as Core speaks it to the
// app.velvetproject.user-data plugin (the release-following resource and the
// release-schedule task) and to the performer-releases source, through the
// real WASI runner. Their expectations live in ../userdata/testdata and were
// recorded before release following moved into the userdata catalog; the
// catalog's in-memory tests read the same files.

// releaseFollowingPort is release follow-state and the release-schedule task
// as the releases service consumes them.
type releaseFollowingPort interface {
	InvokeReleaseFollowing(context.Context, string, string, releases.Command) (releases.Snapshot, error)
	TakeDueReleaseCheck(context.Context, time.Time) (*releases.Job, error)
	CompleteReleaseCheck(context.Context, time.Time, *releases.Job, releases.Result) error
}

// releaseFollowingFor is the implementation under test: the userdata
// catalog, since release following moved there.
func releaseFollowingFor(host *userDataTestHost) releaseFollowingPort { return host.catalog }

type releaseFixtureRequest struct {
	Surface string           `json:"surface"`
	Role    string           `json:"role"`
	Command releases.Command `json:"command"`
	ActorID string           `json:"actorId"`
}

func releaseFixtureRequests(t *testing.T) map[string]releaseFixtureRequest {
	t.Helper()
	var requests map[string]releaseFixtureRequest
	readUserDataFixture(t, "release-requests.json", &requests)
	return requests
}

// releaseUserDataManifest is the user-data provider declaring homeRails and
// release contracts (nil leaves that resource undeclared) and tasks.
func releaseUserDataManifest(homeRails, release, tasks []string) Manifest {
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.Resources = []string{UserDataResource, userdata.ReleaseResource}
	manifest.ResourceContracts = map[string][]string{}
	if homeRails != nil {
		manifest.ResourceContracts[UserDataResource] = homeRails
	}
	if release != nil {
		manifest.ResourceContracts[userdata.ReleaseResource] = release
	}
	manifest.Tasks = tasks
	return manifest
}

// releaseHost is a registry with the user-data provider (and, when source is
// set, the performer-releases source) installed from the home-rails fake.
// Both the registry and the catalog record into the returned audit.
func releaseHost(t *testing.T, manifest Manifest, source bool) (*userDataTestHost, *recordingUserDataAudit) {
	t.Helper()
	base, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := userDataCatalogFor(base)
	host.SetUserDataTimeout(successDeadline(userdata.DefaultTimeout))
	audit := &recordingUserDataAudit{}
	base.SetCapabilityAuditRecorder(audit)
	host.catalog.SetAuditRecorder(audit)
	install := func(manifest Manifest, grants []Permission) {
		digest := hex.EncodeToString(make([]byte, 32))
		if _, err := base.Install(context.Background(), testOrigin, manifest, homeRailsFake(t), digest); err != nil {
			t.Fatal(err)
		}
		if _, _, err := base.Activate(context.Background(), manifest.ID, digest, grants); err != nil {
			t.Fatal(err)
		}
		if _, err := base.CompleteActivation(context.Background(), manifest.ID); err != nil {
			t.Fatal(err)
		}
	}
	install(manifest, []Permission{PermissionUserData})
	if source {
		sourceManifest := releaseSourceManifest()
		sourceManifest.Limits.MaxStorageBytes = 1 << 20
		install(sourceManifest, []Permission{PermissionHTTPFetch})
	}
	return host, audit
}

func fullReleaseHost(t *testing.T) (*userDataTestHost, *recordingUserDataAudit) {
	t.Helper()
	return releaseHost(t, releaseUserDataManifest([]string{userdata.ContractV6}, []string{releases.Contract, userdata.ReleaseContractV2},
		[]string{"release-schedule"}), true)
}

// releaseGenerations is a full clear-generation map, as release-following.v2
// answers carry it.
func releaseGenerations() map[string]int64 {
	generations := map[string]int64{}
	// A release-following.v2 answer carries the 10 home-rails.v6 categories.
	for _, category := range userdata.CategoriesFor(userdata.ReleaseContractV2) {
		generations[category] = 0
	}
	return generations
}

// scriptRelease makes the fake answer the next release calls to id.
func scriptRelease(t *testing.T, registry *Registry, id string, script map[string]any) {
	t.Helper()
	data := filepath.Join(registry.extensionRoot(id), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "release-script.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(data, "release-wire.json"))
}

func releaseExtension(surface string) string {
	if surface == "performer-releases" {
		return releaseSourcePlugin
	}
	return UserDataPluginID
}

// callRelease sends one fixture request and returns Core's answer.
func callRelease(host *userDataTestHost, request releaseFixtureRequest) (any, error) {
	ctx := context.Background()
	port := releaseFollowingFor(host)
	switch request.Surface {
	case "release-following":
		return port.InvokeReleaseFollowing(ctx, releaseAuditSubject, request.Role, request.Command)
	case "release-schedule":
		if request.Command.Operation == "due" {
			return port.TakeDueReleaseCheck(ctx, request.Command.At)
		}
		var result releases.Result
		if request.Command.Result != nil {
			result = *request.Command.Result
		}
		return "completed", port.CompleteReleaseCheck(ctx, request.Command.At, request.Command.Job, result)
	case "performer-releases":
		return host.FetchPerformerReleases(ctx, request.ActorID)
	}
	return nil, fmt.Errorf("unknown surface %q", request.Surface)
}

// releaseErrorClass names the sentinel a release call failed with.
func releaseErrorClass(err error) string {
	var cleared *userdata.ErrCleared
	switch {
	case errors.As(err, &cleared):
		return "cleared " + cleared.Category + " " + cleared.ClearGenerations.Header()
	case errors.Is(err, userdata.ErrUpgradeRequired):
		return "upgrade_required"
	case errors.Is(err, ErrInvalid) || errors.Is(err, userdata.ErrInvalid):
		return "invalid"
	case errors.Is(err, userdata.ErrUnavailable):
		return "unavailable"
	case errors.Is(err, releases.ErrUnavailable):
		return "source_unavailable"
	}
	return "error: " + err.Error()
}

// recordedReleaseWire is the request the fake last recorded for id, with the
// random request ID and per-installation pseudonym normalized.
func recordedReleaseWire(t *testing.T, registry *Registry, id string, answer any) string {
	t.Helper()
	var wire string
	if id == releaseSourcePlugin {
		result, ok := answer.(releases.Result)
		if !ok || len(result.Items) == 0 {
			t.Fatalf("source answer carries no wire: %#v", answer)
		}
		for _, item := range result.Items {
			wire += item.Title
		}
	} else {
		raw, err := os.ReadFile(filepath.Join(registry.extensionRoot(id), "data", "release-wire.json"))
		if err != nil {
			t.Fatal(err)
		}
		wire = strings.TrimSpace(string(raw))
	}
	if !echoRequestID.MatchString(wire) {
		t.Fatalf("request ID missing from %s", wire)
	}
	wire = echoRequestID.ReplaceAllString(wire, `"requestId":"user-data-REQUEST"`)
	return echoActorID.ReplaceAllString(wire, `"actor":{"id":"PSEUDONYM"`)
}

// wireScript is an answer every request of surface decodes.
func wireScript(surface string) map[string]any {
	switch surface {
	case "release-schedule":
		return map[string]any{"ok": true, "answer": map[string]any{"contract": releases.Contract, "job": nil}}
	case "performer-releases":
		return map[string]any{"ok": true, "echoTitles": true}
	}
	return map[string]any{"ok": true, "answer": map[string]any{"contract": userdata.ReleaseContractV2, "clearGenerations": releaseGenerations()}}
}

// TestReleaseWireRequestsAreCharacterized pins the exact bytes the plugin and
// the source read for every release request.
func TestReleaseWireRequestsAreCharacterized(t *testing.T) {
	requests := releaseFixtureRequests(t)
	host, _ := fullReleaseHost(t)
	wires := map[string]string{}
	for _, name := range sortedKeys(requests) {
		request := requests[name]
		id := releaseExtension(request.Surface)
		scriptRelease(t, host.Registry, id, wireScript(request.Surface))
		answer, err := callRelease(host, request)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		wires[name] = recordedReleaseWire(t, host.Registry, id, answer)
	}
	if *updateUserDataGoldens {
		writeUserDataFixture(t, "release-wire.json", wires)
		return
	}
	var want map[string]string
	readUserDataFixture(t, "release-wire.json", &want)
	if len(want) != len(requests) {
		t.Fatalf("release wire fixture has %d requests, want %d", len(want), len(requests))
	}
	for name, wire := range want {
		if wires[name] != wire {
			t.Errorf("%s wire bytes changed:\n got %s\nwant %s", name, wires[name], wire)
		}
	}
}

type releaseResponseCase struct {
	Name    string          `json:"name"`
	Request string          `json:"request"`
	OK      bool            `json:"ok"`
	Payload json.RawMessage `json:"payload"`
}

// releaseAnswer is what Core made of one answer, and how it was audited.
type releaseAnswer struct {
	Answer json.RawMessage `json:"answer"`
	Audit  string          `json:"audit"`
}

func describeReleaseAnswer(t *testing.T, value any, err error, audit *recordingUserDataAudit) releaseAnswer {
	t.Helper()
	answer := releaseAnswer{}
	if err != nil {
		answer.Answer, _ = json.Marshal(releaseErrorClass(err))
	} else {
		answer.Answer, _ = json.Marshal(value)
	}
	events := audit.take()
	if len(events) != 1 {
		t.Fatalf("want one audit event, got %#v", events)
	}
	event := events[0]
	answer.Audit = event.ExtensionID + " " + event.Host + "." + event.Method + " " + event.Outcome
	return answer
}

// TestReleaseResponsesDecodeAsCharacterized pins answer decoding, empty-list
// normalization, error mapping and the audited outcome of every answer.
func TestReleaseResponsesDecodeAsCharacterized(t *testing.T) {
	requests := releaseFixtureRequests(t)
	var cases []releaseResponseCase
	readUserDataFixture(t, "release-responses.json", &cases)
	host, audit := fullReleaseHost(t)
	got := map[string]releaseAnswer{}
	for _, item := range cases {
		request, known := requests[item.Request]
		if !known {
			t.Fatalf("%s: unknown request %q", item.Name, item.Request)
		}
		scriptRelease(t, host.Registry, releaseExtension(request.Surface), map[string]any{"ok": item.OK, "answer": item.Payload})
		value, err := callRelease(host, request)
		got[item.Name] = describeReleaseAnswer(t, value, err, audit)
	}
	if *updateUserDataGoldens {
		writeUserDataFixture(t, "release-answers.json", got)
		return
	}
	var want map[string]releaseAnswer
	readUserDataFixture(t, "release-answers.json", &want)
	if len(want) != len(cases) {
		t.Fatalf("release answer fixture has %d cases, want %d", len(want), len(cases))
	}
	for name, expected := range want {
		actual := got[name]
		if string(compactJSON(t, actual.Answer)) != string(compactJSON(t, expected.Answer)) || actual.Audit != expected.Audit {
			t.Errorf("%s:\n got %s (%s)\nwant %s (%s)", name, actual.Answer, actual.Audit, expected.Answer, expected.Audit)
		}
	}
}

func compactJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	encoded, _ := json.Marshal(value)
	return encoded
}

// TestReleaseAnswerBoundsAreCharacterized pins the list bounds Core enforces
// on a release-following answer: 100 follows, 500 items with 100 follow IDs
// each, and 2,000 choices.
func TestReleaseAnswerBoundsAreCharacterized(t *testing.T) {
	host, audit := fullReleaseHost(t)
	follow := func(index int) map[string]any {
		id := fmt.Sprintf("performer-%d", index)
		return map[string]any{"id": id, "libraryId": "library-a", "performerId": id, "name": "Performer",
			"sourceActorId": "ActorA", "createdAt": "2026-11-01T00:00:00Z", "nextCheckAt": "2026-11-06T18:00:00Z", "status": "active"}
	}
	item := func(index, followIDs int) map[string]any {
		ids := make([]string, followIDs)
		for position := range ids {
			ids[position] = fmt.Sprintf("performer-%d", position)
		}
		return map[string]any{"externalId": fmt.Sprintf("Video%d", index), "code": "ABC-001", "title": "Release",
			"date": "2026-10-06", "followIds": ids, "state": "new", "discoveredAt": "2026-11-06T12:00:00Z"}
	}
	answer := func(follows, items, followIDs, choices int) map[string]any {
		answer := map[string]any{"contract": userdata.ReleaseContractV2, "clearGenerations": releaseGenerations()}
		list := []any{}
		for index := range follows {
			list = append(list, follow(index))
		}
		answer["follows"] = list
		list = []any{}
		for index := range items {
			list = append(list, item(index, followIDs))
		}
		answer["items"] = list
		chosen := map[string]string{}
		for index := range choices {
			chosen[fmt.Sprintf("Video%d", index)] = "ignored"
		}
		answer["choices"] = chosen
		return answer
	}
	get := releases.Command{Operation: "get", At: time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	for _, test := range []struct {
		name                               string
		follows, items, followIDs, choices int
		accepted                           bool
	}{
		{"at every bound", 100, 500, 1, 2000, true},
		{"follow IDs at the bound", 1, 1, 100, 0, true},
		{"too many follows", 101, 0, 0, 0, false},
		{"too many items", 0, 501, 0, 0, false},
		{"too many follow IDs", 0, 1, 101, 0, false},
		{"too many choices", 0, 0, 0, 2001, false},
	} {
		scriptRelease(t, host.Registry, UserDataPluginID, map[string]any{"ok": true,
			"answer": answer(test.follows, test.items, test.followIDs, test.choices)})
		snapshot, err := releaseFollowingFor(host).InvokeReleaseFollowing(context.Background(), releaseAuditSubject, "user", get)
		outcomes := audit.take()
		if test.accepted {
			if err != nil || len(snapshot.Follows) != test.follows || len(snapshot.Items) != test.items || len(snapshot.Choices) != test.choices {
				t.Fatalf("%s: %v %d %d %d", test.name, err, len(snapshot.Follows), len(snapshot.Items), len(snapshot.Choices))
			}
		} else if !errors.Is(err, userdata.ErrUnavailable) || errors.Is(err, userdata.ErrUpgradeRequired) {
			t.Fatalf("%s: want unavailable, got %v", test.name, err)
		}
		want := "completed"
		if !test.accepted {
			want = "failed"
		}
		if len(outcomes) != 1 || outcomes[0].Outcome != want {
			t.Fatalf("%s: audit %#v", test.name, outcomes)
		}
	}
}

// TestReleaseGatingIsPerResource pins that release following needs its own
// declared contract (it has no default) and the release-schedule task,
// independent of what the provider declares for home-rails.
func TestReleaseGatingIsPerResource(t *testing.T) {
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	get := releases.Command{Operation: "get", At: at}
	for _, test := range []struct {
		name               string
		homeRails, release []string
		tasks              []string
		get, due           string
	}{
		{"release declared, home-rails undeclared", nil, []string{releases.Contract, userdata.ReleaseContractV2}, []string{"release-schedule"}, "completed", "completed"},
		{"home-rails declared, release undeclared", []string{userdata.ContractV1, userdata.ContractV6}, nil, []string{"release-schedule"}, "upgrade_required", "upgrade_required"},
		{"only release v1: account commands need v2", []string{userdata.ContractV6}, []string{releases.Contract}, []string{"release-schedule"}, "upgrade_required", "completed"},
		{"only release v2: the schedule keeps v1", []string{userdata.ContractV6}, []string{userdata.ReleaseContractV2}, []string{"release-schedule"}, "completed", "upgrade_required"},
		{"only an unknown release contract", []string{userdata.ContractV1}, []string{"release-following.v3"}, []string{"release-schedule"}, "upgrade_required", "upgrade_required"},
		{"release declared without the task", []string{userdata.ContractV1}, []string{releases.Contract, userdata.ReleaseContractV2}, []string{"migrate"}, "completed", "upgrade_required"},
		{"the task without the release contract", []string{userdata.ContractV1}, nil, []string{"release-schedule"}, "upgrade_required", "upgrade_required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			host, audit := releaseHost(t, releaseUserDataManifest(test.homeRails, test.release, test.tasks), false)
			scriptRelease(t, host.Registry, UserDataPluginID, map[string]any{"ok": true, "answers": map[string]any{
				userdata.ReleaseResource:     map[string]any{"contract": userdata.ReleaseContractV2, "clearGenerations": releaseGenerations()},
				userdata.ReleaseScheduleTask: map[string]any{"contract": releases.Contract, "job": nil}}})
			port := releaseFollowingFor(host)
			class := func(err error) string {
				if err == nil {
					return "completed"
				}
				return releaseErrorClass(err)
			}
			_, err := port.InvokeReleaseFollowing(context.Background(), releaseAuditSubject, "user", get)
			if got := class(err); got != test.get {
				t.Fatalf("get: %s, want %s", got, test.get)
			}
			_, err = port.TakeDueReleaseCheck(context.Background(), at)
			if got := class(err); got != test.due {
				t.Fatalf("due: %s, want %s", got, test.due)
			}
			for _, event := range audit.take() {
				want := "completed"
				if event.Host == "release-following" && test.get != "completed" || event.Host == "release-schedule" && test.due != "completed" {
					want = "denied"
				}
				if event.Outcome != want {
					t.Fatalf("audit %#v, want %s", event, want)
				}
			}
		})
	}
}

// TestInvalidReleaseRequestsFailBeforeTheProvider pins Core's own request
// validation: nothing reaches the plugin and the audit says rejected.
func TestInvalidReleaseRequestsFailBeforeTheProvider(t *testing.T) {
	t.Parallel()
	host, audit := fullReleaseHost(t)
	scriptRelease(t, host.Registry, UserDataPluginID, map[string]any{"ok": true, "answer": map[string]any{"contract": releases.Contract}})
	port := releaseFollowingFor(host)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	follow := &releases.Follow{ID: "performer-1", LibraryID: "library-a", PerformerID: "performer-1", Name: "Alice", SourceActorID: "ActorA"}
	for _, test := range []struct {
		name, subject string
		command       releases.Command
		operation     string
	}{
		{"no subject", "", releases.Command{Operation: "get", At: at}, "get"},
		{"unknown operation", releaseAuditSubject, releases.Command{Operation: "export", At: at}, "invalid"},
		{"follow without time", releaseAuditSubject, releases.Command{Operation: "follow", Follow: follow}, "follow"},
		{"follow for another performer", releaseAuditSubject, releases.Command{Operation: "follow", At: at,
			Follow: &releases.Follow{ID: "performer-1", LibraryID: "library-a", PerformerID: "performer-2", Name: "Alice", SourceActorID: "ActorA"}}, "follow"},
		{"unfollow without ID", releaseAuditSubject, releases.Command{Operation: "unfollow", At: at}, "unfollow"},
		{"state outside the set", releaseAuditSubject, releases.Command{Operation: "state", At: at, ExternalID: "Video1", State: "deleted"}, "state"},
	} {
		_, err := port.InvokeReleaseFollowing(context.Background(), test.subject, "user", test.command)
		if releaseErrorClass(err) != "invalid" {
			t.Fatalf("%s: %v", test.name, err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, "release-following", test.operation, "rejected")
	}
	job := &releases.Job{ActorID: strings.Repeat("a", 64), FollowID: "performer-1", SourceActorID: "ActorA", Lease: "lease-1"}
	for _, test := range []struct {
		name   string
		job    *releases.Job
		result releases.Result
	}{
		{"no job", nil, releases.Result{Outcome: "ok"}},
		{"invalid result", job, releases.Result{Outcome: "maybe"}},
		{"failure without a code", job, releases.Result{Outcome: "failed", Failure: &releases.Failure{}}},
	} {
		if err := port.CompleteReleaseCheck(context.Background(), at, test.job, test.result); releaseErrorClass(err) != "invalid" {
			t.Fatalf("%s: %v", test.name, err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, "release-schedule", "complete", "rejected")
	}
	if _, err := os.Stat(filepath.Join(host.extensionRoot(UserDataPluginID), "data", "release-wire.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an invalid request reached the plugin: %v", err)
	}
}

// A source whose manifest limit is below the 30-second fetch budget is
// reported once, before the runner, rather than cut silently.
// It stays serial: it replaces the process-wide default logger and starts from
// an empty process-wide report set, which a repeated run (-count) has filled.
func TestAShortReleaseSourceLimitIsReported(t *testing.T) {
	reportedReleaseSourceLimits.Clear()
	var logs strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	registry, _ := emptyReleaseRegistry(t)
	manifest := releaseSourceManifest()
	manifest.Limits.TimeoutSeconds = 7
	installReleaseFixture(t, registry.Registry, manifest, []Permission{PermissionHTTPFetch})
	removeRuntimeCredential(t, registry.Registry, releaseSourcePlugin)
	for range 2 {
		if _, err := registry.FetchPerformerReleases(context.Background(), "ActorA"); !errors.Is(err, releases.ErrUnavailable) {
			t.Fatalf("want unavailable, got %v", err)
		}
	}
	output := logs.String()
	if strings.Count(output, "release source manifest timeout shortens the fetch budget") != 1 ||
		!strings.Contains(output, "budget=30s") || !strings.Contains(output, "limit=7s") {
		t.Fatalf("source limit warnings:\n%s", output)
	}
}
