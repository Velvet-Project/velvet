package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// markFixture extends rankingFixture with studio logos and marks as PNG
// stills.
type markFixture struct {
	*rankingFixture
}

func newMarkFixture(t *testing.T, ctx context.Context) markFixture {
	t.Helper()
	return markFixture{newRankingFixture(t, ctx)}
}

func (fixture markFixture) studio(t *testing.T, ctx context.Context, name string) CatalogEntity {
	t.Helper()
	studio, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: CatalogEntityStudio, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return studio
}

// image stores a new provider image of width x height and answers its blob.
func (fixture markFixture) image(t *testing.T, ctx context.Context, provider string, width, height int64) (string, string) {
	t.Helper()
	fixture.images++
	digest := sha256.Sum256([]byte(fmt.Sprintf("studio mark image %d", fixture.images)))
	relativePath := fmt.Sprintf("studio-%d.png", fixture.images)
	if err := fixture.database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: relativePath, SHA256: hex.EncodeToString(digest[:]), Size: 10,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	var blobID string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT blob_id FROM file_locations
		WHERE source_id=? AND relative_path=?`), fixture.source.ID, relativePath).Scan(&blobID); err != nil {
		t.Fatal(err)
	}
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	image, err := fixture.database.createCatalogImageTx(ctx, tx, CreateCatalogImageParams{LibraryID: fixture.library.ID,
		BlobID: blobID, IdentityNamespace: provider + ":image", IdentityKey: relativePath, Title: relativePath})
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, fixture.database.bind(`UPDATE catalog_images SET width=?,height=? WHERE id=?`),
		width, height, image.ID); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return blobID, image.ID
}

// complete finishes a requested still with tone, as the PNG job would.
func (fixture markFixture) complete(t *testing.T, ctx context.Context, asset GeneratedAsset, tone string) {
	t.Helper()
	work, err := fixture.database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software",
		"software:default:thumbnail-png:ffmpeg"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.CompleteGeneratedAssetWithImageTone(ctx, asset.ID, asset.JobID, work.StorageKey,
		strings.Repeat("c", 64), 10, tone); err != nil {
		t.Fatal(err)
	}
}

// logo binds a ready provider PNG logo of width x height for studio, as the
// metadata provider does, and answers its asset.
func (fixture markFixture) logo(t *testing.T, ctx context.Context, studio CatalogEntity, provider string,
	width, height int64) string {
	t.Helper()
	blobID, imageID := fixture.image(t, ctx, provider, width, height)
	asset, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, blobID, "logo-"+imageID,
		ProviderStudioLogoThumbnail(false))
	if err != nil {
		t.Fatal(err)
	}
	fixture.complete(t, ctx, asset, ImageToneLight)
	position := int64(0)
	if _, err := fixture.database.BindAutomaticArtwork(ctx, ArtworkRecipe{LibraryID: fixture.library.ID,
		TargetKind: ArtworkTargetStudio, TargetID: studio.ID, Role: string(ArtworkRoleLogo),
		Version: ProviderStudioLogoRecipeVersion, PriorityKey: provider + "/" + imageID, SourcePosition: &position},
		asset.ID, "system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	return asset.ID
}

// providerMark binds a ready provider square mark for studio and answers its asset.
func (fixture markFixture) providerMark(t *testing.T, ctx context.Context, studio CatalogEntity, provider, tone string) string {
	t.Helper()
	blobID, imageID := fixture.image(t, ctx, provider, 400, 400)
	asset, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, blobID, "mark-"+imageID,
		ProviderStudioMarkThumbnail(false))
	if err != nil {
		t.Fatal(err)
	}
	fixture.complete(t, ctx, asset, tone)
	if _, err := fixture.database.BindAutomaticArtwork(ctx, ArtworkRecipe{LibraryID: fixture.library.ID,
		TargetKind: ArtworkTargetStudio, TargetID: studio.ID, Role: string(ArtworkRoleMark),
		Version: ProviderStudioMarkRecipeVersion, PriorityKey: provider + "/" + imageID}, asset.ID,
		"system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	return asset.ID
}

func (fixture markFixture) mark(t *testing.T, ctx context.Context, studio CatalogEntity) CatalogArtwork {
	t.Helper()
	artwork, err := fixture.database.GetArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, studio.ID,
		string(ArtworkRoleMark))
	if err != nil {
		t.Fatal(err)
	}
	return artwork
}

func (fixture markFixture) sequence(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	var value int64
	if err := fixture.database.sql.QueryRowContext(ctx, `SELECT value FROM catalog_event_sequence WHERE id=1`).
		Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// recordingMeasure is a StudioMarkCropMeasure that cuts the logos listed in
// emblems and counts what it looked at.
type recordingMeasure struct {
	mu      sync.Mutex
	emblems map[string]bool
	looked  []string
}

var badgeCrop = ImageCrop{X: 0, Y: 0, Width: 0.2, Height: 1}

func (measure *recordingMeasure) measure(_ context.Context, work StudioMarkCropWork) (*ImageCrop, error) {
	measure.mu.Lock()
	defer measure.mu.Unlock()
	measure.looked = append(measure.looked, work.LogoAssetID)
	if measure.emblems[work.LogoAssetID] {
		crop := badgeCrop
		return &crop, nil
	}
	return nil, nil
}

func (measure *recordingMeasure) take() []string {
	measure.mu.Lock()
	defer measure.mu.Unlock()
	looked := measure.looked
	measure.looked = nil
	return looked
}

// TestDeriveStudioMarksCutsEachLogoOnceAndAnnouncesOncePerBatch covers
// A studio whose bound PNG logo has an emblem gets
// a cut mark, a background PNG job from the logo's source with the box in
// its parameters; a plain wordmark gets none; each logo is looked at once,
// so running the pass again changes nothing; each batch announces one
// catalog change, never one per studio; and a new logo without an emblem
// drops the old logo's cut. One database; about a second.
func TestDeriveStudioMarksCutsEachLogoOnceAndAnnouncesOncePerBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	measure := &recordingMeasure{emblems: map[string]bool{}}
	badges := []CatalogEntity{fixture.studio(t, ctx, "Badge one"), fixture.studio(t, ctx, "Badge two"),
		fixture.studio(t, ctx, "Badge three")}
	for _, studio := range badges {
		measure.emblems[fixture.logo(t, ctx, studio, "stashdb", 500, 100)] = true
	}
	wordmark := fixture.studio(t, ctx, "Plain wordmark")
	fixture.logo(t, ctx, wordmark, "stashdb", 600, 100)

	census, err := fixture.database.CountStudioMarks(ctx)
	if err != nil || census.Studios != 4 || census.NotYetChecked != 4 {
		t.Fatalf("census before the pass = %+v, %v; want four studios not yet looked at", census, err)
	}
	// Batches of three: the first changes three studios and announces once.
	for run, want := range []struct {
		checked, cut, announced int
		finished                bool
	}{{3, 3, 1, false}, {1, 0, 0, true}, {0, 0, 0, true}} {
		before := fixture.sequence(t, ctx)
		result, err := fixture.database.DeriveStudioMarks(ctx, 3, measure.measure)
		if err != nil || result.Checked != want.checked || result.Cut != want.cut || result.Finished != want.finished {
			t.Fatalf("pass %d = %+v, %v; want %+v", run+1, result, err, want)
		}
		if announced := fixture.sequence(t, ctx) - before; announced != int64(want.announced) {
			t.Fatalf("pass %d announced %d catalog changes, want %d", run+1, announced, want.announced)
		}
		if looked := measure.take(); len(looked) != want.checked {
			t.Fatalf("pass %d looked at %d logos, want %d: each logo once", run+1, len(looked), want.checked)
		}
	}
	for _, studio := range badges {
		mark := fixture.mark(t, ctx, studio)
		if mark.RecipeVersion != DerivedStudioMarkRecipeVersion || mark.Status != string(GeneratedAssetPending) ||
			len(mark.Candidates) != 1 || mark.Candidates[0].Source != "derived" {
			t.Fatalf("%s mark = %+v; want its pending cut emblem", studio.Name, mark)
		}
	}
	if mark := fixture.mark(t, ctx, wordmark); mark.Status != "missing" || len(mark.Candidates) != 0 {
		t.Fatalf("plain wordmark mark = %+v; want none", mark)
	}
	// The cut is a background PNG job from the logo's source, with its box.
	var parameters, request string
	var interactive bool
	cut := fixture.mark(t, ctx, badges[0])
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT a.parameters_json,
		COALESCE(j.request_json,'') FROM generated_assets a LEFT JOIN operational_jobs j ON j.id=a.job_id WHERE a.id=?`),
		cut.AssetID).Scan(&parameters, &request); err != nil {
		t.Fatal(err)
	}
	interactive = JobRequestInteractive(request)
	if !strings.Contains(parameters, `"crop":{"x":0,"y":0,"width":0.2,"height":1}`) ||
		!strings.Contains(parameters, `"square":true`) || !strings.Contains(parameters, `"format":"png"`) ||
		!strings.Contains(parameters, `"recipeVersion":"`+DerivedStudioMarkRecipeVersion+`"`) || interactive {
		t.Fatalf("cut parameters = %s (interactive %v); want a background square PNG with its crop box", parameters,
			interactive)
	}
	// Once the job completes, the studio reads its mark and its tone.
	var cutAsset GeneratedAsset
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT id,job_id FROM generated_assets
		WHERE id=?`), cut.AssetID).Scan(&cutAsset.ID, &cutAsset.JobID); err != nil {
		t.Fatal(err)
	}
	fixture.complete(t, ctx, cutAsset, ImageToneDark)
	graph, err := fixture.database.GetCatalogEntityGraph(ctx, badges[0].ID)
	entity := graph.Entity
	if err != nil || entity.MarkState != string(GeneratedAssetReady) || entity.MarkAssetID != cut.AssetID ||
		entity.MarkTone != ImageToneDark || entity.ArtworkAssetID == cut.AssetID {
		t.Fatalf("studio entity = %+v, %v; want its logo and, apart, its ready dark mark", entity, err)
	}

	census, err = fixture.database.CountStudioMarks(ctx)
	if err != nil || census.Cut != 3 || census.None != 1 || census.NotYetChecked != 0 {
		t.Fatalf("census after the pass = %+v, %v; want three cut and one without", census, err)
	}

	// A better-ranked new logo (the same provider's larger image) without
	// an emblem replaces the cut: the mark goes, and the pass announces
	// once for it.
	fixture.logo(t, ctx, badges[1], "stashdb", 700, 100)
	if mark := fixture.mark(t, ctx, badges[1]); mark.RecipeVersion != DerivedStudioMarkRecipeVersion {
		t.Fatalf("mark before the new logo is looked at = %+v; want the old cut kept", mark)
	}
	before := fixture.sequence(t, ctx)
	if result, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil || result.Checked != 1 ||
		result.Changed != 1 {
		t.Fatalf("pass after a new logo = %+v, %v; want the new logo looked at", result, err)
	}
	if mark := fixture.mark(t, ctx, badges[1]); mark.Status != "missing" || len(mark.Candidates) != 0 {
		t.Fatalf("mark after a logo without an emblem = %+v; want the old cut dropped", mark)
	}
	if announced := fixture.sequence(t, ctx) - before; announced != 1 {
		t.Fatalf("dropping a cut announced %d catalog changes, want 1", announced)
	}
}

// TestRejectedStudioMarkCropFallsBackAndStaysRejected covers the
// rejection: rejecting a studio's cut leaves it no mark, the rejection
// survives a metadata refresh that binds a new logo, the derivation pass
// and the logo regeneration pass, and undoing it lets the pass cut again.
// One database; about a second.
func TestRejectedStudioMarkCropFallsBackAndStaysRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	measure := &recordingMeasure{emblems: map[string]bool{}}
	studio := fixture.studio(t, ctx, "Badge")
	measure.emblems[fixture.logo(t, ctx, studio, "stashdb", 500, 100)] = true
	if _, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil {
		t.Fatal(err)
	}
	if mark := fixture.mark(t, ctx, studio); mark.RecipeVersion != DerivedStudioMarkRecipeVersion || mark.CropRejected {
		t.Fatalf("mark before the rejection = %+v; want the cut", mark)
	}
	before := fixture.sequence(t, ctx)
	rejected, err := fixture.database.RejectStudioMarkCrop(ctx, fixture.library.ID, studio.ID, "owner-subject")
	if err != nil || rejected.Status != "missing" || !rejected.CropRejected || len(rejected.Candidates) != 0 {
		t.Fatalf("rejected mark = %+v, %v; want no mark and the rejection shown", rejected, err)
	}
	if announced := fixture.sequence(t, ctx) - before; announced != 1 {
		t.Fatalf("the rejection announced %d catalog changes, want 1", announced)
	}
	if again, err := fixture.database.RejectStudioMarkCrop(ctx, fixture.library.ID, studio.ID, "owner-subject"); err != nil ||
		!again.CropRejected {
		t.Fatalf("second rejection = %+v, %v; want it unchanged", again, err)
	}

	// A refresh binds a new logo, with an emblem too: still no cut, from
	// the derivation pass or the regeneration pass.
	refreshed := fixture.logo(t, ctx, studio, "stashdb", 520, 100)
	measure.emblems[refreshed] = true
	if logo, err := fixture.database.GetArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, studio.ID,
		string(ArtworkRoleLogo)); err != nil || logo.AssetID != refreshed {
		t.Fatalf("refreshed logo = %+v, %v; want the new logo bound", logo, err)
	}
	measure.take()
	if result, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil || result.Checked != 0 {
		t.Fatalf("pass after the rejection = %+v, %v; want the rejected studio skipped", result, err)
	}
	if _, err := fixture.database.RegenerateStudioLogos(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if looked := measure.take(); len(looked) != 0 {
		t.Fatalf("a rejected studio's logos were looked at: %v", looked)
	}
	if mark := fixture.mark(t, ctx, studio); mark.Status != "missing" || !mark.CropRejected {
		t.Fatalf("mark after a refresh and both passes = %+v; want still none, still rejected", mark)
	}
	graph, err := fixture.database.GetCatalogEntityGraph(ctx, studio.ID)
	if entity := graph.Entity; err != nil || entity.MarkState != "missing" {
		t.Fatalf("rejected studio entity = %+v, %v; want no mark", graph.Entity, err)
	}

	// Undo: the pass looks at the logo anew and cuts it.
	undone, err := fixture.database.UndoStudioMarkCropRejection(ctx, fixture.library.ID, studio.ID)
	if err != nil || undone.CropRejected {
		t.Fatalf("undone rejection = %+v, %v", undone, err)
	}
	if result, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil || result.Cut != 1 {
		t.Fatalf("pass after the undo = %+v, %v; want the emblem cut again", result, err)
	}
	if mark := fixture.mark(t, ctx, studio); mark.RecipeVersion != DerivedStudioMarkRecipeVersion {
		t.Fatalf("mark after the undo = %+v; want the cut back", mark)
	}
}

// TestStudioMarkRankingAndManualProtection covers how marks rank:
// a provider's square image beats Velvet's cut emblem, a
// transparent provider image beats an opaque one at equal rank (the
// studio rule applies to marks), and a person's chosen mark is never
// replaced by a later provider image or cut until it is reset. One
// database; about a second.
func TestStudioMarkRankingAndManualProtection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	measure := &recordingMeasure{emblems: map[string]bool{}}
	studio := fixture.studio(t, ctx, "Ranked")
	measure.emblems[fixture.logo(t, ctx, studio, "stashdb", 500, 100)] = true
	if _, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil {
		t.Fatal(err)
	}
	cut := fixture.mark(t, ctx, studio).AssetID
	var cutJob string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT job_id FROM generated_assets
		WHERE id=?`), cut).Scan(&cutJob); err != nil {
		t.Fatal(err)
	}
	fixture.complete(t, ctx, GeneratedAsset{ID: cut, JobID: cutJob}, ImageToneLight)
	opaque := fixture.providerMark(t, ctx, studio, "fansdb", "")
	if got := fixture.mark(t, ctx, studio); got.AssetID != opaque || got.RecipeVersion != ProviderStudioMarkRecipeVersion {
		t.Fatalf("mark = %s (%s); want the provider's square image %s over the cut %s", got.AssetID,
			got.RecipeVersion, opaque, cut)
	}
	transparent := fixture.providerMark(t, ctx, studio, "fansdb", ImageToneMixed)
	if got := fixture.mark(t, ctx, studio); got.AssetID != transparent {
		t.Fatalf("mark = %s; want the transparent provider image %s at equal rank", got.AssetID, transparent)
	}

	// A person picks the cut; nothing automatic replaces it.
	if _, err := fixture.database.SelectArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, studio.ID,
		string(ArtworkRoleMark), cut, "owner-subject"); err != nil {
		t.Fatal(err)
	}
	fixture.providerMark(t, ctx, studio, "stashdb", ImageToneLight)
	measure.emblems[fixture.logo(t, ctx, studio, "stashdb", 480, 100)] = true
	if _, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil {
		t.Fatal(err)
	}
	if got := fixture.mark(t, ctx, studio); got.AssetID != cut || got.RecipeVersion != ManualArtworkRecipeVersion {
		t.Fatalf("mark = %+v; want the person's choice kept", got)
	}
	// A reset lets the best automatic mark back, the cut candidate kept.
	if err := fixture.database.ResetArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, studio.ID,
		string(ArtworkRoleMark)); err != nil {
		t.Fatal(err)
	}
	got := fixture.mark(t, ctx, studio)
	if got.RecipeVersion != ProviderStudioMarkRecipeVersion {
		t.Fatalf("mark after a reset = %+v; want the best provider mark", got)
	}
	derived := false
	for _, candidate := range got.Candidates {
		derived = derived || candidate.Source == "derived"
	}
	if !derived {
		t.Fatalf("reset dropped the cut candidate: %+v", got.Candidates)
	}
}

