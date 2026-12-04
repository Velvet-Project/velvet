package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The nominal frame rate backfill lists inspections
// without one, immersive first, and records only that one value, never over a
// recorded rate.
func TestNominalFrameRateBackfillPagesImmersiveFirstAndWritesOnlyTheRate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	flat := flatInspection()
	flat.FrameRate = "30/1"
	flatScene, flatBlob, _ := fixture.addVideo(t, "flat.mp4", 'b', flat)
	vrScene, vrBlob, _ := fixture.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	recorded := vrInspection("side_by_side")
	recorded.NominalFrameRate = "60/1"
	fixture.addVideo(t, "vr_recorded_180_sbs.mp4", 'c', recorded)

	first, cursor, err := fixture.database.ListNominalFrameRateBackfillPage(ctx,
		storage.NominalFrameRateBackfillCursor{}, 1)
	if err != nil || len(first) != 1 || first[0].BlobID != vrBlob || len(first[0].Locations) != 1 {
		t.Fatalf("first page = %+v, %v; want the immersive blob without a rate", first, err)
	}
	second, cursor, err := fixture.database.ListNominalFrameRateBackfillPage(ctx, cursor, 10)
	if err != nil || len(second) != 1 || second[0].BlobID != flatBlob {
		t.Fatalf("second page = %+v, %v; want the flat blob", second, err)
	}
	if rest, cursor, err := fixture.database.ListNominalFrameRateBackfillPage(ctx, cursor, 10); err != nil ||
		len(rest) != 0 || cursor.Phase != 2 {
		t.Fatalf("last page = %+v, %+v, %v; want the walk done", rest, cursor, err)
	}

	if err := fixture.database.SetInspectionNominalFrameRate(ctx, vrBlob, "90/1"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.SetInspectionNominalFrameRate(ctx, flatBlob, ""); err != nil {
		t.Fatal(err)
	}
	// A recorded rate is never replaced.
	if err := fixture.database.SetInspectionNominalFrameRate(ctx, vrBlob, "24/1"); err != nil {
		t.Fatal(err)
	}
	rates := func(sceneID string) (string, string) {
		graph, err := fixture.database.GetCanonicalSceneGraph(ctx, sceneID)
		if err != nil {
			t.Fatal(err)
		}
		rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
		return rendition.FrameRate, rendition.NominalFrameRate
	}
	if average, nominal := rates(vrScene); average != "" || nominal != "90/1" {
		t.Fatalf("VR rates = %q, %q", average, nominal)
	}
	if average, nominal := rates(flatScene); average != "30/1" || nominal != storage.UnknownNominalFrameRate {
		t.Fatalf("flat rates = %q, %q; the average must be kept", average, nominal)
	}
	if page, _, err := fixture.database.ListNominalFrameRateBackfillPage(ctx,
		storage.NominalFrameRateBackfillCursor{}, 10); err != nil || len(page) != 0 {
		t.Fatalf("backfilled inspections are listed again: %+v, %v", page, err)
	}
}

// The backfill's page query reads the partial index
// of inspections still without a nominal rate rather than scanning by status
// and sorting.
func TestNominalFrameRateBackfillPagesUseThePartialIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	fixture.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	raw, err := sql.Open("pgx", fixture.config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	conn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, immersive := range []bool{true, false} {
		query := storage.NominalFrameRatePageSQLForTest(immersive)
		// A table this small is cheaper to scan; ask whether the index serves the query.
		if _, err := conn.ExecContext(ctx, "SET enable_seqscan = off"); err != nil {
			t.Fatal(err)
		}
		numbered := query
		for index := 1; strings.Contains(numbered, "?"); index++ {
			numbered = strings.Replace(numbered, "?", fmt.Sprintf("$%d", index), 1)
		}
		explain := "EXPLAIN " + numbered
		rows, err := conn.QueryContext(ctx, explain, "", 25)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		columns, _ := rows.Columns()
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for index := range values {
				pointers[index] = &values[index]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, fmt.Sprint(values...))
		}
		_ = rows.Close()
		text := strings.Join(plan, "\n")
		if !strings.Contains(text, storage.NominalFrameRateBackfillIndex) {
			t.Fatalf("immersive=%t plan does not use %s:\n%s", immersive, storage.NominalFrameRateBackfillIndex, text)
		}
	}
}

