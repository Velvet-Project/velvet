package storage_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// Scene claim family characterization. These tests pin which value
// wins for each scene claim family today, so the Claim Resolution module can
// take over the scene-provider, assisted, title and relationship families
// without changing a winner. Each family keeps its own policy.

func TestSceneClaimFamiliesCharacterization(t *testing.T) {
	t.Parallel()
	runSceneClaimFamiliesCharacterization(t, storagetest.Open(t))
}

func runSceneClaimFamiliesCharacterization(t *testing.T, database *storage.Database) {
	t.Run("scene-provider claims", func(t *testing.T) { characterizeSceneProviderClaims(t, database) })
	t.Run("assisted scene claims", func(t *testing.T) { characterizeAssistedSceneClaims(t, database) })
	t.Run("scene titles", func(t *testing.T) { characterizeSceneTitleClaims(t, database) })
	t.Run("expired scene titles", func(t *testing.T) { characterizeExpiredSceneTitleClaims(t, database) })
	t.Run("relationship claims", func(t *testing.T) { characterizeRelationshipClaims(t, database) })
	t.Run("scene overrides", func(t *testing.T) { characterizeSceneOverrides(t, database) })
}

var sceneClaimFields = []string{"title", "description", "details", "release_date", "code", "director", "urls"}

type sceneClaimFixture struct {
	t        *testing.T
	ctx      context.Context
	database *storage.Database
	library  storage.Library
	source   storage.LibrarySource
	sequence *int
}

func newSceneClaimFixture(t *testing.T, database *storage.Database) sceneClaimFixture {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{
		Name: "Scene claims " + strconv.FormatInt(time.Now().UnixNano(), 10)})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		ContentType: "film", Name: "Scene claims source " + library.ID, Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return sceneClaimFixture{t: t, ctx: ctx, database: database, library: library, source: source, sequence: new(int)}
}

func (fixture sceneClaimFixture) next() int {
	*fixture.sequence++
	return *fixture.sequence
}

// digest returns a distinct 64-character hex digest for this fixture.
func (fixture sceneClaimFixture) digest() string {
	return fmt.Sprintf("%016x%048x", time.Now().UnixNano(), fixture.next())
}

func (fixture sceneClaimFixture) scene(title string) storage.Scene {
	fixture.t.Helper()
	return fixture.sceneVersion(title, storage.CreateRenditionParams{Label: "1080p"})
}

func (fixture sceneClaimFixture) sceneVersion(title string, rendition storage.CreateRenditionParams) storage.Scene {
	fixture.t.Helper()
	path := fmt.Sprintf("scene-%d.mp4", fixture.next())
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(fixture.ctx, []storage.ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: path, SHA256: fixture.digest(), Size: 1, ModifiedAt: now,
		ObservedAt: now}}); err != nil {
		fixture.t.Fatal(err)
	}
	locations, err := fixture.database.ListFileLocations(fixture.ctx, fixture.library.ID)
	if err != nil {
		fixture.t.Fatal(err)
	}
	blobID := ""
	for _, location := range locations {
		if location.RelativePath == path {
			blobID = location.BlobID
		}
	}
	rendition.BlobID = blobID
	graph, err := fixture.database.CreateCanonicalSceneGraph(fixture.ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: fixture.library.ID, Title: title,
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{rendition}}}}}})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return graph.Scene
}

func (fixture sceneClaimFixture) provider(key string) storage.MetadataProvider {
	fixture.t.Helper()
	provider, err := fixture.database.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
		LibraryID: fixture.library.ID, Key: key, Name: key, Version: "1", AllowedFields: sceneClaimFields})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return provider
}

type sceneClaim struct {
	field, value string
	authority    int64
	confidence   float64
	observed     time.Time
}

func (fixture sceneClaimFixture) claim(provider storage.MetadataProvider, scene storage.Scene, claims ...sceneClaim) {
	fixture.t.Helper()
	values := make([]storage.ProviderMetadataClaim, 0, len(claims))
	for _, claim := range claims {
		values = append(values, storage.ProviderMetadataClaim{Field: claim.field, ValueJSON: json.RawMessage(claim.value),
			EvidenceJSON: json.RawMessage(`{}`), Confidence: claim.confidence, Authority: claim.authority,
			ObservedAt: claim.observed})
	}
	if err := fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, provider.ID, scene.ID, values); err != nil {
		fixture.t.Fatalf("accumulate %s scene claims: %v", provider.Key, err)
	}
}

// sceneViews reads one scene through every read path that resolves scene
// claims: the browse page, the browse summary used by rails and
// recommendations, and scene detail.
type sceneViews struct{ page, summary, detail storage.Scene }