// TestRegenerateStudioLogosMakesStoredSquareImagesMarks covers the
// stored-image backfill: a studio logo candidate whose stored image is
// square (aspect 0.8-1.25, at least 128 px) gets a mark candidate from the
// image Core already has, a background job, while wide and small ones do
// not; one announcement per batch, and a second pass does nothing. One
// database; about a second.
func TestRegenerateStudioLogosMakesStoredSquareImagesMarks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	square := fixture.studio(t, ctx, "Square logo")
	fixture.logo(t, ctx, square, "stashdb", 400, 360)
	wideLogo := fixture.logo(t, ctx, square, "theporndb", 900, 180)
	wide := fixture.studio(t, ctx, "Wide logo")
	fixture.logo(t, ctx, wide, "stashdb", 900, 180)
	small := fixture.studio(t, ctx, "Favicon")
	fixture.logo(t, ctx, small, "stashdb", 64, 64)

	for run, want := range []struct{ marks, announced int }{{1, 1}, {0, 0}} {
		before := fixture.sequence(t, ctx)
		result, err := fixture.database.RegenerateStudioLogos(ctx, 0)
		if err != nil || result.MarksRequested != want.marks {
			t.Fatalf("pass %d = %+v, %v; want %d mark", run+1, result, err, want.marks)
		}
		if announced := fixture.sequence(t, ctx) - before; announced != int64(want.announced) {
			t.Fatalf("pass %d announced %d, want %d", run+1, announced, want.announced)
		}
	}
	mark := fixture.mark(t, ctx, square)
	if mark.RecipeVersion != ProviderStudioMarkRecipeVersion || len(mark.Candidates) != 1 ||
		mark.Candidates[0].Source != "stashdb" || mark.Candidates[0].Width != 400 {
		t.Fatalf("square studio mark = %+v; want the stored StashDB square image", mark)
	}
	for _, studio := range []CatalogEntity{wide, small} {
		if got := fixture.mark(t, ctx, studio); got.Status != "missing" || len(got.Candidates) != 0 {
			t.Fatalf("%s mark = %+v; want none", studio.Name, got)
		}
	}
	// The square image is the studio's mark now and the studio has a wide
	// logo too, so the square image is no longer a logo candidate: the wide
	// logo is the studio's logo, though StashDB ranks above ThePornDB.
	logo, err := fixture.database.GetArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, square.ID,
		string(ArtworkRoleLogo))
	if err != nil || logo.AssetID != wideLogo || len(logo.Candidates) != 1 {
		t.Fatalf("square studio logo = %+v, %v; want only the wide logo %s", logo, err, wideLogo)
	}
	census, err := fixture.database.CountStudioMarks(ctx)
	if err != nil || census.ProviderSquare != 1 {
		t.Fatalf("census = %+v, %v; want one provider square", census, err)
	}
}

