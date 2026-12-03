package application

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func zeroClearGenerations() userdata.ClearGenerations {
	generations := userdata.ClearGenerations{}
	for _, category := range userdata.Categories {
		generations[category] = 0
	}
	return generations
}

// generationPlugin follows the user-data plugin's import rule:
// an import must carry the account's generations, at least resume and
// scene_favorites; one naming a generation that has moved on is refused for
// that category (ok:true, status erased) and nothing is imported.
//
// clearAfterRead simulates a clear of clearCategory landing between Core's
// read and its next import, that many times; clearOnImport clears it just
// before the import of that number (1-based) is checked.
type generationPlugin struct {
	generations    map[string]userdata.ClearGenerations
	clearCategory  string
	clearAfterRead int
	clearOnImport  int
	rejected       bool
	upgrade        bool
	calls          []string
	imports        int
	imported       map[string][]string
	// highWater overrides an account's tombstone high-water mark (otherwise
	// the largest counter); lost marks counters lost behind a tombstone;
	// unreadable makes the evidence unreadable.
	highWater  map[string]int64
	lost       map[string]bool
	unreadable map[string]bool
	// publication is the restore-publication lock HoldUserDataRestores holds;
	// onEvidence and onImport run inside the evidence read and each import.
	publication sync.Mutex
	onEvidence  func(actor string)
	onGet       func(actor string)
	onImport    func(actor string, number int)
	// restored marks accounts a simulated restore replaced; imports made
	// afterwards are counted.
	restored            map[string]bool
	importsAfterRestore map[string]int
}

func (plugin *generationPlugin) HoldUserDataRestores(_ context.Context, fn func() error) error {
	plugin.publication.Lock()
	defer plugin.publication.Unlock()
	return fn()
}

// restoreConcurrently starts a restore of actor's data that publishes under
// the publication lock: older all-zero counters under high-water 100 (lost
// counters too when lose is set), and none of the rows imported before. It
// returns once the restore has either published (the lock was free) or found
// the lock held and is waiting for it, so the caller's next step sees one of
// the two without depending on the scheduler.
func (plugin *generationPlugin) restoreConcurrently(actor string, lose bool, done *sync.WaitGroup) {
	attempted := make(chan struct{})
	publish := func() {
		plugin.generations[actor] = zeroClearGenerations()
		plugin.highWater[actor] = 100
		plugin.lost[actor] = lose
		plugin.imported[actor] = nil
		plugin.restored[actor] = true
	}
	if plugin.publication.TryLock() {
		publish()
		plugin.publication.Unlock()
		return
	}
	done.Add(1)
	go func() {
		defer done.Done()
		close(attempted)
		plugin.publication.Lock()
		defer plugin.publication.Unlock()
		publish()
	}()
	<-attempted
}

// UserDataClearEvidence reports the account's stored generations as the
// plugin keeps them: the counters and a tombstone.
func (plugin *generationPlugin) UserDataClearEvidence(_ context.Context, actor string) (extensions.ClearEvidence, error) {
	if plugin.onEvidence != nil {
		plugin.onEvidence(actor)
	}
	if plugin.unreadable[actor] {
		return extensions.ClearEvidence{}, errors.New("malformed counter file")
	}
	current := plugin.of(actor)
	evidence := extensions.ClearEvidence{Established: true}
	for _, generation := range current {
		evidence.HighWater = max(evidence.HighWater, generation)
	}
	if highWater, set := plugin.highWater[actor]; set {
		evidence.HighWater = highWater
	}
	if !plugin.lost[actor] {
		evidence.Counters = map[string]int64{}
		for category, generation := range current {
			evidence.Counters[category] = generation
		}
	}
	return evidence, nil
}

func newGenerationPlugin() *generationPlugin {
	return &generationPlugin{generations: map[string]userdata.ClearGenerations{}, imported: map[string][]string{},
		clearCategory: userdata.CategoryResume, highWater: map[string]int64{}, lost: map[string]bool{},
		unreadable: map[string]bool{}, restored: map[string]bool{}, importsAfterRestore: map[string]int{}}
}

