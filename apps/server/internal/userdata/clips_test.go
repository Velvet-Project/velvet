package userdata

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// home-rails.v8 adds saved clips and their clear-generation category, clips.
// These tests pin what Core sends and accepts.

func clipPut(id string, input *ClipInput) Request {
	generation := int64(0)
	return Request{Operation: OpPutClip, At: time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC),
		ClipID: id, Clip: input, ClearGeneration: &generation}
}

func validClipInput() *ClipInput {
	return &ClipInput{SceneID: "scene-1", StartMS: 754_000, EndMS: 790_500, Name: "Beach 12:34–13:10"}
}

func storedClip(id string) map[string]any {
	return map[string]any{"id": id, "sceneId": "scene-1", "startMs": 754000, "endMs": 790500, "name": "Beach",
		"createdAt": "2026-11-19T12:00:00Z", "updatedAt": "2026-11-19T12:00:00Z"}
}

func TestClipOperationsNeedHomeRailsV8(t *testing.T) {
	requests := []Request{
		{Operation: OpListClips},
		clipPut("clip-1", validClipInput()),
		{Operation: OpDeleteClip, ClipID: "clip-1", ClearGeneration: new(int64)},
		{Operation: OpClearCategories, Categories: []string{CategoryClips}},
		{Operation: OpClearCategories, Categories: []string{CategoryHistory, CategoryClips}},
	}
	for _, declaration := range []string{"v1-v6", "v1-v7", "v7"} {
		for _, request := range requests {
			catalog, host, _ := newMemoryCatalog(declarations[declaration])
			if _, err := catalog.Invoke(context.Background(), subject, "user", request); !errors.Is(err, ErrUpgradeRequired) {
				t.Fatalf("%s to a %s provider: %v, want upgrade required", request.Operation, declaration, err)
			}
			if len(host.sent()) != 0 {
				t.Fatalf("%s reached a %s provider that cannot serve it", request.Operation, declaration)
			}
		}
	}
	// A v8 provider takes every user operation under v8, saved searches too.
	for _, operation := range []string{OpListPlaylists, OpListSavedSearches, OpListClips} {
		catalog, host, _ := newMemoryCatalog(declarations["v1-v8"])
		host.reply = func(_ context.Context, call Call) (Reply, error) {
			return v7Answer(call, map[string]any{"items": []any{}}), nil
		}
		if _, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: operation}); err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
		if got := sentContract(t, host.sent()[0])["contract"]; got != ContractV8 {
			t.Fatalf("%s went out under %v, want %s", operation, got, ContractV8)
		}
	}
}

func TestClipWritesCarryTheirFieldsAndGeneration(t *testing.T) {
	catalog, host, _ := newMemoryCatalog(declarations["v1-v8"])
	host.reply = func(_ context.Context, call Call) (Reply, error) {
		return v7Answer(call, map[string]any{"item": storedClip("clip-1")}), nil
	}
	result, err := catalog.Invoke(context.Background(), subject, "user", clipPut("clip-1", validClipInput()))
	if err != nil {
		t.Fatal(err)
	}
	if result.Clip == nil || result.Clip.ID != "clip-1" || result.Clip.SceneID != "scene-1" || result.Clip.StartMS != 754_000 ||
		result.Clip.EndMS != 790_500 || len(result.ClearGenerations) != len(CategoriesFor(ContractV8)) {
		t.Fatalf("put result: %#v", result)
	}
	sent := sentContract(t, host.sent()[0])
	clip, _ := sent["clip"].(map[string]any)
	if sent["operation"] != OpPutClip || sent["clipId"] != "clip-1" || sent["clearGeneration"] != 0.0 ||
		clip["sceneId"] != "scene-1" || clip["startMs"] != 754000.0 || clip["endMs"] != 790500.0 ||
		clip["name"] != "Beach 12:34–13:10" {
		t.Fatalf("put payload: %#v", sent)
	}
	if CheckedCategory(clipPut("x", validClipInput())) != CategoryClips ||
		CheckedCategory(Request{Operation: OpDeleteClip}) != CategoryClips ||
		CheckedCategory(Request{Operation: OpListClips}) != "" {
		t.Fatal("clip writes check the clips generation; the list does not")
	}
	write := clipPut("clip-1", validClipInput())
	write.ClearGeneration = nil
	if Valid(write) {
		t.Fatal("a clip write without its generation is invalid")
	}
}