// A square image routed to the mark stops being a logo
// candidate once the studio has a wide logo, but a person's choice of that
// square image as the logo is kept. One database, about a second.
func TestRetiringASquareLogoCandidateKeepsAPersonsChoice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	studio := fixture.studio(t, ctx, "Chosen square logo")
	squareLogo := fixture.logo(t, ctx, studio, "stashdb", 400, 360)
	fixture.logo(t, ctx, studio, "theporndb", 900, 180)
	if _, err := fixture.database.SelectArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, studio.ID,
		string(ArtworkRoleLogo), squareLogo, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.RegenerateStudioLogos(ctx, 0); err != nil {
		t.Fatal(err)
	}
	logo, err := fixture.database.GetArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, studio.ID,
		string(ArtworkRoleLogo))
	if err != nil || logo.AssetID != squareLogo {
		t.Fatalf("logo = %+v, %v; want the person's choice %s kept", logo, err, squareLogo)
	}
}

// A cut belongs to the logo it was cut from. When an
// administrator replaces that PNG logo with an upload the pass cannot measure,
// or the studio is left with no logo, the next pass drops the cut, so the
// studio never shows an emblem of a logo it no longer has. One database,
// about a second.
func TestAStudioMarkCutGoesWhenItsLogoDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	measure := &recordingMeasure{emblems: map[string]bool{}}
	derive := func(studio CatalogEntity) CatalogArtwork {
		t.Helper()
		if _, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil {
			t.Fatal(err)
		}
		return fixture.mark(t, ctx, studio)
	}
	uploaded := fixture.studio(t, ctx, "Uploaded logo")
	measure.emblems[fixture.logo(t, ctx, uploaded, "stashdb", 500, 100)] = true
	removed := fixture.studio(t, ctx, "No logo left")
	measure.emblems[fixture.logo(t, ctx, removed, "stashdb", 500, 100)] = true
	for _, studio := range []CatalogEntity{uploaded, removed} {
		if mark := derive(studio); mark.RecipeVersion != DerivedStudioMarkRecipeVersion {
			t.Fatalf("%s mark = %+v; want its cut", studio.Name, mark)
		}
	}
	// An upload: a JPEG logo the pass never measures.
	blobID, imageID := fixture.image(t, ctx, "upload", 600, 200)
	upload, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, blobID, "upload-"+imageID,
		ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "manual-upload-v1"})
	if err != nil {
		t.Fatal(err)
	}
	fixture.complete(t, ctx, upload, "")
	if _, err := fixture.database.SelectArtwork(ctx, fixture.library.ID, ArtworkTargetStudio, uploaded.ID,
		string(ArtworkRoleLogo), upload.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	// No logo left.
	for _, table := range []string{"catalog_artwork_bindings", "catalog_artwork_candidates"} {
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`DELETE FROM `+table+
			` WHERE target_kind=? AND target_id=? AND role=?`), ArtworkTargetStudio, removed.ID, ArtworkRoleLogo); err != nil {
			t.Fatal(err)
		}
	}
	before := fixture.sequence(t, ctx)
	for _, studio := range []CatalogEntity{uploaded, removed} {
		if mark := derive(studio); mark.Status != "missing" || len(mark.Candidates) != 0 {
			t.Fatalf("%s mark after its logo changed = %+v; want no cut", studio.Name, mark)
		}
	}
	if announced := fixture.sequence(t, ctx) - before; announced != 1 {
		t.Fatalf("announced %d catalog changes for the dropped cuts, want 1 for the pass", announced)
	}
}