func (plugin *generationPlugin) Available(context.Context) error { return nil }
func (plugin *generationPlugin) Capabilities(context.Context) userdata.Capabilities {
	return userdata.Capabilities{Available: true}
}

func (plugin *generationPlugin) of(actor string) userdata.ClearGenerations {
	if plugin.generations[actor] == nil {
		plugin.generations[actor] = zeroClearGenerations()
	}
	return plugin.generations[actor]
}

func (plugin *generationPlugin) Invoke(_ context.Context, actor, _ string, request userdata.Request) (userdata.Result, error) {
	plugin.calls = append(plugin.calls, request.Operation)
	if plugin.upgrade {
		return userdata.Result{}, userdata.ErrUpgradeRequired
	}
	current := plugin.of(actor)
	if request.Operation == userdata.OpGetClearGenerations && plugin.onGet != nil {
		plugin.onGet(actor)
	}
	if plugin.lost[actor] {
		// The plugin cannot read an account whose counters were lost.
		return userdata.Result{}, errors.Join(userdata.ErrUnavailable, userdata.ErrRejected)
	}
	switch request.Operation {
	case userdata.OpGetClearGenerations:
		answer := userdata.ClearGenerations{}
		for category, generation := range current {
			answer[category] = generation
		}
		if plugin.clearAfterRead > 0 {
			plugin.clearAfterRead--
			current[plugin.clearCategory]++
		}
		return userdata.Result{ClearGenerations: answer}, nil
	case userdata.OpImport:
		if !userdata.Valid(request) {
			return userdata.Result{}, userdata.ErrInvalid
		}
		if plugin.rejected {
			return userdata.Result{}, errors.Join(userdata.ErrUnavailable, userdata.ErrRejected)
		}
		plugin.imports++
		if plugin.onImport != nil {
			plugin.onImport(actor, plugin.imports)
		}
		if plugin.restored[actor] {
			plugin.importsAfterRestore[actor]++
		}
		if plugin.imports == plugin.clearOnImport {
			current[plugin.clearCategory]++
		}
		for category, generation := range request.ClearGenerations {
			if current[category] != generation {
				return userdata.Result{}, &userdata.ErrCleared{Category: category, ClearGenerations: current}
			}
		}
		for _, row := range request.Resume {
			plugin.imported[actor] = append(plugin.imported[actor], "resume:"+row.SceneID)
		}
		for _, row := range request.Favorites {
			plugin.imported[actor] = append(plugin.imported[actor], "favorite:"+row.SceneID)
		}
		return userdata.Result{}, nil
	}
	return userdata.Result{}, errors.New("unexpected operation " + request.Operation)
}

var handoffAt = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// importHandoff holds alice's resume point and favorite, and bob's favorite.
func importHandoff() storage.UserDataHandoff {
	return storage.UserDataHandoff{
		Resume: []storage.UserDataHandoffResume{{Subject: "alice", LibraryID: "library-a", SceneID: "scene-a",
			PositionMS: 1, DurationMS: 2, UpdatedAt: handoffAt}},
		Favorites: []storage.UserDataHandoffFavorite{
			{Subject: "alice", LibraryID: "library-a", SceneID: "scene-f", CreatedAt: handoffAt},
			{Subject: "bob", LibraryID: "library-a", SceneID: "scene-b", CreatedAt: handoffAt}},
	}
}

var (
	handoffConfiguration = config.Config{OIDCIssuer: "https://issuer.example"}
	handoffAlice         = extensions.ActorSubject(true, "https://issuer.example", "alice")
	handoffBob           = extensions.ActorSubject(true, "https://issuer.example", "bob")
)

func importCalls(plugin *generationPlugin) string { return strings.Join(plugin.calls, ",") }