func (fixture sceneClaimFixture) views(scene storage.Scene) sceneViews {
	fixture.t.Helper()
	page, err := fixture.database.ListScenesPage(fixture.ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
		SceneIDs: []string{scene.ID}, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		fixture.t.Fatalf("browse scene %s: %#v %v", scene.ID, page.Items, err)
	}
	summaries, err := fixture.database.ListSceneSummaries(fixture.ctx, []string{scene.ID}, []string{fixture.library.ID})
	if err != nil || len(summaries) != 1 {
		fixture.t.Fatalf("summarize scene %s: %#v %v", scene.ID, summaries, err)
	}
	graph, err := fixture.database.GetCanonicalSceneGraph(fixture.ctx, scene.ID)
	if err != nil {
		fixture.t.Fatalf("scene detail %s: %v", scene.ID, err)
	}
	return sceneViews{page: page.Items[0], summary: summaries[0], detail: graph.Scene}
}

// resolvedSceneMetadata is the claim-resolved part of a scene.
type resolvedSceneMetadata struct {
	Title, Description, ReleaseDate, StudioCode, Director string
	URLs                                                  []string
	CustomFields                                          map[string]string
	MetadataOverrides                                     []string
}

func resolvedMetadataOf(scene storage.Scene) resolvedSceneMetadata {
	return resolvedSceneMetadata{Title: scene.Title, Description: scene.Description, ReleaseDate: scene.ReleaseDate,
		StudioCode: scene.StudioCode, Director: scene.Director, URLs: scene.URLs, CustomFields: scene.CustomFields,
		MetadataOverrides: scene.MetadataOverrides}
}

// expectResolved asserts every read path resolves the scene identically and
// to want; browse summary and detail must never disagree on a description.
func (fixture sceneClaimFixture) expectResolved(label string, scene storage.Scene, want resolvedSceneMetadata) {
	fixture.t.Helper()
	if want.URLs == nil {
		want.URLs = []string{}
	}
	if want.CustomFields == nil {
		want.CustomFields = map[string]string{}
	}
	if want.MetadataOverrides == nil {
		want.MetadataOverrides = []string{}
	}
	views := fixture.views(scene)
	for name, view := range map[string]storage.Scene{"browse page": views.page, "browse summary": views.summary,
		"scene detail": views.detail} {
		if got := resolvedMetadataOf(view); !reflect.DeepEqual(got, want) {
			fixture.t.Fatalf("%s (%s):\n got  %#v\n want %#v", label, name, got, want)
		}
	}
}