// A stored square image with no readable copy no longer
// holds the stored-image pass on the same page. The pass's cursor moves past
// it, the next studio gets its mark, and the unreadable one is tried again on
// the next cycle. Batches of one, so starvation shows. One database, about a
// second.
func TestStoredSquareMarksPassAnUnreadableImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	unreadable := fixture.studio(t, ctx, "Unreadable square")
	fixture.logo(t, ctx, unreadable, "stashdb", 400, 400)
	readable := fixture.studio(t, ctx, "Readable square")
	fixture.logo(t, ctx, readable, "stashdb", 400, 400)
	var blobID string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT a.blob_id
		FROM catalog_artwork_candidates c JOIN generated_assets a ON a.id=c.asset_id
		WHERE c.target_id=? AND c.role=?`), unreadable.ID, ArtworkRoleLogo).Scan(&blobID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE file_locations
		SET available=FALSE WHERE blob_id=?`), blobID); err != nil {
		t.Fatal(err)
	}
	requested := 0
	for pass := 0; pass < 2; pass++ {
		count, err := fixture.database.bindStoredSquareStudioMarks(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		requested += count
	}
	if requested != 1 || len(fixture.mark(t, ctx, readable).Candidates) != 1 {
		t.Fatalf("requested %d, readable studio mark %+v; want the readable studio's mark despite the unreadable one",
			requested, fixture.mark(t, ctx, readable))
	}
	if got := fixture.mark(t, ctx, unreadable); len(got.Candidates) != 0 {
		t.Fatalf("unreadable studio mark = %+v; want none yet", got)
	}
	// Once its copy is readable again, a later cycle makes it.
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE file_locations
		SET available=TRUE WHERE blob_id=?`), blobID); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 3; pass++ {
		if _, err := fixture.database.bindStoredSquareStudioMarks(ctx, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := fixture.mark(t, ctx, unreadable); len(got.Candidates) != 1 {
		t.Fatalf("unreadable studio mark after its copy came back = %+v; want its mark", got)
	}
}

// A studio's mark change committed by a pass that
// stopped before announcing, as a crash leaves it, is announced by the next
// pass, though that pass changes nothing itself, and only once. Each path's
// per-studio change is committed directly here, with no pass around it: a
// cut emblem and a stored square image. It catches announcements kept only in
// memory until the end of a pass. One database, about a second.
func TestAStudioMarkChangeAPassDidNotAnnounceIsAnnouncedByTheNext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newMarkFixture(t, ctx)
	badge := fixture.studio(t, ctx, "Badge")
	fixture.logo(t, ctx, badge, "stashdb", 500, 100)
	square := fixture.studio(t, ctx, "Square")
	fixture.logo(t, ctx, square, "stashdb", 400, 400)
	before := fixture.sequence(t, ctx)

	page, err := fixture.database.listStudioMarkCropWork(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	cut := false
	for _, item := range page {
		if item.StudioID != badge.ID {
			continue
		}
		crop := badgeCrop
		if _, changed, err := fixture.database.recordStudioMarkCrop(ctx, item, &crop); err != nil || !changed {
			t.Fatalf("record the badge's cut = %t, %v; want its mark changed", changed, err)
		}
		cut = true
	}
	var item storedSquareStudioImage
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT c.library_id,c.target_id,
		c.priority_key,a.blob_id,c.source_position FROM catalog_artwork_candidates c
		JOIN generated_assets a ON a.id=c.asset_id WHERE c.target_id=? AND c.role=?`), square.ID, ArtworkRoleLogo).
		Scan(&item.libraryID, &item.studioID, &item.priorityKey, &item.blobID, &item.sourcePosition); err != nil {
		t.Fatal(err)
	}
	asset, _, _, err := fixture.database.RequestThumbnail(ctx, item.libraryID, item.blobID,
		"provider-studio-mark/"+item.studioID+"/"+item.blobID, ProviderStudioMarkThumbnail(false))
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := fixture.database.retainStoredSquareStudioMark(ctx, item, asset.ID); err != nil || !changed {
		t.Fatalf("record the square mark = %t, %v; want its mark changed", changed, err)
	}
	if !cut {
		t.Fatal("the badge's logo was not offered to look at")
	}
	if announced := fixture.sequence(t, ctx) - before; announced != 0 {
		t.Fatalf("the per-studio changes announced %d; the pass announces", announced)
	}

	measure := &recordingMeasure{emblems: map[string]bool{}}
	for run, want := range []int64{1, 0} {
		before := fixture.sequence(t, ctx)
		if _, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil {
			t.Fatal(err)
		}
		if announced := fixture.sequence(t, ctx) - before; announced != want {
			t.Fatalf("derivation pass %d announced %d, want %d", run+1, announced, want)
		}
		before = fixture.sequence(t, ctx)
		if _, err := fixture.database.bindStoredSquareStudioMarks(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if announced := fixture.sequence(t, ctx) - before; announced != want {
			t.Fatalf("stored square pass %d announced %d, want %d", run+1, announced, want)
		}
	}
}