// The index has its own migration, so a database
// that already ran the column migration gets it; and a database without it
// still pages, never fails forever.
func TestNominalFrameRateBackfillPagesWithoutTheIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	_, vrBlob, _ := fixture.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	raw, err := sql.Open("pgx", fixture.config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var version int64
	if err := raw.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 20261113150200 {
		t.Fatalf("schema version %d has no backfill index migration", version)
	}
	if _, err := raw.ExecContext(ctx, `DROP INDEX `+storage.NominalFrameRateBackfillIndex); err != nil {
		t.Fatal(err)
	}
	page, _, err := fixture.database.ListNominalFrameRateBackfillPage(ctx, storage.NominalFrameRateBackfillCursor{}, 10)
	if err != nil || len(page) != 1 || page[0].BlobID != vrBlob {
		t.Fatalf("page without the index = %+v, %v", page, err)
	}

	// A database that ran the column migration before the index was added
	// gets the index from its own migration when it next opens.
	if _, err := raw.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version >= 20261113150200`); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	_ = reopened.Close()
	lookup := `SELECT COUNT(*) FROM pg_indexes WHERE indexname = $1`
	var indexes int
	if err := raw.QueryRowContext(ctx, lookup, storage.NominalFrameRateBackfillIndex).Scan(&indexes); err != nil ||
		indexes != 1 {
		t.Fatalf("the backfill index after reopening = %d, %v", indexes, err)
	}
}

// An inspection deferred because its mount is not
// answering returns to pending without using an attempt, is not claimed
// again before its time, and other files are claimed meanwhile.
func TestADeferredInspectionKeepsItsAttemptsAndWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: fixture.library.ID, SourceID: fixture.source.ID, RelativePath: "dead.mp4",
			SHA256: strings.Repeat("d", 64), Size: 10, ModifiedAt: now, ObservedAt: now},
		{LibraryID: fixture.library.ID, SourceID: fixture.source.ID, RelativePath: "healthy.mp4",
			SHA256: strings.Repeat("e", 64), Size: 10, ModifiedAt: now.Add(time.Second), ObservedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	first, err := fixture.database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		// Deferred again and again: never failed, never out of attempts.
		if err := fixture.database.DeferInspection(ctx, first.BlobID,
			storage.InspectionDeferral{Code: "mount_stalled", Until: time.Now().Add(time.Hour), Counted: true}); err != nil {
			t.Fatal(err)
		}
		other, err := fixture.database.ClaimPendingInspection(ctx)
		if err != nil || other.BlobID == first.BlobID {
			t.Fatalf("claimed %q, %v; want the other file while the deferred one waits", other.BlobID, err)
		}
		if err := fixture.database.FailInspection(ctx, other.BlobID, "probe_failed", "test"); err != nil {
			t.Fatal(err)
		}
		// Make the deferred one claimable again, as its time passing would.
		if err := fixture.database.DeferInspection(ctx, first.BlobID, storage.InspectionDeferral{Code: "mount_stalled"}); err == nil {
			t.Fatal("a pending inspection was deferred")
		}
		raw, err := sql.Open("pgx", fixture.config.DSN)
		if err != nil {
			t.Fatal(err)
		}
		var status string
		var attempts int
		query := `SELECT status, attempt_count FROM media_inspections WHERE blob_id = $1`
		if err := raw.QueryRowContext(ctx, query, first.BlobID).Scan(&status, &attempts); err != nil {
			t.Fatal(err)
		}
		reset := `UPDATE media_inspections SET retry_after = NULL WHERE blob_id = $1`
		otherReset := `UPDATE media_inspections SET status = 'pending', attempt_count = 0 WHERE blob_id = $1`
		if _, err := raw.ExecContext(ctx, reset, first.BlobID); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.ExecContext(ctx, otherReset, other.BlobID); err != nil {
			t.Fatal(err)
		}
		_ = raw.Close()
		if status != "pending" || attempts != 0 {
			t.Fatalf("deferred inspection = %s with %d attempts; want pending with none used", status, attempts)
		}
		claimed, err := fixture.database.ClaimPendingInspection(ctx)
		if err != nil || claimed.BlobID != first.BlobID {
			t.Fatalf("claimed %q, %v; want the deferred file once its time passed", claimed.BlobID, err)
		}
	}
}

// Counted deferrals add up and come back with the
// claim, uncounted ones do not, and a completed inspection resets the count.
func TestDeferralsAreCountedAndResetOnSuccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: fixture.library.ID, SourceID: fixture.source.ID, RelativePath: "count.mp4",
			SHA256: strings.Repeat("f", 64), Size: 10, ModifiedAt: now, ObservedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	work, err := fixture.database.ClaimPendingInspection(ctx)
	if err != nil || work.Deferrals != 0 {
		t.Fatalf("first claim = %+v, %v; want no deferrals", work, err)
	}
	past := time.Now().Add(-time.Second)
	for want := 1; want <= 3; want++ {
		if err := fixture.database.DeferInspection(ctx, work.BlobID, storage.InspectionDeferral{
			Code: "mount_stalled", Until: past, Counted: true}); err != nil {
			t.Fatal(err)
		}
		if work, err = fixture.database.ClaimPendingInspection(ctx); err != nil || work.Deferrals != want {
			t.Fatalf("claim after %d counted deferrals = %+v, %v", want, work, err)
		}
	}
	if err := fixture.database.DeferInspection(ctx, work.BlobID, storage.InspectionDeferral{
		Code: "ffprobe_unavailable", Until: past}); err != nil {
		t.Fatal(err)
	}
	if work, err = fixture.database.ClaimPendingInspection(ctx); err != nil || work.Deferrals != 3 {
		t.Fatalf("claim after an uncounted deferral = %+v, %v; want the count kept at 3", work, err)
	}
	if err := fixture.database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", DurationMS: 1000, VideoCodec: "h264", Width: 64, Height: 64}); err != nil {
		t.Fatal(err)
	}
	query := `SELECT deferral_count FROM media_inspections WHERE blob_id = $1`
	raw, err := sql.Open("pgx", fixture.config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var count sql.NullInt64
	if err := raw.QueryRowContext(ctx, query, work.BlobID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count.Valid && count.Int64 != 0 {
		t.Fatalf("deferral count after success = %d; want it reset", count.Int64)
	}
}

// A restart gives an interrupted inspection's
// attempt back, up to InterruptedInspectionRefunds times in a row; after that
// (a file that brings the server down) attempts are spent as usual.
func TestInterruptedInspectionsGetTheirAttemptBackUpToALimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: fixture.library.ID, SourceID: fixture.source.ID, RelativePath: "crash.mp4",
			SHA256: strings.Repeat("e", 64), Size: 10, ModifiedAt: now, ObservedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	query := `SELECT attempt_count FROM media_inspections WHERE blob_id = $1`
	raw, err := sql.Open("pgx", fixture.config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for restart := 1; restart <= storage.InterruptedInspectionRefunds+2; restart++ {
		work, err := fixture.database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("restart %d: claim = %v", restart, err)
		}
		if err := fixture.database.ResetInterruptedInspections(ctx); err != nil {
			t.Fatal(err)
		}
		var attempts int
		if err := raw.QueryRowContext(ctx, query, work.BlobID).Scan(&attempts); err != nil {
			t.Fatal(err)
		}
		if want := max(0, restart-storage.InterruptedInspectionRefunds); attempts != want {
			t.Fatalf("after %d interrupted runs: %d attempts spent; want %d", restart, attempts, want)
		}
	}
}

// A filesystem source's locator must be absolute,
// so nothing depends on the server's working directory.
func TestAFilesystemSourceNeedsAnAbsoluteLocator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	for _, locator := range []string{"media", "./media", "../media"} {
		if _, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
			LibraryID: fixture.library.ID, Name: "Relative " + locator, Kind: storage.LibrarySourceKindFilesystem,
			Locator: locator, Enabled: true}); !errors.Is(err, storage.ErrInvalidLibrarySource) {
			t.Fatalf("relative locator %q = %v; want it refused", locator, err)
		}
	}
	for locator, enabled := range map[string]bool{"/media/absolute": true, "smb://nas/archive": false} {
		if _, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
			LibraryID: fixture.library.ID, Name: "Kept " + locator, Kind: storage.LibrarySourceKindFilesystem,
			Locator: locator, Enabled: enabled}); err != nil {
			t.Fatalf("locator %q = %v; want it kept", locator, err)
		}
	}
	// An enabled filesystem source needs an absolute local path.
	if _, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: fixture.library.ID, Name: "Enabled share", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "smb://nas/enabled", Enabled: true}); !errors.Is(err, storage.ErrLibrarySourceUnresolved) {
		t.Fatalf("an enabled URL locator = %v; want it refused", err)
	}
}

// rawSQL opens the fixture's database directly; bind numbers ? placeholders.
func rawSQL(t *testing.T, fixture seekVideoFixture) (*sql.DB, func(string) string) {
	t.Helper()
	raw, err := sql.Open("pgx", fixture.config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	bind := func(query string) string {
		for index := 1; strings.Contains(query, "?"); index++ {
			query = strings.Replace(query, "?", fmt.Sprintf("$%d", index), 1)
		}
		return query
	}
	return raw, bind
}

// An inspection a stopped server keeps leaving
// running fails as interrupted once its refunds and attempts are spent, and a
// pending row past the attempt limit is never claimed.
func TestAnInspectionInterruptedPastItsAttemptsFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: fixture.library.ID, SourceID: fixture.source.ID, RelativePath: "crash.mp4",
			SHA256: strings.Repeat("e", 64), Size: 10, ModifiedAt: now, ObservedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	raw, bind := rawSQL(t, fixture)
	var blob string
	for restart := 1; ; restart++ {
		work, err := fixture.database.ClaimPendingInspection(ctx)
		if errors.Is(err, storage.ErrInspectionNotFound) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		blob = work.BlobID
		if restart > 20 {
			t.Fatal("an inspection that keeps being interrupted is still claimed after 20 restarts")
		}
		if err := fixture.database.ResetInterruptedInspections(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var status, code string
	if err := raw.QueryRowContext(ctx, bind(`SELECT status, error_code FROM media_inspections WHERE blob_id = ?`),
		blob).Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	if status != string(storage.InspectionFailed) || code != "interrupted" {
		t.Fatalf("inspection interrupted past its attempts = %s (%s); want failed, interrupted", status, code)
	}
	// A pending row past the attempt limit is not claimed either.
	if _, err := raw.ExecContext(ctx, bind(`UPDATE media_inspections SET status = 'pending',
		attempt_count = ? WHERE blob_id = ?`), storage.AutomaticInspectionAttemptLimit, blob); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ClaimPendingInspection(ctx); !errors.Is(err, storage.ErrInspectionNotFound) {
		t.Fatalf("claim of a row past the attempt limit = %v; want none", err)
	}
}

// A filesystem source saved with a relative
// locator before they were refused can still be updated while its locator
// stays, and is made absolute once, against the base the server used.
func TestRelativeSourceLocatorsAreMadeAbsoluteOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: fixture.library.ID, Name: "Legacy", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/legacy-placeholder", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE library_sources SET locator = ?, locator_hash = ?
		WHERE id = ?`), "legacy/media", "legacy-relative-hash", legacy.ID); err != nil {
		t.Fatal(err)
	}
	// Startup disables it first.
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: fixture.library.ID, Name: "Share", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "smb://nas/share", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	renamed, err := fixture.database.UpdateLibrarySource(ctx, legacy.ID, storage.CreateLibrarySourceParams{
		Name: "Legacy renamed", Kind: storage.LibrarySourceKindFilesystem, Locator: "legacy/media",
		Enabled: false})
	if err != nil || renamed.Locator != "legacy/media" {
		t.Fatalf("update keeping a legacy relative locator = %+v, %v; want it accepted", renamed, err)
	}
	if _, err := fixture.database.UpdateLibrarySource(ctx, legacy.ID, storage.CreateLibrarySourceParams{
		Name: "Legacy renamed", Kind: storage.LibrarySourceKindFilesystem, Locator: "other/relative",
		Enabled: false}); !errors.Is(err, storage.ErrInvalidLibrarySource) {
		t.Fatalf("update to a new relative locator = %v; want it refused", err)
	}
	base := t.TempDir()
	changes, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, base)
	if err != nil || len(changes) != 1 || changes[0].SourceID != legacy.ID || changes[0].Err != nil ||
		changes[0].To != filepath.Join(base, "legacy", "media") {
		t.Fatalf("conversion = %+v, %v; want the one legacy row made absolute", changes, err)
	}
	converted, err := fixture.database.GetLibrarySource(ctx, legacy.ID)
	if err != nil || converted.Locator != filepath.Join(base, "legacy", "media") {
		t.Fatalf("converted source = %+v, %v", converted, err)
	}
	if again, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, base); err != nil || len(again) != 0 {
		t.Fatalf("second conversion = %+v, %v; want nothing left to do", again, err)
	}
	if _, err := fixture.database.UpdateLibrarySource(ctx, legacy.ID, storage.CreateLibrarySourceParams{
		Name: "Legacy again", Kind: storage.LibrarySourceKindFilesystem, Locator: converted.Locator,
		Enabled: true}); err != nil {
		t.Fatalf("update after conversion = %v", err)
	}
}