func jsonString(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

var sceneClaimEpoch = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

func at(days int) time.Time { return sceneClaimEpoch.AddDate(0, 0, days) }

func characterizeSceneProviderClaims(t *testing.T, database *storage.Database) {
	fixture := newSceneClaimFixture(t, database)
	alpha, beta := fixture.provider("alpha"), fixture.provider("beta")

	// An empty or invalid high-authority value never hides a lower provider's
	// useful value; a valid high-authority value still wins.
	scene := fixture.scene("Empty high authority")
	fixture.claim(alpha, scene,
		sceneClaim{"description", `""`, 90, 1, at(0)},
		sceneClaim{"release_date", `"not-a-date"`, 90, 1, at(0)},
		sceneClaim{"director", `"   "`, 90, 1, at(0)},
		sceneClaim{"code", `"ALPHA-1"`, 90, 1, at(0)})
	fixture.claim(beta, scene,
		sceneClaim{"description", `"Beta description"`, 10, 0.5, at(1)},
		sceneClaim{"release_date", `"2024-05-06"`, 10, 0.5, at(1)},
		sceneClaim{"director", `"Beta Director"`, 10, 0.5, at(1)},
		sceneClaim{"code", `"BETA-1"`, 10, 0.5, at(1)})
	fixture.expectResolved("empty high-authority provider claim", scene, resolvedSceneMetadata{
		Title: "Empty high authority", Description: "Beta description", ReleaseDate: "2024-05-06",
		Director: "Beta Director", StudioCode: "ALPHA-1"})

	// Only each provider's latest observation of a field competes: an older,
	// higher-authority observation from the same provider is ignored.
	scene = fixture.scene("Latest observation")
	gamma, delta := fixture.provider("gamma"), fixture.provider("delta")
	fixture.claim(gamma, scene, sceneClaim{"description", `"Gamma old"`, 90, 1, at(0)})
	fixture.claim(gamma, scene, sceneClaim{"description", `"Gamma new"`, 5, 1, at(5)})
	fixture.claim(delta, scene, sceneClaim{"description", `"Delta"`, 50, 1, at(1)})
	fixture.expectResolved("latest observation per provider", scene, resolvedSceneMetadata{
		Title: "Latest observation", Description: "Delta"})

	// A provider clearing its description leaves the older text, including an
	// older Stash observation. A later description that has text still replaces it.
	scene = fixture.scene("Withdrawn")
	epsilon := fixture.provider("epsilon")
	fixture.claim(epsilon, scene, sceneClaim{"description", `"Epsilon old"`, 90, 1, at(0)})
	fixture.claim(epsilon, scene, sceneClaim{"description", `""`, 90, 1, at(2)})
	fixture.expectResolved("latest empty description keeps the older text", scene, resolvedSceneMetadata{
		Title: "Withdrawn", Description: "Epsilon old"})
	fixture.claim(epsilon, scene, sceneClaim{"description", `"Epsilon revised"`, 90, 1, at(4)})
	fixture.expectResolved("later description replaces the kept text", scene, resolvedSceneMetadata{
		Title: "Withdrawn", Description: "Epsilon revised"})

	// Providers rank by authority, then confidence, then provider key; the
	// order refreshes completed in is not a priority.
	scene = fixture.scene("Provider ranking")
	kilo, juliet, lima := fixture.provider("kilo"), fixture.provider("juliet"), fixture.provider("lima")
	fixture.claim(kilo, scene, sceneClaim{"director", `"Kilo"`, 40, 0.5, at(3)},
		sceneClaim{"code", `"KILO"`, 40, 0.9, at(3)})
	fixture.claim(juliet, scene, sceneClaim{"director", `"Juliet"`, 40, 0.5, at(0)},
		sceneClaim{"code", `"JULIET"`, 40, 0.5, at(0)})
	fixture.claim(lima, scene, sceneClaim{"director", `"Lima"`, 30, 1, at(9)})
	fixture.expectResolved("provider ranking", scene, resolvedSceneMetadata{Title: "Provider ranking",
		Director: "Juliet", StudioCode: "KILO"})

	// "description" and "details" both supply the description; within one
	// provider and rank, description is read first.
	scene = fixture.scene("Details")
	mike := fixture.provider("mike")
	fixture.claim(mike, scene, sceneClaim{"details", `"Mike details"`, 20, 1, at(0)},
		sceneClaim{"description", `"Mike description"`, 20, 1, at(0)})
	fixture.expectResolved("details and description", scene, resolvedSceneMetadata{Title: "Details",
		Description: "Mike description"})
	scene = fixture.scene("Details only")
	fixture.claim(mike, scene, sceneClaim{"details", `"Mike details"`, 20, 1, at(0)})
	fixture.expectResolved("details only", scene, resolvedSceneMetadata{Title: "Details only",
		Description: "Mike details"})

	// URLs are additive: every provider's latest valid URLs, deduplicated, in
	// provider rank order. Invalid URLs are dropped; object entries count.
	scene = fixture.scene("URL union")
	stashDB := fixture.provider("stashdb")
	thePornDB := fixture.provider("theporndb")
	fixture.claim(stashDB, scene, sceneClaim{"urls", `["https://stash.example/old"]`, 90, 1, at(0)})
	fixture.claim(stashDB, scene, sceneClaim{"urls",
		`["https://stash.example/1",{"url":"https://www.Shared.example/x"},"ftp://stash.example/bad","javascript:alert(1)"," https://stash.example/2 "]`,
		90, 1, at(1)})
	fixture.claim(thePornDB, scene, sceneClaim{"urls",
		`["http://shared.example/x/","https://shared.example/x?from=provider","https://shared.example/x#clip","https://other.example/1",7]`, 90, 1, at(2)})
	fixture.claim(gamma, scene, sceneClaim{"urls", `"https://not-a-list.example"`, 95, 1, at(2)})
	fixture.expectResolved("URL union", scene, resolvedSceneMetadata{Title: "URL union", URLs: []string{
		"https://stash.example/1", "https://www.Shared.example/x", "https://stash.example/2",
		"https://shared.example/x?from=provider", "https://shared.example/x#clip", "https://other.example/1"}})

	// TMDB scene-provider claims expire like every TMDB-sourced claim:
	// once older than six calendar months they cannot win, and
	// another provider's value, or no value, is shown instead.
	clock := at(0).AddDate(5, 0, 0)
	storage.SetClaimResolutionClockForTest(database, func() time.Time { return clock })
	t.Cleanup(func() { storage.SetClaimResolutionClockForTest(database, nil) })
	tmdb := fixture.tmdbProvider("tmdb-scene")
	scene = fixture.scene("Expired TMDB only")
	fixture.claim(tmdb, scene, sceneClaim{"description", `"Old TMDB"`, 10, 1, at(0)})
	fixture.expectResolved("TMDB scene claim older than six months", scene, resolvedSceneMetadata{
		Title: "Expired TMDB only"})

	scene = fixture.scene("Expired TMDB with fallback")
	fixture.claim(tmdb, scene, sceneClaim{"description", `"Old TMDB"`, 100, 1, at(0)},
		sceneClaim{"director", `"Old TMDB director"`, 100, 1, at(0)},
		sceneClaim{"urls", `["https://tmdb.example/old"]`, 100, 1, at(0)})
	fixture.claim(beta, scene, sceneClaim{"description", `"Beta fallback"`, 1, 0.1, at(0)},
		sceneClaim{"urls", `["https://beta.example/kept"]`, 1, 0.1, at(0)})
	fixture.expectResolved("expired TMDB beside another provider", scene, resolvedSceneMetadata{
		Title: "Expired TMDB with fallback", Description: "Beta fallback", URLs: []string{"https://beta.example/kept"}})

	// A fresh TMDB observation wins again on its authority.
	fixture.claim(tmdb, scene, sceneClaim{"description", `"Fresh TMDB"`, 100, 1, clock.AddDate(0, -1, 0)})
	fixture.expectResolved("fresh TMDB scene claim", scene, resolvedSceneMetadata{
		Title: "Expired TMDB with fallback", Description: "Fresh TMDB", URLs: []string{"https://beta.example/kept"}})

	// When TMDB's latest observation expires, an older TMDB value does not
	// come back: only the provider's latest observation competes, and it is
	// expired.
	scene = fixture.scene("Latest TMDB expired")
	fixture.claim(tmdb, scene, sceneClaim{"description", `"TMDB first"`, 100, 1, at(0)})
	fixture.claim(tmdb, scene, sceneClaim{"description", `"TMDB latest"`, 100, 1, at(30)})
	clock = at(30).AddDate(0, 5, 0)
	fixture.expectResolved("latest TMDB still fresh", scene, resolvedSceneMetadata{Title: "Latest TMDB expired",
		Description: "TMDB latest"})
	clock = at(30).AddDate(0, 7, 0)
	fixture.expectResolved("latest TMDB expired", scene, resolvedSceneMetadata{Title: "Latest TMDB expired"})
	storage.SetClaimResolutionClockForTest(database, nil)
}

// tmdbProvider creates a TMDB-adapter provider allowed every scene field.
func (fixture sceneClaimFixture) tmdbProvider(key string) storage.MetadataProvider {
	fixture.t.Helper()
	accepted := time.Now().UTC()
	tmdb, err := fixture.database.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
		LibraryID: fixture.library.ID, Key: key, Name: "TMDB", Version: "v3",
		Adapter: storage.MetadataProviderAdapterTMDB, ContentProfile: storage.MetadataContentProfileGeneral,
		Endpoint: "https://api.themoviedb.org/3", SecretReference: "VELVET_METADATA_TMDB_TOKEN",
		AllowedFields: append([]string{"external_alias"}, sceneClaimFields...), RequestBudget: 20, TermsAcceptedAt: &accepted})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return tmdb
}