// The handoff import reads the account's generations for the same actor and
// sends them with its rows.
func TestHandoffImportCarriesTheAccountsGenerations(t *testing.T) {
	plugin := newGenerationPlugin()
	plugin.of(handoffAlice)[userdata.CategoryHistory] = 4
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
		t.Fatal(err)
	}
	if got := importCalls(plugin); got != "get_clear_generations,import,get_clear_generations,import" {
		t.Fatalf("calls %s", got)
	}
	if strings.Join(plugin.imported[handoffAlice], ",") != "resume:scene-a,favorite:scene-f" ||
		strings.Join(plugin.imported[handoffBob], ",") != "favorite:scene-b" {
		t.Fatalf("imported %v", plugin.imported)
	}
}

// Legacy rows predate every clear the plugin has recorded, so a category
// whose generation is not 0 has been cleared since: its rows are dropped,
// never sent, and the account's other rows are still handed off.
func TestHandoffImportDropsTheRowsOfAClearedCategory(t *testing.T) {
	plugin := newGenerationPlugin()
	plugin.of(handoffAlice)[userdata.CategoryResume] = 1
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(plugin.imported[handoffAlice], ",") != "favorite:scene-f" {
		t.Fatalf("a cleared category's legacy rows were sent: %v", plugin.imported)
	}
	plugin = newGenerationPlugin()
	plugin.of(handoffAlice)[userdata.CategoryResume] = 1
	plugin.of(handoffAlice)[userdata.CategorySceneFavorites] = 2
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
		t.Fatal(err)
	}
	if got := importCalls(plugin); got != "get_clear_generations,import" || len(plugin.imported[handoffAlice]) != 0 {
		t.Fatalf("an account with every category cleared sends nothing: %s %v", got, plugin.imported)
	}
}

// A clear landing between the read and the import (a state erase, a clear on
// another device) refuses the import; the rows of the cleared category are
// then dropped and the rest is sent under the new map. Neither that retry nor
// a later handoff attempt sends the cleared rows again.
func TestHandoffImportNeverRestoresACategoryClearedDuringIt(t *testing.T) {
	plugin := newGenerationPlugin()
	plugin.clearAfterRead = 1 // alice's resume is cleared right after the first read
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
		t.Fatal(err)
	}
	if got := importCalls(plugin); got != "get_clear_generations,import,get_clear_generations,import,get_clear_generations,import" {
		t.Fatalf("calls %s", got)
	}
	if strings.Join(plugin.imported[handoffAlice], ",") != "favorite:scene-f" ||
		strings.Join(plugin.imported[handoffBob], ",") != "favorite:scene-b" {
		t.Fatalf("the cleared resume point came back: %v", plugin.imported)
	}
	// The handoff runs again (Core keeps its rows until it completes): the
	// cleared category stays cleared.
	plugin.calls, plugin.imported = nil, map[string][]string{}
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
		t.Fatal(err)
	}
	for _, row := range plugin.imported[handoffAlice] {
		if strings.HasPrefix(row, "resume:") {
			t.Fatalf("a later handoff attempt restored a cleared category: %v", plugin.imported)
		}
	}

	// A clear of a category the import does not carry refuses it too; nothing
	// is dropped, and only the batches not yet acknowledged are sent again.
	plugin = newGenerationPlugin()
	plugin.clearCategory, plugin.clearOnImport = userdata.CategoryHistory, 2
	handoff := storage.UserDataHandoff{}
	for index := range 1500 {
		handoff.Resume = append(handoff.Resume, storage.UserDataHandoffResume{Subject: "alice", LibraryID: "library-a",
			SceneID: "scene-" + string(rune('a'+index%26)), PositionMS: 1, DurationMS: 2, UpdatedAt: handoffAt})
	}
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, handoff); err != nil {
		t.Fatal(err)
	}
	if got := importCalls(plugin); got != "get_clear_generations,import,import,get_clear_generations,import" ||
		len(plugin.imported[handoffAlice]) != 1500 {
		t.Fatalf("calls %s, %d rows imported", got, len(plugin.imported[handoffAlice]))
	}
}