// Deleting a library reports the locators of the
// sources the deletion itself removed.
func TestDeletingALibraryReportsTheLocatorsItRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	library, err := fixture.database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Going"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/media/going-one", "/media/going-two"}
	for index, locator := range want {
		if _, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
			LibraryID: library.ID, Name: fmt.Sprintf("Going %d", index), Kind: storage.LibrarySourceKindFilesystem,
			Locator: locator, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := fixture.database.DeleteLibrary(ctx, library.ID, storage.DeleteLibraryOptions{Cascade: true})
	if err != nil {
		t.Fatal(err)
	}
	got := append([]string(nil), removed.RemovedLocators...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("removed locators %v; want %v", got, want)
	}
}

// A pending inspection whose attempts are spent is
// failed at startup, and an operator retry requeues it, a pending one too,
// with its attempts reset so it is claimed again.
func TestAnExhaustedPendingInspectionIsFailedAndCanBeRetried(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: fixture.library.ID, SourceID: fixture.source.ID, RelativePath: "spent.mp4",
			SHA256: strings.Repeat("9", 64), Size: 10, ModifiedAt: now, ObservedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	work, err := fixture.database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, bind := rawSQL(t, fixture)
	exhaust := func() {
		if _, err := raw.ExecContext(ctx, bind(`UPDATE media_inspections SET status = 'pending',
			attempt_count = ? WHERE blob_id = ?`), storage.AutomaticInspectionAttemptLimit, work.BlobID); err != nil {
			t.Fatal(err)
		}
	}
	exhaust()
	if err := fixture.database.ResetInterruptedInspections(ctx); err != nil {
		t.Fatal(err)
	}
	var status, code string
	if err := raw.QueryRowContext(ctx, bind(`SELECT status, error_code FROM media_inspections WHERE blob_id = ?`),
		work.BlobID).Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	if status != string(storage.InspectionFailed) || code != "attempts_exhausted" {
		t.Fatalf("exhausted pending inspection after startup = %s (%s); want failed", status, code)
	}
	for _, state := range []string{"failed", "pending"} {
		if state == "pending" {
			exhaust()
		}
		if err := fixture.database.RetryLibraryInspection(ctx, fixture.library.ID, work.BlobID); err != nil {
			t.Fatalf("retry of a %s exhausted inspection = %v", state, err)
		}
		claimed, err := fixture.database.ClaimPendingInspection(ctx)
		if err != nil || claimed.BlobID != work.BlobID {
			t.Fatalf("claim after retrying a %s exhausted inspection = %q, %v", state, claimed.BlobID, err)
		}
	}
}