// assistedApply creates and applies one assisted preview through a real job,
// as the assisted-curation workflow does.
func (fixture sceneClaimFixture) assistedApply(parserVersion string, proposals ...storage.AssistedProposal) storage.AssistedApplyResult {
	fixture.t.Helper()
	relations := int64(0)
	scenes := map[string]bool{}
	for _, proposal := range proposals {
		scenes[proposal.SceneID] = true
		if proposal.Kind == "relationship" {
			relations++
		}
	}
	preview, err := fixture.database.CreateAssistedPreview(fixture.ctx, storage.CreateAssistedPreviewParams{
		LibraryID: fixture.library.ID, Type: "filename", Parser: "velvet-filename", ParserVersion: parserVersion,
		ScopeJSON: json.RawMessage(`{"dryRun":true}`), EvidenceDigest: fixture.digest(),
		Counts: storage.AssistedPreviewCounts{Scenes: int64(len(scenes)), Proposals: int64(len(proposals)),
			Relations: relations}, Proposals: proposals})
	if err != nil {
		fixture.t.Fatalf("create assisted preview: %v", err)
	}
	job, _, err := fixture.database.CreateJob(fixture.ctx, storage.CreateJobParams{LibraryID: fixture.library.ID,
		Type: storage.JobTypeAssistedApply, IdempotencyKey: "assisted-" + fixture.digest(), MaxAttempts: 2,
		ProgressTotal: 1, ProgressUnit: "preview", RequestJSON: json.RawMessage(`{"previewId":"fixture","actor":"operator"}`)})
	if err != nil {
		fixture.t.Fatalf("create assisted job: %v", err)
	}
	if _, err := fixture.database.ClaimJob(fixture.ctx, job.ID, "scene-claims-test", time.Minute); err != nil {
		fixture.t.Fatalf("claim assisted job: %v", err)
	}
	result, err := fixture.database.ApplyAssistedPreview(fixture.ctx, job.ID, preview.ID, "operator")
	if err != nil {
		fixture.t.Fatalf("apply assisted preview: %v", err)
	}
	return result
}

