package userdata

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// clearGenerationCases is api/fixtures/clear-generation-cases.json, the client
// rules every SDK and app follows. Core checks what it owns:
// the category order, which category each write carries, what each clear
// bumps, and the header it writes. The parse and adopt rules are client-side;
// a reference implementation here keeps those cases consistent with the rules
// the fixture states.
type clearGenerationCases struct {
	Header     string   `json:"header"`
	Maximum    int64    `json:"maximum"`
	Categories []string `json:"categories"`
	Operations []struct {
		OperationID string  `json:"operationId"`
		Kind        string  `json:"kind"`
		Document    string  `json:"document"`
		Action      string  `json:"action"`
		Operation   string  `json:"operation"`
		Category    *string `json:"category"`
	} `json:"operations"`
	SyncTargets []struct {
		Kind       string `json:"kind"`
		EntityKind string `json:"entityKind"`
		Category   string `json:"category"`
	} `json:"syncTargets"`
	Clears []struct {
		OperationID string   `json:"operationId"`
		Categories  []string `json:"categories"`
		Kind        string   `json:"kind"`
		Action      string   `json:"action"`
		Operation   string   `json:"operation"`
		Bumps       []string `json:"bumps"`
	} `json:"clears"`
	Parse []struct {
		Name        string           `json:"name"`
		Header      string           `json:"header"`
		Valid       bool             `json:"valid"`
		Generations map[string]int64 `json:"generations"`
	} `json:"parse"`
	Serialize []struct {
		Generations ClearGenerations `json:"generations"`
		Header      string           `json:"header"`
	} `json:"serialize"`
	Adopt []struct {
		Name     string           `json:"name"`
		Held     map[string]int64 `json:"held"`
		Source   string           `json:"source"`
		Category string           `json:"category"`
		Learned  map[string]int64 `json:"learned"`
		Result   map[string]int64 `json:"result"`
		Changed  []string         `json:"changed"`
		// LowerRefusals and Confirm: a refusal naming a lower value of its category is reported, and
		// lowered only by a confirmed compare-and-set.
		LowerRefusals map[string]int64 `json:"lowerRefusals"`
		// Epochs after the refusal: each lower refusal raises its category's epoch.
		Epochs  map[string]int64 `json:"epochs"`
		Confirm []struct {
			Name             string           `json:"name"`
			Meanwhile        map[string]int64 `json:"meanwhile"`
			MeanwhileRefused map[string]int64 `json:"meanwhileRefused"`
			ForgetMeanwhile  bool             `json:"forgetMeanwhile"`
			SettledMeanwhile map[string]int64 `json:"settledMeanwhile"`
			Pending          []int64          `json:"pending"`
			Relearn          map[string]int64 `json:"relearn"`
			ExpectedHeld     int64            `json:"expectedHeld"`
			ExpectedEpoch    int64            `json:"expectedEpoch"`
			Epochs           map[string]int64 `json:"epochs"`
			Generation       int64            `json:"generation"`
			Lowers           bool             `json:"lowers"`
			Invalid          bool             `json:"invalid"`
			Result           map[string]int64 `json:"result"`
			Changed          []string         `json:"changed"`
		} `json:"confirm"`
	} `json:"adopt"`
	Effects struct {
		Cases []struct {
			Changed              []string `json:"changed"`
			DropsQueuedEditsOf   []string `json:"dropsQueuedEditsOf"`
			DropsServerCopiesOf  []string `json:"dropsServerCopiesOf"`
			DropsCountedSessions bool     `json:"dropsCountedSessions"`
			KeepsDeviceOnly      bool     `json:"keepsDeviceOnly"`
		} `json:"cases"`
	} `json:"effects"`
	Settle struct {
		Cases []struct {
			Name       string           `json:"name"`
			Held       map[string]int64 `json:"held"`
			Refused    map[string]int64 `json:"refused"`
			Status     map[string]int64 `json:"status"`
			StatusSent string           `json:"statusSent"`
			Result     map[string]int64 `json:"result"`
			Pending    []int64          `json:"pending"`
		} `json:"cases"`
	} `json:"settle"`
	BeforeWriting []struct {
		Held     map[string]int64 `json:"held"`
		Category string           `json:"category"`
		CanWrite bool             `json:"canWrite"`
		Sends    *int64           `json:"sends"`
	} `json:"beforeWriting"`
}