// A relative locator is put under the base with
// every component kept, so it resolves as the kernel resolves it.
func TestConversionKeepsTheLocatorAsWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"a", "b/child", "b/lib", "a/lib"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "b", "child"), filepath.Join(base, "a", "jump")); err != nil {
		t.Fatal(err)
	}
	source, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: fixture.library.ID, Name: "Jump", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/placeholder/jump", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE library_sources SET locator = ?, locator_hash = ? WHERE id = ?`),
		"a/jump/../lib", "legacy-jump", source.ID); err != nil {
		t.Fatal(err)
	}
	// Startup disables it first.
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	changes, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, base+string(filepath.Separator))
	if err != nil || len(changes) != 1 || changes[0].To != base+"/a/jump/../lib" {
		t.Fatalf("conversion = %+v, %v; want the locator kept as written under the base", changes, err)
	}
	resolved, err := filepath.EvalSymlinks(changes[0].To)
	if err != nil || resolved != filepath.Join(base, "b", "lib") {
		t.Fatalf("%s resolves to %q, %v; want b/lib, as the kernel resolves it", changes[0].To, resolved, err)
	}
}

func listsRendition(t *testing.T, fixture seekVideoFixture, blob, rendition string) bool {
	t.Helper()
	targets, _, err := fixture.database.ListPresentationAssetTargetPage(context.Background(),
		storage.PresentationAssetTargetPage{BlobIDs: []string{blob}, Limit: 10, MaxTargets: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		if target.RenditionID == rendition {
			return true
		}
	}
	return false
}

// Converting a source is one transaction: when
// requeueing its inspections fails, its locator is not changed either.
func TestAConversionThatFailsChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	source, _, _ := newLegacySource(t, fixture, "4").source, "", ""
	// Startup disables it first.
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE FUNCTION refuse_requeue() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'requeue refused'; END $$`,
		`CREATE TRIGGER refuse_requeue BEFORE UPDATE OF status ON media_inspections
			FOR EACH ROW EXECUTE FUNCTION refuse_requeue()`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE media_inspections SET error_code = 'invalid_location'
		WHERE blob_id IN (SELECT blob_id FROM file_locations WHERE source_id = ?)`), source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, t.TempDir()); err == nil {
		t.Fatal("a conversion whose requeue failed reported success")
	}
	after, err := fixture.database.GetLibrarySource(ctx, source.ID)
	if err != nil || after.Locator != "legacy/media-4" {
		t.Fatalf("locator after a failed conversion = %q, %v; want it unchanged", after.Locator, err)
	}
}