// The clear wins whenever the handoff cannot show a category was never
// cleared, and the handoff still completes: an all-equal non-zero map (an
// erase of everything, a restore advance, a counter recovery), a high-water
// mark above the counters (counters lost and restored lower), lost counters,
// or unreadable files each drop that account's rows and nothing else.
func TestHandoffImportDropsWhatItCannotShowNeverCleared(t *testing.T) {
	for name, prepare := range map[string]func(*generationPlugin){
		"all-equal non-zero": func(plugin *generationPlugin) {
			for _, category := range userdata.Categories {
				plugin.of(handoffAlice)[category] = 1_762_000_000_000
			}
		},
		// The current counters were lost after an erase (high-water
		// 100) and a restore brought back older all-zero counters.
		"zero counters under a higher high-water mark": func(plugin *generationPlugin) {
			plugin.of(handoffAlice)
			plugin.highWater[handoffAlice] = 100
		},
		"lost counters": func(plugin *generationPlugin) {
			plugin.lost[handoffAlice] = true
			plugin.highWater[handoffAlice] = 100
		},
		"unreadable counters": func(plugin *generationPlugin) { plugin.unreadable[handoffAlice] = true },
	} {
		plugin := newGenerationPlugin()
		prepare(plugin)
		if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
			t.Fatalf("%s: the handoff must complete: %v", name, err)
		}
		if len(plugin.imported[handoffAlice]) != 0 || strings.Join(plugin.imported[handoffBob], ",") != "favorite:scene-b" {
			t.Fatalf("%s: %v", name, plugin.imported)
		}
		if importCalls(plugin) != "get_clear_generations,import" {
			t.Fatalf("%s: alice's account is not asked for anything: %s", name, importCalls(plugin))
		}
	}

	// A non-zero category is dropped and the others imported.
	plugin := newGenerationPlugin()
	plugin.of(handoffAlice)[userdata.CategorySceneFavorites] = 1_762_000_000_000
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(plugin.imported[handoffAlice], ",") != "resume:scene-a" {
		t.Fatalf("a cleared category is dropped, the others imported: %v", plugin.imported)
	}
}

// A freshly established account (all zeros, high-water 0) imports
// everything, so the ordinary upgrade on a server with legacy rows loses
// nothing; and once the handoff has completed (Core then has no rows) a
// restart asks the plugin for nothing.
func TestHandoffImportKeepsAFreshAccountsRowsAndIsDoneAfterwards(t *testing.T) {
	plugin := newGenerationPlugin()
	plugin.of(handoffAlice)
	plugin.highWater[handoffAlice] = 0
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(plugin.imported[handoffAlice], ",") != "resume:scene-a,favorite:scene-f" {
		t.Fatalf("a fresh account: %v", plugin.imported)
	}
	plugin.calls = nil
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, storage.UserDataHandoff{}); err != nil ||
		len(plugin.calls) != 0 {
		t.Fatalf("after completion: %v %v", err, plugin.calls)
	}
}

// A refusal that outlasts the attempts fails the handoff for a later retry,
// not permanently; ok:false still fails permanently; and a plugin without
// home-rails.v6 is never sent an import.
func TestHandoffImportFailures(t *testing.T) {
	plugin := newGenerationPlugin()
	plugin.clearCategory, plugin.clearAfterRead = userdata.CategoryHistory, 10
	err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff())
	var cleared *userdata.ErrCleared
	if !errors.As(err, &cleared) || errors.Is(err, errUserDataHandoffPermanent) || len(plugin.calls) != 2*maximumImportAttempts ||
		len(plugin.imported) != 0 {
		t.Fatalf("a lasting refusal: %v after %v", err, plugin.calls)
	}
	plugin = newGenerationPlugin()
	plugin.rejected = true
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); !errors.Is(err, errUserDataHandoffPermanent) {
		t.Fatalf("a rejected import: %v", err)
	}
	plugin = newGenerationPlugin()
	plugin.upgrade = true
	if err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff()); !errors.Is(err, userdata.ErrUpgradeRequired) ||
		importCalls(plugin) != "get_clear_generations" {
		t.Fatalf("an outdated plugin: %v %v", err, plugin.calls)
	}
}