// holdRow locks one row in a transaction of its own (query selects it FOR
// UPDATE) until the test ends or release is called, and answers its backend.
func holdRow(t *testing.T, ctx context.Context, database *Database, query string, args ...any) (int, func()) {
	t.Helper()
	holder, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = holder.Rollback() }) }
	t.Cleanup(release)
	var pid int
	if err := holder.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(ctx, database.bind(query), args...); err != nil {
		t.Fatal(err)
	}
	return pid, release
}

// A studio mark pass
// blocked on a row another writer holds, here the studio's row or the
// pending announcement's, returns when stopped, at its unit's deadline, with
// no lock timeout to end the wait; and once the row is free the next pass
// does the work. The test parks until the pass is seen waiting on the held
// row (pg_blocking_pids), then stops it. It catches a studio mark unit that
// ignores the stop with no deadline, which hangs shutdown. One database,
// about four seconds: each stop waits out a one-second deadline.
func TestAStoppedStudioMarkPassBlockedOnALockReturnsAndResumes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	setCatalogDataRepairBounds(t, time.Second, time.Hour)
	stopWhileBlocked := func(t *testing.T, database *Database, pid int, pass func(context.Context) error) {
		t.Helper()
		run, stop := context.WithCancel(ctx)
		defer stop()
		done := make(chan error, 1)
		go func() { done <- pass(run) }()
		if !waitUntilBlockedBy(t, ctx, database, pid) {
			t.Fatal("the pass never waited on the held row")
		}
		stop()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("the stopped pass reported success while its row was held")
			}
		case <-ctx.Done():
			t.Fatal("the stopped pass did not return after its unit's deadline")
		}
	}
	t.Run("emblem derivation", func(t *testing.T) {
		fixture := newMarkFixture(t, ctx)
		badge := fixture.studio(t, ctx, "Badge")
		measure := &recordingMeasure{emblems: map[string]bool{fixture.logo(t, ctx, badge, "stashdb", 500, 100): true}}
		pid, release := holdRow(t, ctx, fixture.database, `SELECT id FROM catalog_entities WHERE id=? FOR UPDATE`,
			badge.ID)
		stopWhileBlocked(t, fixture.database, pid, func(run context.Context) error {
			_, err := fixture.database.DeriveStudioMarks(run, 0, measure.measure)
			return err
		})
		release()
		if result, err := fixture.database.DeriveStudioMarks(ctx, 0, measure.measure); err != nil || result.Cut != 1 {
			t.Fatalf("resumed pass = %+v, %v; want the badge's emblem cut", result, err)
		}
	})
	t.Run("stored square image", func(t *testing.T) {
		fixture := newMarkFixture(t, ctx)
		square := fixture.studio(t, ctx, "Square")
		fixture.logo(t, ctx, square, "stashdb", 400, 400)
		pid, release := holdRow(t, ctx, fixture.database, `SELECT id FROM catalog_entities WHERE id=? FOR UPDATE`,
			square.ID)
		stopWhileBlocked(t, fixture.database, pid, func(run context.Context) error {
			_, err := fixture.database.bindStoredSquareStudioMarks(run, 0)
			return err
		})
		release()
		if requested, err := fixture.database.bindStoredSquareStudioMarks(ctx, 0); err != nil || requested != 1 {
			t.Fatalf("resumed pass requested %d, %v; want the square studio's mark", requested, err)
		}
	})
	t.Run("announcement", func(t *testing.T) {
		fixture := newMarkFixture(t, ctx)
		key := studioMarksAnnouncementPending + studioMarksDerived
		now := formatTime(time.Now().UTC())
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`INSERT INTO server_settings
			(key,value,updated_at) VALUES (?,?,?)`), key, now, now); err != nil {
			t.Fatal(err)
		}
		pid, release := holdRow(t, ctx, fixture.database, `SELECT key FROM server_settings WHERE key=? FOR UPDATE`, key)
		before := fixture.sequence(t, ctx)
		stopWhileBlocked(t, fixture.database, pid, func(run context.Context) error {
			return fixture.database.announceStudioMarks(run, studioMarksDerived)
		})
		release()
		if err := fixture.database.announceStudioMarks(ctx, studioMarksDerived); err != nil {
			t.Fatal(err)
		}
		if announced := fixture.sequence(t, ctx) - before; announced != 1 {
			t.Fatalf("announced %d after the row was free, want the pending one once", announced)
		}
	})
}