// legacySource is a source of the fixture's library saved, enabled, with the
// relative locator "legacy/media-<digit>" as an earlier version could, holding
// one video rendition with a pending inspection, a second file whose
// inspection failed as invalid_location, and an archive whose member is
// another rendition's blob. It returns the source, the video's blob and
// rendition, the failed file's blob, and the member's blob and rendition.
type legacyFixture struct {
	source                      storage.LibrarySource
	blob, rendition, failed     string
	memberBlob, memberRendition string
}

func newLegacySource(t *testing.T, fixture seekVideoFixture, digit string) legacyFixture {
	t.Helper()
	ctx := context.Background()
	raw, bind := rawSQL(t, fixture)
	source, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: fixture.library.ID, Name: "Legacy " + digit, Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/placeholder/legacy-" + digit, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE library_sources SET locator = ?, locator_hash = ? WHERE id = ?`),
		"legacy/media-"+digit, "legacy-"+digit, source.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{
		{LibraryID: fixture.library.ID, SourceID: source.ID, RelativePath: "legacy.mp4", SHA256: strings.Repeat(digit, 64),
			Size: 10, ModifiedAt: now, ObservedAt: now},
		{LibraryID: fixture.library.ID, SourceID: source.ID, RelativePath: "failed.mp4", SHA256: strings.Repeat("f"+digit, 32),
			Size: 10, ModifiedAt: now, ObservedAt: now},
		// The member's bytes are also a file of the fixture's own source.
		{LibraryID: fixture.library.ID, SourceID: fixture.source.ID, RelativePath: "member-" + digit + ".mp4",
			SHA256: strings.Repeat("e"+digit, 32), Size: 10, ModifiedAt: now, ObservedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	blobOf := func(relative string) string {
		var blob string
		if err := raw.QueryRowContext(ctx, bind(`SELECT blob_id FROM file_locations WHERE relative_path = ?`),
			relative).Scan(&blob); err != nil {
			t.Fatal(err)
		}
		return blob
	}
	legacy := legacyFixture{source: source, blob: blobOf("legacy.mp4"), failed: blobOf("failed.mp4"),
		memberBlob: blobOf("member-" + digit + ".mp4")}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE media_inspections SET status = 'failed', attempt_count = 3,
		error_code = 'invalid_location' WHERE blob_id = ?`), legacy.failed); err != nil {
		t.Fatal(err)
	}
	rendition := func(blob, title string) string {
		graph, err := fixture.database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: fixture.library.ID, Title: title, Editions: []storage.CreateEditionParams{{Name: "Original",
				Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
					StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
					Renditions: []storage.CreateRenditionParams{{BlobID: blob, Label: "Original", Container: "mp4",
						VideoCodec: "h264", AudioCodec: "aac", Width: 640, Height: 360, Bitrate: 1_000_000,
						DurationMS: 60_000}}}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	}
	legacy.rendition = rendition(legacy.blob, "Legacy "+digit)
	legacy.memberRendition = rendition(legacy.memberBlob, "Member "+digit)
	// An archive on the legacy source holds the member.
	stamp := now.Format(time.RFC3339Nano)
	archiveBlob, archiveLocation, image, member := "a0000000-0000-4000-8000-00000000000"+digit,
		"b0000000-0000-4000-8000-00000000000"+digit, "c0000000-0000-4000-8000-00000000000"+digit,
		"d0000000-0000-4000-8000-00000000000"+digit
	digest := strings.Repeat("a"+digit, 32)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES (?,?,?,?)`, []any{archiveBlob, digest, 100, stamp}},
		{`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,
			modified_at,observed_at,created_at,updated_at,available) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			[]any{archiveLocation, fixture.library.ID, source.ID, archiveBlob, "archive.zip", digest, 100, stamp, stamp,
				stamp, stamp, true}},
		{`INSERT INTO catalog_images (id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,
			description,width,height,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			[]any{image, fixture.library.ID, legacy.memberBlob, digest, "test", image, "Member", "", 1, 1, stamp, stamp}},
		{`INSERT INTO archive_image_locations (id,library_id,source_id,archive_location_id,archive_blob_id,
			member_blob_id,image_id,member_path,member_path_hash,size_bytes,position,available,observed_at,last_scan_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			[]any{member, fixture.library.ID, source.ID, archiveLocation, archiveBlob, legacy.memberBlob, image,
				"member.mp4", digest, 100, 0, true, stamp, "test"}},
	} {
		if _, err := raw.ExecContext(ctx, bind(statement.query), statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	return legacy
}

// failedAsset is a seek video of the rendition that failed three times as code.
func failedAsset(t *testing.T, fixture seekVideoFixture, blob, rendition, code string) string {
	t.Helper()
	ctx := context.Background()
	raw, bind := rawSQL(t, fixture)
	asset, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, blob, "failed-"+rendition,
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: rendition})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE generated_assets SET status = 'failed', attempt_count = 3,
		error_code = ? WHERE id = ?`), code, asset.ID); err != nil {
		t.Fatal(err)
	}
	return asset.ID
}

// assetQueued reports an asset pending on a queued job of its own, and its attempts.
func assetQueued(t *testing.T, fixture seekVideoFixture, asset string) (bool, int) {
	t.Helper()
	raw, bind := rawSQL(t, fixture)
	var status, jobStatus string
	var attempts int
	if err := raw.QueryRowContext(context.Background(), bind(`SELECT a.status, COALESCE(j.status, ''), a.attempt_count
		FROM generated_assets a LEFT JOIN operational_jobs j ON j.id = a.job_id WHERE a.id = ?`),
		asset).Scan(&status, &jobStatus, &attempts); err != nil {
		t.Fatal(err)
	}
	return status == "pending" && jobStatus == "queued", attempts
}

func claimAll(t *testing.T, fixture seekVideoFixture) map[string]bool {
	t.Helper()
	claimed := map[string]bool{}
	for {
		work, err := fixture.database.ClaimPendingInspection(context.Background())
		if errors.Is(err, storage.ErrInspectionNotFound) {
			return claimed
		}
		if err != nil {
			t.Fatal(err)
		}
		claimed[work.BlobID] = true
	}
}

// A filesystem source whose locator is not an
// absolute local path is disabled at startup, with its reason, and its work
// waits the way a disabled source's does: its inspections are not claimed and
// its renditions are not listed for generated assets. It cannot be enabled
// while its locator is unresolved; enabled with an absolute one, it reopens
// what waited: inspections that failed for it, and generated assets that
// failed for it, its archive members' included.
func TestAnUnresolvedSourceIsDisabledAndEnablingItReopensItsWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	legacy := newLegacySource(t, fixture, "5")
	video := failedAsset(t, fixture, legacy.blob, legacy.rendition, "software_generation_failed")
	member := failedAsset(t, fixture, legacy.memberBlob, legacy.memberRendition, "source_unavailable")
	unresolved, err := fixture.database.DisableUnresolvedSources(ctx)
	if err != nil || len(unresolved) != 1 || unresolved[0].SourceID != legacy.source.ID {
		t.Fatalf("disabled %+v, %v; want the legacy source", unresolved, err)
	}
	disabled, err := fixture.database.GetLibrarySource(ctx, legacy.source.ID)
	if err != nil || disabled.Enabled || disabled.DisabledReason != storage.SourceDisabledUnresolvedLocator {
		t.Fatalf("legacy source = %+v, %v; want disabled for its locator", disabled, err)
	}
	// The fixture's own files are claimed; the disabled source's are not.
	if claimed := claimAll(t, fixture); claimed[legacy.blob] {
		t.Fatal("a disabled source's inspection was claimed")
	}
	if listsRendition(t, fixture, legacy.blob, legacy.rendition) {
		t.Fatal("a disabled source's rendition was listed for generated assets")
	}
	if _, err := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: disabled.Name, Kind: storage.LibrarySourceKindFilesystem, Locator: disabled.Locator,
		Enabled: true}); !errors.Is(err, storage.ErrLibrarySourceUnresolved) {
		t.Fatalf("enabling it with its relative locator = %v; want it refused", err)
	}
	enabled, err := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: disabled.Name, Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil || !enabled.Enabled || enabled.DisabledReason != "" {
		t.Fatalf("enabled with an absolute locator = %+v, %v", enabled, err)
	}
	claimed := claimAll(t, fixture)
	if !claimed[legacy.blob] || !claimed[legacy.failed] {
		t.Fatalf("claimed %v; want its waiting inspection and the one that failed for it", claimed)
	}
	for name, asset := range map[string]string{"its video's": video, "its archive member's": member} {
		if queued, attempts := assetQueued(t, fixture, asset); !queued || attempts != 0 {
			t.Fatalf("%s asset queued %v with %d attempts; want a repair queued, attempts reset", name, queued,
				attempts)
		}
	}
}