// The evidence, the map and every import of an account are one snapshot: a
// restore of the plugin's data that starts after the evidence was read (here
// publishing older all-zero counters under high-water 100, or lost counters)
// waits until the account is handed off, so the import never runs against
// the restored counters and erased rows never come back. The handoff
// completes.
func TestARestoreCannotPublishInsideAnAccountsHandoff(t *testing.T) {
	for _, lose := range []bool{false, true} {
		plugin := newGenerationPlugin()
		var restore sync.WaitGroup
		started := false
		// The restore starts after the evidence was read, before the map read
		// and the import.
		plugin.onGet = func(actor string) {
			if actor == handoffAlice && !started {
				started = true
				plugin.restoreConcurrently(handoffAlice, lose, &restore)
			}
		}
		err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff())
		restore.Wait()
		if err != nil {
			t.Fatalf("lost=%v: the handoff must complete: %v", lose, err)
		}
		if plugin.importsAfterRestore[handoffAlice] != 0 || len(plugin.imported[handoffAlice]) != 0 {
			t.Fatalf("lost=%v: rows were imported into the restored account: %v %v", lose, plugin.importsAfterRestore, plugin.imported)
		}
		if strings.Join(plugin.imported[handoffBob], ",") != "favorite:scene-b" {
			t.Fatalf("lost=%v: bob %v", lose, plugin.imported)
		}
	}
}

// A restore attempted between two import batches of one account waits for
// the account's last batch.
func TestARestoreWaitsForAMultiBatchImport(t *testing.T) {
	plugin := newGenerationPlugin()
	handoff := storage.UserDataHandoff{}
	for index := range 1500 {
		handoff.Resume = append(handoff.Resume, storage.UserDataHandoffResume{Subject: "alice", LibraryID: "library-a",
			SceneID: "scene-" + string(rune('a'+index%26)), PositionMS: 1, DurationMS: 2, UpdatedAt: handoffAt})
	}
	var restore sync.WaitGroup
	plugin.onImport = func(actor string, number int) {
		if actor == handoffAlice && number == 1 {
			plugin.restoreConcurrently(handoffAlice, false, &restore)
		}
	}
	err := exportUserData(context.Background(), plugin, handoffConfiguration, handoff)
	restore.Wait()
	if err != nil || plugin.imports != 2 || plugin.importsAfterRestore[handoffAlice] != 0 || len(plugin.imported[handoffAlice]) != 0 {
		t.Fatalf("multi-batch: %v, %d imports, %v after the restore", err, plugin.imports, plugin.importsAfterRestore)
	}
}

// Defense in depth: if the account's counters cannot be read when the map is
// (lost, or a tombstone without counters), that is no evidence; the rows are
// dropped and the handoff completes instead of failing for good.
func TestUnreadableCountersAtTheMapReadDropTheRows(t *testing.T) {
	plugin := newGenerationPlugin()
	reads := 0
	plugin.onEvidence = func(actor string) {
		if actor == handoffAlice {
			reads++
		}
	}
	plugin.onGet = func(actor string) {
		if actor == handoffAlice {
			// The counters go missing after the evidence was read.
			plugin.lost[handoffAlice], plugin.highWater[handoffAlice] = true, 100
		}
	}
	err := exportUserData(context.Background(), plugin, handoffConfiguration, importHandoff())
	if err != nil || len(plugin.imported[handoffAlice]) != 0 || reads != 2 ||
		strings.Join(plugin.imported[handoffBob], ",") != "favorite:scene-b" {
		t.Fatalf("lost counters at the map read: %v, %d reads, %v", err, reads, plugin.imported)
	}
}