// assistedField proposes one assisted field value and returns the evidence
// digest that identifies the resulting claim.
func (fixture sceneClaimFixture) assistedField(scene storage.Scene, field, value string, confidence float64) (storage.AssistedProposal, string) {
	digest := fixture.digest()
	return storage.AssistedProposal{SceneID: scene.ID, Kind: "field", Field: field, ValueJSON: json.RawMessage(value),
		Confidence: confidence, Evidence: storage.AssistedProposalEvidence{Origin: "filename", Version: "1",
			InputDigest: digest, Filename: "scene.mp4", MatchedValue: "scene"}}, digest
}

// assistedDescription applies one assisted description claim and places it
// at the given authority and creation time.
func (fixture sceneClaimFixture) assistedDescription(scene storage.Scene, value string, authority int64, confidence float64,
	created time.Time) {
	fixture.t.Helper()
	proposal, digest := fixture.assistedField(scene, "description", value, confidence)
	if result := fixture.assistedApply("1", proposal); result.AppliedClaims != 1 {
		fixture.t.Fatalf("assisted description not applied: %#v", result)
	}
	if err := storage.SetAssistedSceneClaimRankForTest(fixture.database, scene.ID, "description", digest, authority,
		created); err != nil {
		fixture.t.Fatal(err)
	}
}

func characterizeAssistedSceneClaims(t *testing.T, database *storage.Database) {
	fixture := newSceneClaimFixture(t, database)

	// Authority ranks before confidence and creation time: an older,
	// higher-authority assisted claim beats a newer, lower one.
	scene := fixture.scene("Assisted authority")
	fixture.assistedDescription(scene, `"Older higher authority"`, 20, 0.5, at(0))
	fixture.assistedDescription(scene, `"Newer lower authority"`, 10, 0.9, at(30))
	fixture.expectResolved("older higher-authority assisted claim", scene, resolvedSceneMetadata{
		Title: "Assisted authority", Description: "Older higher authority"})

	// Confidence ranks before creation time.
	scene = fixture.scene("Assisted confidence")
	fixture.assistedDescription(scene, `"Older more confident"`, 10, 0.9, at(0))
	fixture.assistedDescription(scene, `"Newer less confident"`, 10, 0.5, at(30))
	fixture.expectResolved("assisted confidence", scene, resolvedSceneMetadata{
		Title: "Assisted confidence", Description: "Older more confident"})

	// Otherwise the newest claim wins.
	scene = fixture.scene("Assisted recency")
	fixture.assistedDescription(scene, `"Older"`, 10, 0.5, at(0))
	fixture.assistedDescription(scene, `"Newer"`, 10, 0.5, at(30))
	fixture.expectResolved("assisted recency", scene, resolvedSceneMetadata{
		Title: "Assisted recency", Description: "Newer"})

	// An assisted description is preferred to any scene-provider description,
	// whatever the provider's authority; the provider still supplies the
	// other fields.
	scene = fixture.scene("Assisted over provider")
	provider := fixture.provider("assisted-rival")
	fixture.claim(provider, scene, sceneClaim{"description", `"Provider description"`, 100, 1, at(40)},
		sceneClaim{"director", `"Provider director"`, 100, 1, at(40)})
	fixture.assistedDescription(scene, `"Assisted description"`, 10, 0.1, at(0))
	fixture.expectResolved("assisted description over provider", scene, resolvedSceneMetadata{
		Title: "Assisted over provider", Description: "Assisted description", Director: "Provider director"})

	// The top assisted claim is taken as is: an empty one hides lower assisted
	// claims, and the provider description then fills the gap.
	scene = fixture.scene("Empty assisted")
	fixture.claim(provider, scene, sceneClaim{"description", `"Provider fallback"`, 10, 1, at(0)})
	fixture.assistedDescription(scene, `""`, 20, 1, at(0))
	fixture.assistedDescription(scene, `"Lower assisted"`, 10, 1, at(10))
	fixture.expectResolved("empty top assisted claim", scene, resolvedSceneMetadata{
		Title: "Empty assisted", Description: "Provider fallback"})
	scene = fixture.scene("Empty assisted alone")
	fixture.assistedDescription(scene, `""`, 20, 1, at(0))
	fixture.assistedDescription(scene, `"Lower assisted"`, 10, 1, at(10))
	fixture.expectResolved("empty top assisted claim without provider", scene, resolvedSceneMetadata{
		Title: "Empty assisted alone"})

	// Assisted claims never expire.
	scene = fixture.scene("Assisted never expires")
	storage.SetClaimResolutionClockForTest(database, func() time.Time { return at(0).AddDate(10, 0, 0) })
	t.Cleanup(func() { storage.SetClaimResolutionClockForTest(database, nil) })
	fixture.assistedDescription(scene, `"Ancient assisted"`, 10, 1, at(-3650))
	fixture.expectResolved("ancient assisted claim", scene, resolvedSceneMetadata{
		Title: "Assisted never expires", Description: "Ancient assisted"})
	storage.SetClaimResolutionClockForTest(database, nil)
}