// With VELVET_LEGACY_SOURCE_BASE, converting a
// source Velvet had disabled for its locator enables it again and reopens
// its work through the same helper as enabling it does.
func TestConvertingADisabledSourceEnablesItAndReopensItsWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	legacy := newLegacySource(t, fixture, "6")
	member := failedAsset(t, fixture, legacy.memberBlob, legacy.memberRendition, "software_generation_failed")
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	claimAll(t, fixture)
	if _, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	converted, err := fixture.database.GetLibrarySource(ctx, legacy.source.ID)
	if err != nil || !converted.Enabled || converted.DisabledReason != "" {
		t.Fatalf("converted source = %+v, %v; want it enabled again", converted, err)
	}
	claimed := claimAll(t, fixture)
	if !claimed[legacy.blob] || !claimed[legacy.failed] {
		t.Fatalf("claimed %v after conversion", claimed)
	}
	if queued, _ := assetQueued(t, fixture, member); !queued {
		t.Fatal("archive member's asset was not queued again")
	}
}

// Only another source's locator is a collision; any
// other failure converting a locator stops startup with the error.
func TestOnlyAUniqueViolationIsACollision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, _ := rawSQL(t, fixture)
	legacy := newLegacySource(t, fixture, "7")
	// Startup disables it first.
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE FUNCTION refuse_conversion() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'disk I/O error'; END $$`,
		`CREATE TRIGGER refuse_conversion BEFORE UPDATE OF locator ON library_sources
			FOR EACH ROW EXECUTE FUNCTION refuse_conversion()`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	changes, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, t.TempDir())
	if err == nil {
		t.Fatalf("a conversion that failed for another reason = %+v; want startup stopped with the error", changes)
	}
	after, getErr := fixture.database.GetLibrarySource(ctx, legacy.source.ID)
	if getErr != nil || after.Locator != "legacy/media-7" {
		t.Fatalf("locator after the failure = %q, %v; want it unchanged", after.Locator, getErr)
	}
}