func TestClipInputIsBounded(t *testing.T) {
	cases := map[string]func(*ClipInput){
		"no scene":           func(input *ClipInput) { input.SceneID = "" },
		"bad scene":          func(input *ClipInput) { input.SceneID = "scene/1" },
		"blank name":         func(input *ClipInput) { input.Name = "  " },
		"long name":          func(input *ClipInput) { input.Name = strings.Repeat("x", MaximumNameLength+1) },
		"negative start":     func(input *ClipInput) { input.StartMS = -1 },
		"end before start":   func(input *ClipInput) { input.EndMS = input.StartMS - 1 },
		"empty range":        func(input *ClipInput) { input.EndMS = input.StartMS },
		"end past the bound": func(input *ClipInput) { input.EndMS = MaximumClipPositionMS + 1 },
	}
	if !Valid(clipPut("clip-1", validClipInput())) ||
		!Valid(clipPut("clip-1", &ClipInput{SceneID: "s", StartMS: 0, EndMS: 1, Name: "n"})) ||
		!Valid(clipPut("clip-1", &ClipInput{SceneID: "s", StartMS: 0, EndMS: MaximumClipPositionMS, Name: "n"})) {
		t.Fatal("valid clips, the bounds included, are valid")
	}
	for name, mutate := range cases {
		input := validClipInput()
		mutate(input)
		if Valid(clipPut("clip-1", input)) {
			t.Errorf("%s: accepted", name)
		}
	}
	if Valid(clipPut("bad id!", validClipInput())) || Valid(clipPut("clip-1", nil)) ||
		Valid(Request{Operation: OpDeleteClip, ClipID: "", ClearGeneration: new(int64)}) {
		t.Fatal("ids and a missing body are checked")
	}
}

func TestClipAnswersAreChecked(t *testing.T) {
	with := func(key string, value any) map[string]any {
		clip := storedClip("a")
		if value == nil {
			delete(clip, key)
		} else {
			clip[key] = value
		}
		return clip
	}
	cases := map[string]struct {
		items any
		ok    bool
	}{
		"valid":          {[]any{storedClip("a"), storedClip("b")}, true},
		"empty":          {[]any{}, true},
		"missing":        {nil, false},
		"bad scene":      {[]any{with("sceneId", "x/y")}, false},
		"empty range":    {[]any{with("endMs", 754000)}, false},
		"no name":        {[]any{with("name", nil)}, false},
		"no createdAt":   {[]any{with("createdAt", nil)}, false},
		"string startMs": {[]any{with("startMs", "1")}, false},
	}
	for name, example := range cases {
		catalog, host, _ := newMemoryCatalog(declarations["v1-v8"])
		host.reply = func(_ context.Context, call Call) (Reply, error) {
			return v7Answer(call, map[string]any{"items": example.items}), nil
		}
		result, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: OpListClips})
		if (err == nil) != example.ok {
			t.Errorf("%s: %v", name, err)
		}
		if example.ok && len(result.Clips) != len(example.items.([]any)) {
			t.Errorf("%s: %#v", name, result.Clips)
		}
	}
	tooMany := make([]any, MaximumClips+1)
	for index := range tooMany {
		tooMany[index] = storedClip("a")
	}
	catalog, host, _ := newMemoryCatalog(declarations["v1-v8"])
	host.reply = func(_ context.Context, call Call) (Reply, error) {
		return v7Answer(call, map[string]any{"items": tooMany}), nil
	}
	if _, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: OpListClips}); err == nil {
		t.Fatal("more clips than an account holds were accepted")
	}
	// A put answer must be the stored record of the id that was put.
	host.reply = func(_ context.Context, call Call) (Reply, error) {
		return v7Answer(call, map[string]any{"item": storedClip("other")}), nil
	}
	if _, err := catalog.Invoke(context.Background(), subject, "user", clipPut("clip-1", validClipInput())); err == nil {
		t.Fatal("a put answering another record was accepted")
	}
}