func (fixture sceneClaimFixture) sceneRow(scene storage.Scene) storage.Scene {
	fixture.t.Helper()
	graph, err := fixture.database.GetCanonicalSceneGraph(fixture.ctx, scene.ID)
	if err != nil {
		fixture.t.Fatal(err)
	}
	return graph.Scene
}

func characterizeSceneTitleClaims(t *testing.T, database *storage.Database) {
	fixture := newSceneClaimFixture(t, database)
	alpha, beta := fixture.provider("title-alpha"), fixture.provider("title-beta")
	scene := fixture.scene("Scanned title")
	if row := fixture.sceneRow(scene); !row.CreatedAt.Equal(row.UpdatedAt) {
		t.Fatalf("a new scene must start untouched: %#v", row)
	}

	// Empty, blank and over-long titles are skipped in favor of the next
	// ranked claim, which is published into the untouched scene.
	fixture.claim(alpha, scene, sceneClaim{"title", `""`, 90, 1, at(0)},
		sceneClaim{"title", jsonString(strings.Repeat("x", 501)), 80, 1, at(0)})
	fixture.claim(beta, scene, sceneClaim{"title", `"  Beta Title  "`, 10, 1, at(0)})
	if row := fixture.sceneRow(scene); row.Title != "Beta Title" || !row.CreatedAt.Equal(row.UpdatedAt) {
		t.Fatalf("title publication must pick the best usable title and leave the scene untouched: %#v", row)
	}

	// Titles rank every stored claim by authority, confidence, then
	// observation time; unlike the scene-provider family, an older
	// observation from the same provider still competes.
	fixture.claim(alpha, scene, sceneClaim{"title", `"Alpha Old"`, 50, 1, at(1)})
	fixture.claim(alpha, scene, sceneClaim{"title", `"Alpha New"`, 40, 1, at(9)})
	if title := fixture.sceneRow(scene).Title; title != "Alpha Old" {
		t.Fatalf("title ranking must keep older higher-authority claims, got %q", title)
	}
	fixture.claim(beta, scene, sceneClaim{"title", `"Beta Confident"`, 50, 1, at(0)},
		sceneClaim{"title", `"Beta Recent"`, 50, 1, at(5)})
	if title := fixture.sceneRow(scene).Title; title != "Beta Recent" {
		t.Fatalf("title ranking must prefer the most recent equal-ranked observation, got %q", title)
	}
	fixture.claim(alpha, scene, sceneClaim{"title", `"Alpha Confident"`, 50, 0.4, at(30)})
	if title := fixture.sceneRow(scene).Title; title != "Beta Recent" {
		t.Fatalf("title ranking must prefer confidence over recency, got %q", title)
	}

	// Title claims never reach the resolved scene metadata.
	fixture.expectResolved("title claims are not scene metadata", scene, resolvedSceneMetadata{Title: "Beta Recent"})

	// Once an operator edits the scene, new claims no longer publish a title.
	if _, err := database.UpdateScene(fixture.ctx, scene.ID, storage.UpdateSceneParams{Title: "Operator Title",
		Actor: "operator"}); err != nil {
		t.Fatal(err)
	}
	fixture.claim(alpha, scene, sceneClaim{"title", `"Alpha Authoritative"`, 100, 1, at(60)})
	if title := fixture.sceneRow(scene).Title; title != "Operator Title" {
		t.Fatalf("a touched scene must keep its title, got %q", title)
	}
	if count, err := storage.ReconcileSceneTitlesAgainForTest(fixture.ctx, database); err != nil {
		t.Fatal(err)
	} else if title := fixture.sceneRow(scene).Title; title != "Operator Title" {
		t.Fatalf("title repair must skip a touched scene, got %q after %d repairs", title, count)
	}
}