func readClearGenerationCases(t *testing.T) clearGenerationCases {
	t.Helper()
	raw, err := os.ReadFile("../../api/fixtures/clear-generation-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases clearGenerationCases
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	if err := decoder.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

// fixtureRequest is the catalog request an operation of the fixture sends.
func fixtureRequest(operationID, kind, document, action string) (Request, bool) {
	at := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	switch operationID {
	case "putSceneResume":
		return Request{Operation: OpPutResume, At: at}, true
	case "deleteSceneResume":
		return Request{Operation: OpDeleteResume}, true
	case "hideContinueItem":
		return Request{Operation: OpHideContinue}, true
	case "putSceneFavorite":
		return Request{Operation: OpPutFavorite, At: at}, true
	case "deleteSceneFavorite":
		return Request{Operation: OpDeleteFavorite}, true
	case "putEntityFavorite":
		return Request{Operation: OpPutEntityFavorite, Kind: kind}, true
	case "deleteEntityFavorite":
		return Request{Operation: OpDeleteEntityFavorite, Kind: kind}, true
	case "putUserSettings":
		return Request{Operation: OpPutSetting, Document: document}, true
	case "deleteUserSettings":
		return Request{Operation: OpDeleteSetting, Document: document}, true
	case "putPlaylist":
		return Request{Operation: OpPutPlaylist}, true
	case "deletePlaylist":
		return Request{Operation: OpDeletePlaylist}, true
	case "recordViewingHistory":
		return Request{Operation: OpPutHistory}, true
	case "removeViewingHistoryEntry":
		return Request{Operation: OpRemoveHistory}, true
	case "putSavedSearch":
		return Request{Operation: OpPutSavedSearch}, true
	case "deleteSavedSearch":
		return Request{Operation: OpDeleteSavedSearch}, true
	case "listSavedSearches":
		return Request{Operation: OpListSavedSearches}, true
	case "putClip":
		return Request{Operation: OpPutClip}, true
	case "deleteClip":
		return Request{Operation: OpDeleteClip}, true
	case "listClips":
		return Request{Operation: OpListClips}, true
	case "putSceneRating":
		return Request{Operation: OpPutRating, At: at}, true
	case "deleteSceneRating":
		return Request{Operation: OpDeleteRating}, true
	case "getSceneRating":
		return Request{Operation: OpGetRating}, true
	case "listLibraryRatings":
		return Request{Operation: OpListRatings}, true
	case "putRecommendationFeedback":
		return Request{Operation: OpPutRecommendationFeedback, Feedback: &FeedbackCommand{Action: action}}, true
	case "eraseUserData":
		return Request{Operation: OpEraseAll}, true
	case "clearViewingHistory":
		return Request{Operation: OpClearHistory}, true
	case "clearEntityFavorites":
		return Request{Operation: OpClearEntityFavorites}, true
	case "getUserDataStatus":
		return Request{Operation: OpGetClearGenerations}, true
	case "getSceneResume":
		return Request{Operation: OpGetResume}, true
	case "listAccountContinue":
		return Request{Operation: OpListContinue}, true
	case "listAccountFavorites":
		return Request{Operation: OpListFavorites}, true
	case "listEntityFavorites":
		return Request{Operation: OpListEntityFavorites}, true
	case "getUserSettings":
		return Request{Operation: OpGetSetting}, true
	case "listPlaylists":
		return Request{Operation: OpListPlaylists}, true
	case "getPlaylist":
		return Request{Operation: OpGetPlaylist}, true
	case "listViewingHistory":
		return Request{Operation: OpListHistory}, true
	case "getRecommendationFeedback":
		return Request{Operation: OpGetRecommendationFeedback}, true
	case "readAccountSyncResource":
		return Request{Operation: OpSyncGet}, true
	}
	return Request{}, false
}

func TestTheClearGenerationFixtureMatchesCore(t *testing.T) {
	cases := readClearGenerationCases(t)
	if cases.Header != ClearGenerationsHeader || cases.Maximum != MaximumClearGeneration || !slices.Equal(cases.Categories, Categories) {
		t.Fatalf("fixture constants: %q %d %v", cases.Header, cases.Maximum, cases.Categories)
	}
	release := 0
	for _, operation := range cases.Operations {
		want := ""
		if operation.Category != nil {
			want = *operation.Category
		}
		if operation.OperationID == "updateReleaseFollowing" || operation.OperationID == "getReleaseFollowing" {
			// Release following is checked by the release-following.v2
			// catalog path, not by CheckedCategory.
			got := ""
			if releaseChecked(operation.Operation) {
				got = CategoryReleaseFollowing
			}
			if got != want {
				t.Errorf("release following %q: %q, want %q", operation.Operation, got, want)
			}
			release++
			continue
		}
		request, known := fixtureRequest(operation.OperationID, operation.Kind, operation.Document, operation.Action)
		if !known {
			t.Fatalf("unknown fixture operation %s", operation.OperationID)
		}
		if got := CheckedCategory(request); got != want {
			t.Errorf("%s %s%s%s: %q, want %q", operation.OperationID, operation.Kind, operation.Document, operation.Action, got, want)
		}
	}
	if release != 5 {
		t.Fatalf("release following cases: %d", release)
	}
	covered := map[string]bool{}
	for _, target := range cases.SyncTargets {
		if got := SyncCategory(SyncTarget{Kind: target.Kind, EntityKind: target.EntityKind}); got != target.Category {
			t.Errorf("sync %s %s: %q, want %q", target.Kind, target.EntityKind, got, target.Category)
		}
		covered[target.Category] = true
	}
	if len(covered) != 8 {
		t.Fatalf("every synchronized category has a target case: %v", covered)
	}
	// The plan's clears table, exactly: what each clear bumps, in canonical
	// order, and nothing else.
	wantClears := map[string][]string{
		"eraseUserData": Categories,
		"eraseUserData history,entity_favorites.tags": {CategoryEntityFavoritesTags, CategoryHistory},
		"clearViewingHistory":                         {CategoryHistory},
		"clearEntityFavorites performers":             {CategoryEntityFavoritesPerformers},
		"clearEntityFavorites studios":                {CategoryEntityFavoritesStudios},
		"clearEntityFavorites tags":                   {CategoryEntityFavoritesTags},
		"putRecommendationFeedback reset":             {CategoryRecommendationFeedback},
		"updateReleaseFollowing erase":                {CategoryReleaseFollowing},
	}
	gotClears := map[string][]string{}
	for _, clear := range cases.Clears {
		key := strings.TrimSpace(strings.Join([]string{clear.OperationID, strings.Join(clear.Categories, ","), clear.Kind,
			clear.Action, clear.Operation}, " "))
		key = strings.Join(strings.Fields(key), " ")
		if _, repeated := gotClears[key]; repeated {
			t.Errorf("clear %s is listed twice", key)
		}
		gotClears[key] = clear.Bumps
		if clear.Categories != nil && (!ValidClearCategories(clear.Categories) || !slices.Equal(canonicalOrder(clear.Categories), clear.Bumps)) {
			t.Errorf("clear %s bumps %v", key, clear.Bumps)
		}
	}
	if !reflect.DeepEqual(gotClears, wantClears) {
		t.Errorf("clears:\n got %v\nwant %v", gotClears, wantClears)
	}
	if !slices.Equal(canonicalOrder(Categories), Categories) {
		t.Fatal("Categories is the canonical order")
	}
	for _, item := range cases.Serialize {
		if got := item.Generations.Header(); got != item.Header || !item.Generations.Valid() {
			t.Errorf("serialize: %q, want %q", got, item.Header)
		}
	}
}

// canonicalOrder is categories sorted into the canonical order.
func canonicalOrder(categories []string) []string {
	ordered := slices.Clone(categories)
	slices.SortFunc(ordered, func(a, b string) int { return slices.Index(Categories, a) - slices.Index(Categories, b) })
	return ordered
}

// parseClearGenerationsHeader is the reference client parser the fixture
// states: every member key=integer, no parameters.
var (
	headerKey     = regexp.MustCompile(`^[a-z*][a-z0-9_.*-]*$`)
	headerInteger = regexp.MustCompile(`^-?[0-9]{1,15}$`)
)

func parseClearGenerationsHeader(value string) (map[string]int64, bool) {
	value = strings.Trim(value, " \t")
	learned := map[string]int64{}
	if value == "" {
		return learned, true
	}
	for _, member := range strings.Split(value, ",") {
		member = strings.Trim(member, " \t")
		key, number, found := strings.Cut(member, "=")
		if !found || !headerKey.MatchString(key) || !headerInteger.MatchString(number) {
			return nil, false
		}
		generation, err := strconv.ParseInt(number, 10, 64)
		if err != nil || strings.HasPrefix(number, "-") {
			return nil, false
		}
		if KnownCategory(key) {
			learned[key] = generation
		}
	}
	return learned, true
}

// adoptClearGenerations is the reference adoption rule the fixture states: a
// category is raised, or learned when not held, and never lowered; a refusal
// naming a lower value of its own category is reported in lowerRefusals.
func adoptClearGenerations(held, learned map[string]int64, refused string) (map[string]int64, []string, map[string]int64) {
	result := map[string]int64{}
	for category, generation := range held {
		result[category] = generation
	}
	changed := []string{}
	lower := map[string]int64{}
	for _, category := range Categories {
		value, ok := learned[category]
		if !ok {
			continue
		}
		current, holds := held[category]
		switch {
		case !holds:
			result[category] = value
		case value > current:
			result[category] = value
			changed = append(changed, category)
		case category == refused && value < current:
			lower[category] = value
		}
	}
	return result, changed, lower
}

// lowerRefusal is one pending lower refusal of the category under test.
type lowerRefusal struct{ generation, expectedHeld, epoch int64 }

// pendingRefusals keeps the refusals still pending: the journal still holds
// their expectedHeld and the category's epoch is still theirs.
func pendingRefusals(refusals []lowerRefusal, held map[string]int64, category string, epoch int64) []lowerRefusal {
	pending := []lowerRefusal{}
	for _, refusal := range refusals {
		if current, holds := held[category]; holds && current == refusal.expectedHeld && epoch == refusal.epoch {
			pending = append(pending, refusal)
		}
	}
	return pending
}

// confirmLowerGeneration is the reference compare-and-set: it lowers category
// to generation only while the refusal it confirms is still pending, exactly
// (the same generation, expectedHeld and epoch: a fresh status read naming
// expectedHeld or more settles it, a newer refusal replaces it), held still
// names expectedHeld for it and the category's epoch is exactly expectedEpoch.
// As in the native helpers, generation must be a valid value lower than
// expectedHeld; otherwise the confirmation is invalid and changes nothing.
func confirmLowerGeneration(held map[string]int64, pending []lowerRefusal, category string, generation, expectedHeld, epoch, expectedEpoch int64) (map[string]int64, []string, bool, bool) {
	result := map[string]int64{}
	for key, value := range held {
		result[key] = value
	}
	if generation < 0 || generation > MaximumClearGeneration || generation >= expectedHeld {
		return result, []string{}, false, false
	}
	if current, holds := held[category]; !holds || current != expectedHeld || epoch != expectedEpoch ||
		!slices.Contains(pending, lowerRefusal{generation, expectedHeld, expectedEpoch}) {
		return result, []string{}, false, true
	}
	result[category] = generation
	return result, []string{category}, true, true
}

func TestTheClearGenerationFixtureIsConsistentWithItsRules(t *testing.T) {
	cases := readClearGenerationCases(t)
	for _, item := range cases.Parse {
		learned, valid := parseClearGenerationsHeader(item.Header)
		if valid != item.Valid || (valid && !reflect.DeepEqual(learned, item.Generations)) {
			t.Errorf("parse %s: %v %v, want %v %v", item.Name, valid, learned, item.Valid, item.Generations)
		}
	}
	for _, item := range cases.Serialize {
		learned, valid := parseClearGenerationsHeader(item.Header)
		if !valid || !reflect.DeepEqual(learned, map[string]int64(item.Generations)) {
			t.Errorf("serialized header does not parse back: %q", item.Header)
		}
	}
	for _, item := range cases.Adopt {
		refused := ""
		if item.Source == "refusal" {
			refused = item.Category
			// Full for the contract it came under: v6's 10 categories or v7's 11.
			if !ClearGenerations(item.Learned).Valid() {
				t.Errorf("%s: a refusal carries the full map", item.Name)
			}
		} else if item.Source != "answer" || item.Category != "" {
			t.Errorf("%s: source %q", item.Name, item.Source)
		}
		result, changed, lower := adoptClearGenerations(item.Held, item.Learned, refused)
		if !reflect.DeepEqual(result, item.Result) || !slices.Equal(changed, item.Changed) {
			t.Errorf("adopt %s: %v %v, want %v %v", item.Name, result, changed, item.Result, item.Changed)
		}
		want := item.LowerRefusals
		if want == nil {
			want = map[string]int64{}
		}
		if !reflect.DeepEqual(lower, want) {
			t.Errorf("adopt %s: lowerRefusals %v, want %v", item.Name, lower, want)
		}
		if len(item.Confirm) > 0 && len(lower) == 0 {
			t.Errorf("adopt %s: confirms without a lower refusal", item.Name)
		}
		for _, confirm := range item.Confirm {
			held, epoch := result, item.Epochs[item.Category]
			refusals := []lowerRefusal{{lower[item.Category], item.Held[item.Category], epoch}}
			if confirm.Meanwhile != nil {
				held, _, _ = adoptClearGenerations(result, confirm.Meanwhile, "")
			}
			if confirm.MeanwhileRefused != nil {
				if _, _, lower := adoptClearGenerations(held, confirm.MeanwhileRefused, item.Category); len(lower) > 0 {
					epoch++
					refusals = []lowerRefusal{{lower[item.Category], held[item.Category], epoch}}
				}
			}
			if confirm.SettledMeanwhile != nil {
				// A fresh status read (sent at the current epoch) settles a refusal it names at least the expected
				// value of, without moving the epoch.
				status, named := confirm.SettledMeanwhile[item.Category]
				held, _, _ = adoptClearGenerations(held, confirm.SettledMeanwhile, "")
				if named {
					refusals = slices.DeleteFunc(refusals, func(refusal lowerRefusal) bool { return status >= refusal.expectedHeld })
				}
			}
			if confirm.ForgetMeanwhile {
				forgotten := map[string]int64{}
				for key, value := range held {
					if key != item.Category {
						forgotten[key] = value
					}
				}
				epoch++
				held, _, _ = adoptClearGenerations(forgotten, confirm.Relearn, "")
			}
			confirmed, confirmedChanged, lowers, valid := confirmLowerGeneration(held, pendingRefusals(refusals, held, item.Category, epoch),
				item.Category, confirm.Generation, confirm.ExpectedHeld, epoch, confirm.ExpectedEpoch)
			if lowers {
				epoch++
			}
			left := []int64{}
			for _, refusal := range pendingRefusals(refusals, confirmed, item.Category, epoch) {
				left = append(left, refusal.generation)
			}
			if wantPending := confirm.Pending; !slices.Equal(left, append([]int64{}, wantPending...)) {
				t.Errorf("adopt %s, confirm %s: pending %v, want %v", item.Name, confirm.Name, left, wantPending)
			}
			if valid == confirm.Invalid || lowers != confirm.Lowers || !reflect.DeepEqual(confirmed, confirm.Result) || !slices.Equal(confirmedChanged, confirm.Changed) ||
				epoch != confirm.Epochs[item.Category] {
				t.Errorf("adopt %s, confirm %s: valid %v, %v %v %v, epoch %d", item.Name, confirm.Name, valid, lowers, confirmed, confirmedChanged, epoch)
			}
		}
	}
	for _, item := range cases.Adopt {
		if !slices.Equal(canonicalOrder(item.Changed), item.Changed) {
			t.Errorf("adopt %s: changed %v is not in canonical order", item.Name, item.Changed)
		}
	}
	for _, item := range cases.Effects.Cases {
		if !slices.Equal(canonicalOrder(item.Changed), item.Changed) {
			t.Errorf("effects of %v: not in canonical order", item.Changed)
		}
		if !slices.Equal(item.DropsQueuedEditsOf, item.Changed) || !slices.Equal(item.DropsServerCopiesOf, item.Changed) ||
			item.DropsCountedSessions != slices.Contains(item.Changed, CategoryHistory) || !item.KeepsDeviceOnly {
			t.Errorf("effects of %v", item.Changed)
		}
	}
	// settle: the refusal is recorded at epoch 1 against the held value; a status read whose recorded epoch is still
	// the current one teaches (raises) and settles a refusal it names at least the expected value of.
	if len(cases.Settle.Cases) == 0 {
		t.Fatal("the fixture has no settle cases")
	}
	for _, item := range cases.Settle.Cases {
		const category = CategoryHistory
		held, _, lower := adoptClearGenerations(item.Held, item.Refused, category)
		epoch, pending := int64(0), []int64{}
		if value, ok := lower[category]; ok {
			epoch++
			pending = append(pending, value)
		}
		expectedHeld := held[category]
		fence := int64(0)
		if item.StatusSent == "after" {
			fence = epoch
		}
		result := held
		if fence == epoch {
			result, _, _ = adoptClearGenerations(held, item.Status, "")
			if status, ok := item.Status[category]; ok && status >= expectedHeld {
				pending = []int64{}
			}
		}
		if !reflect.DeepEqual(result, item.Result) || !slices.Equal(pending, item.Pending) {
			t.Errorf("settle %s: %v %v, want %v %v", item.Name, result, pending, item.Result, item.Pending)
		}
	}
	for _, item := range cases.BeforeWriting {
		generation, holds := item.Held[item.Category]
		if holds != item.CanWrite || (holds && (item.Sends == nil || *item.Sends != generation)) {
			t.Errorf("before writing %s with %v", item.Category, item.Held)
		}
	}
}