// A v8 answer carries all 12 categories, a v7 answer its 11 and a v6 answer
// its 10. Anything else is outside the contract.
func TestClearGenerationsFollowTheV8AnswersContract(t *testing.T) {
	for _, example := range []struct {
		declaration string
		answer      ClearGenerations
		ok          bool
	}{
		{"v1-v8", zeroGenerationsFor(ContractV8), true},
		{"v1-v8", zeroGenerationsFor(ContractV7), false},
		{"v1-v8", zeroGenerationsFor(ContractV6), false},
		{"v1-v7", zeroGenerationsFor(ContractV8), false},
	} {
		catalog, host, _ := newMemoryCatalog(declarations[example.declaration])
		host.reply = func(_ context.Context, call Call) (Reply, error) {
			encoded, _ := json.Marshal(map[string]any{"contract": sentContract(t, call)["contract"],
				"clearGenerations": example.answer})
			return Reply{OK: true, Payload: encoded}, nil
		}
		result, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: OpGetClearGenerations})
		if (err == nil) != example.ok {
			t.Fatalf("%s with %d categories: %v", example.declaration, len(example.answer), err)
		}
		if example.ok && len(result.ClearGenerations) != len(example.answer) {
			t.Fatalf("%s: %#v", example.declaration, result.ClearGenerations)
		}
	}
	v8 := zeroGenerationsFor(ContractV8)
	v8[CategoryClips] = 4
	if !v8.Valid() || !strings.HasSuffix(v8.Header(), ", saved_searches=0, clips=4") ||
		strings.Contains(zeroGenerationsFor(ContractV7).Header(), CategoryClips) {
		t.Fatalf("a v8 map is valid and its header names clips last: %s", v8.Header())
	}
}

func TestClipsCapabilityNeedsHomeRailsV8(t *testing.T) {
	for declaration, want := range map[string]bool{"v1-v6": false, "v1-v7": false, "v8": true, "v1-v8": true} {
		catalog, _, _ := newMemoryCatalog(declarations[declaration])
		capabilities := catalog.Capabilities(context.Background())
		if capabilities.Clips != want {
			t.Errorf("%s: clips %v, want %v", declaration, capabilities.Clips, want)
		}
		if declaration == "v1-v8" && !capabilities.SavedSearches {
			t.Error("a v8 provider still serves saved searches")
		}
	}
}

// A put past the account's limit comes back as a capacity refusal (ok:true,
// status limit_reached), never as unavailability: ErrLimitReached names the
// category and the limit and carries the account's map. Anything else shaped
// like it is outside the contract.
func TestALimitRefusalIsItsOwnError(t *testing.T) {
	refusal := func(category string, limit any) map[string]any {
		return map[string]any{"status": "limit_reached", "category": category, "limit": limit}
	}
	cases := []struct {
		name    string
		request Request
		answer  map[string]any
		want    *ErrLimitReached
	}{
		{"a clip", clipPut("clip-1", validClipInput()), refusal(CategoryClips, 500),
			&ErrLimitReached{Category: CategoryClips, Limit: 500}},
		{"a saved search", savedSearchPut("search-1", validSavedSearchInput()), refusal(CategorySavedSearches, 100),
			&ErrLimitReached{Category: CategorySavedSearches, Limit: 100}},
		{"another category", clipPut("clip-1", validClipInput()), refusal(CategorySavedSearches, 500), nil},
		{"no limit", clipPut("clip-1", validClipInput()), refusal(CategoryClips, nil), nil},
		{"a limit above the bound", clipPut("clip-1", validClipInput()), refusal(CategoryClips, MaximumClips+1), nil},
		{"a fractional limit", clipPut("clip-1", validClipInput()), refusal(CategoryClips, 1.5), nil},
		{"a write with no limit", Request{Operation: OpDeleteClip, ClipID: "clip-1", ClearGeneration: new(int64)},
			refusal(CategoryClips, 500), nil},
	}
	for _, example := range cases {
		catalog, host, _ := newMemoryCatalog(declarations["v1-v8"])
		host.reply = func(_ context.Context, call Call) (Reply, error) {
			return v7Answer(call, example.answer), nil
		}
		_, err := catalog.Invoke(context.Background(), subject, "user", example.request)
		var limit *ErrLimitReached
		if example.want == nil {
			if !errors.Is(err, ErrUnavailable) || errors.As(err, &limit) {
				t.Errorf("%s: %v, want outside the contract", example.name, err)
			}
			continue
		}
		if !errors.As(err, &limit) || limit.Category != example.want.Category || limit.Limit != example.want.Limit ||
			len(limit.ClearGenerations) != len(CategoriesFor(ContractV8)) || errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %#v (%v)", example.name, limit, err)
		}
	}
	// A v7 plugin has no such answer.
	catalog, host, _ := newMemoryCatalog(declarations["v1-v7"])
	host.reply = func(_ context.Context, call Call) (Reply, error) {
		return v7Answer(call, refusal(CategorySavedSearches, 100)), nil
	}
	if _, err := catalog.Invoke(context.Background(), subject, "user", savedSearchPut("search-1", validSavedSearchInput())); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a v7 limit refusal is outside the contract: %v", err)
	}
}