// An expired TMDB title claim cannot win title ranking for a new publication.
// A title already published into the scene is scene data: expiry
// never rewrites or withdraws it.
func characterizeExpiredSceneTitleClaims(t *testing.T, database *storage.Database) {
	fixture := newSceneClaimFixture(t, database)
	clock := at(0)
	storage.SetClaimResolutionClockForTest(database, func() time.Time { return clock })
	t.Cleanup(func() { storage.SetClaimResolutionClockForTest(database, nil) })
	tmdb, other := fixture.tmdbProvider("title-tmdb"), fixture.provider("title-other")

	scene := fixture.scene("Scanned")
	fixture.claim(tmdb, scene, sceneClaim{"title", `"TMDB Title"`, 100, 1, at(0)})
	if title := fixture.sceneRow(scene).Title; title != "TMDB Title" {
		t.Fatalf("a fresh TMDB title must publish, got %q", title)
	}

	// After expiry the published title stays, even when publication runs
	// again with no other usable title.
	clock = at(0).AddDate(1, 0, 0)
	fixture.claim(tmdb, scene, sceneClaim{"description", `"Unrelated"`, 100, 1, at(0)})
	if count, err := storage.ReconcileSceneTitlesAgainForTest(fixture.ctx, database); err != nil {
		t.Fatal(err)
	} else if title := fixture.sceneRow(scene).Title; title != "TMDB Title" {
		t.Fatalf("expiry must not rewrite a published title, got %q after %d repairs", title, count)
	}

	// A new lower-ranked title from another provider now wins publication,
	// because the higher-ranked TMDB title is expired.
	fixture.claim(other, scene, sceneClaim{"title", `"Other Title"`, 10, 0.5, clock})
	if title := fixture.sceneRow(scene).Title; title != "Other Title" {
		t.Fatalf("an expired TMDB title must not win a new publication, got %q", title)
	}

	// An untouched scene whose only title claim is expired keeps its scanned
	// title.
	scanned := fixture.scene("Still scanned")
	fixture.claim(tmdb, scanned, sceneClaim{"title", `"Expired TMDB Title"`, 100, 1, at(0)})
	if title := fixture.sceneRow(scanned).Title; title != "Still scanned" {
		t.Fatalf("an expired TMDB title must not publish, got %q", title)
	}
	storage.SetClaimResolutionClockForTest(database, nil)
}

func (fixture sceneClaimFixture) tag(name string) storage.CatalogEntity {
	fixture.t.Helper()
	entity, err := fixture.database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: storage.CatalogEntityTag, Name: name})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return entity
}

func relationshipProposal(fixture sceneClaimFixture, scene storage.Scene, target storage.CatalogEntity, confidence float64,
	present bool) storage.AssistedProposal {
	return storage.AssistedProposal{SceneID: scene.ID, Kind: "relationship", TargetEntityID: target.ID,
		TargetKind: "tag", TargetName: target.Name, RelationshipPresent: present, ValueJSON: json.RawMessage("null"),
		Confidence: confidence, Evidence: storage.AssistedProposalEvidence{Origin: "filename", Version: "1",
			InputDigest: fixture.digest(), Filename: "scene.mp4", MatchedValue: target.Name}}
}

func (fixture sceneClaimFixture) tagIDs(scene storage.Scene) []string {
	fixture.t.Helper()
	entities, err := fixture.database.ListSceneCatalogEntities(fixture.ctx, scene.ID, storage.CatalogEntityTag)
	if err != nil {
		fixture.t.Fatal(err)
	}
	ids := []string{}
	for _, entity := range entities {
		ids = append(ids, entity.ID)
	}
	return ids
}

// Relationship claims are not ranked: applying a preview inserts the claim
// and pins its effect on the scene's relationships at that moment.
func characterizeRelationshipClaims(t *testing.T, database *storage.Database) {
	fixture := newSceneClaimFixture(t, database)
	scene := fixture.scene("Relationship claims")
	low, high, user := fixture.tag("Low confidence"), fixture.tag("High confidence"), fixture.tag("User tag")
	if err := database.SetSceneCatalogEntities(fixture.ctx, scene.ID, storage.CatalogEntityTag, []string{user.ID}); err != nil {
		t.Fatal(err)
	}

	// Each claim creates its relationship, appended in proposal order;
	// confidence plays no part.
	result := fixture.assistedApply("1", relationshipProposal(fixture, scene, low, 0.1, false),
		relationshipProposal(fixture, scene, high, 0.99, false))
	if result.AppliedClaims != 2 || result.AppliedRelationships != 2 {
		t.Fatalf("relationship claims not applied: %#v", result)
	}
	if got := fixture.tagIDs(scene); !reflect.DeepEqual(got, []string{user.ID, low.ID, high.ID}) {
		t.Fatalf("relationship claims must append in proposal order: %#v", got)
	}

	// A later, more confident claim for an existing relationship records the
	// claim but neither duplicates nor reorders the relationship.
	result = fixture.assistedApply("2", relationshipProposal(fixture, scene, low, 1, false))
	if result.AppliedClaims != 1 || result.AppliedRelationships != 0 {
		t.Fatalf("claim for an existing relationship: %#v", result)
	}
	if got := fixture.tagIDs(scene); !reflect.DeepEqual(got, []string{user.ID, low.ID, high.ID}) {
		t.Fatalf("a second claim must not change relationships: %#v", got)
	}

	// The effect is pinned: removing an assisted relationship and re-applying
	// the same evidence neither restores it nor records a new claim.
	removed := relationshipProposal(fixture, scene, fixture.tag("Removed later"), 0.5, false)
	if result := fixture.assistedApply("3", removed); result.AppliedRelationships != 1 {
		t.Fatalf("removable relationship not applied: %#v", result)
	}
	if err := database.SetSceneCatalogEntities(fixture.ctx, scene.ID, storage.CatalogEntityTag,
		[]string{user.ID, low.ID, high.ID}); err != nil {
		t.Fatal(err)
	}
	if result := fixture.assistedApply("3", removed); result.AppliedClaims != 0 || result.AppliedRelationships != 0 {
		t.Fatalf("re-applied evidence must be a no-op: %#v", result)
	}
	if got := fixture.tagIDs(scene); !reflect.DeepEqual(got, []string{user.ID, low.ID, high.ID}) {
		t.Fatalf("re-applied evidence restored a removed relationship: %#v", got)
	}

	// A relationship that was present when the preview was taken but removed
	// before apply stays removed; the claim is still recorded.
	present := relationshipProposal(fixture, scene, user, 0.9, true)
	if err := database.SetSceneCatalogEntities(fixture.ctx, scene.ID, storage.CatalogEntityTag,
		[]string{low.ID, high.ID}); err != nil {
		t.Fatal(err)
	}
	if result := fixture.assistedApply("4", present); result.AppliedClaims != 1 || result.AppliedRelationships != 0 {
		t.Fatalf("claim for a relationship present at preview time: %#v", result)
	}
	if got := fixture.tagIDs(scene); !reflect.DeepEqual(got, []string{low.ID, high.ID}) {
		t.Fatalf("apply restored a relationship removed after preview: %#v", got)
	}

	// Relationship claims never feed scene metadata.
	fixture.expectResolved("relationship claims are not metadata", scene, resolvedSceneMetadata{Title: "Relationship claims"})
}

func characterizeSceneOverrides(t *testing.T, database *storage.Database) {
	fixture := newSceneClaimFixture(t, database)
	provider := fixture.provider("override-rival")
	scene := fixture.scene("Overridden")
	fixture.claim(provider, scene, sceneClaim{"description", `"Provider description"`, 90, 1, at(0)},
		sceneClaim{"director", `"Provider director"`, 90, 1, at(0)},
		sceneClaim{"urls", `["https://provider.example/1"]`, 90, 1, at(0)})
	fixture.assistedDescription(scene, `"Assisted description"`, 10, 1, at(0))

	// An empty override is intentional: it replaces the resolved value,
	// including the assisted description and the provider URL union.
	empty, none := "", []string{}
	if _, err := database.UpdateScene(fixture.ctx, scene.ID, storage.UpdateSceneParams{Title: "Overridden", Actor: "operator",
		SceneMetadataPatch: storage.SceneMetadataPatch{Description: &empty, URLs: &none}}); err != nil {
		t.Fatal(err)
	}
	fixture.expectResolved("empty scene overrides", scene, resolvedSceneMetadata{Title: "Overridden",
		Director: "Provider director", MetadataOverrides: []string{"description", "urls"}})

	// Non-empty overrides replace resolved values the same way.
	code, urls := "OPERATOR-1", []string{"https://www.operator.example/1", "http://operator.example/1/", "https://operator.example/2"}
	custom := map[string]string{"Rating": "5"}
	if _, err := database.UpdateScene(fixture.ctx, scene.ID, storage.UpdateSceneParams{Title: "Overridden", Actor: "operator",
		SceneMetadataPatch: storage.SceneMetadataPatch{StudioCode: &code, URLs: &urls, CustomFields: &custom}}); err != nil {
		t.Fatal(err)
	}
	fixture.expectResolved("scene overrides", scene, resolvedSceneMetadata{Title: "Overridden",
		Director: "Provider director", StudioCode: "OPERATOR-1", URLs: []string{urls[0], urls[2]}, CustomFields: custom,
		MetadataOverrides: []string{"customFields", "description", "studioCode", "urls"}})

	history, err := database.ListSceneMetadataOverrideHistory(fixture.ctx, scene.ID, "urls")
	var storedURLs []string
	if err != nil || len(history) != 2 || json.Unmarshal(history[1].ValueJSON, &storedURLs) != nil ||
		!reflect.DeepEqual(storedURLs, urls) {
		t.Fatalf("URL override history did not preserve all submitted values: %#v, %v", history, err)
	}

	// Resetting an override restores the resolved value.
	if _, err := database.UpdateScene(fixture.ctx, scene.ID, storage.UpdateSceneParams{Title: "Overridden", Actor: "operator",
		SceneMetadataPatch: storage.SceneMetadataPatch{ResetFields: []string{"description", "urls"}}}); err != nil {
		t.Fatal(err)
	}
	fixture.expectResolved("reset scene overrides", scene, resolvedSceneMetadata{Title: "Overridden",
		Description: "Assisted description", Director: "Provider director", StudioCode: "OPERATOR-1",
		URLs: []string{"https://provider.example/1"}, CustomFields: custom,
		MetadataOverrides: []string{"customFields", "studioCode"}})
}
