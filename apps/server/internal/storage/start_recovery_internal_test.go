package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A start waits only for the leases of a stopped worker. An asset whose job an older server finished without
// settling it stays pending until the next pass: a request for it gets the same asset, never a second job.
func TestStartRecoveryLeavesUnsettledAssetsToTheNextPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	home, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Unsettled"})
	if err != nil {
		t.Fatal(err)
	}
	library := home.ID
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library, Name: "Media",
		Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: strings.Repeat("ab", 32), Size: 13, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations %+v, %v", locations, err)
	}
	blob := locations[0].BlobID
	request := func() (GeneratedAsset, Job, bool) {
		asset, job, created, err := database.RequestThumbnail(ctx, library, blob, "unsettled",
			ThumbnailParameters{Width: 320, Height: 180})
		if err != nil {
			t.Fatal(err)
		}
		return asset, job, created
	}
	asset, job, created := request()
	if !created {
		t.Fatal("the asset exists already")
	}
	claimed, err := database.ClaimJob(ctx, job.ID, "worker", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.FinishJob(ctx, claimed.ID, FinishJobParams{WorkerID: "worker", Status: JobFailed,
		Error: JobError{Code: "media_damaged", Message: "The source is damaged."}}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `UPDATE generated_assets SET status='pending',error_code='',error_message=''
		WHERE id=$1`, asset.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.RecoverExpiredJobLeases(ctx, time.Now().Add(time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	again, _, created := request()
	if created || again.ID != asset.ID || again.Status != string(GeneratedAssetPending) {
		t.Fatalf("a request before the next pass: created %v, %+v", created, again)
	}
	if _, err := database.RecoverAbandonedJobs(ctx, time.Now().Add(time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	settled, err := database.GetGeneratedAsset(ctx, library, asset.ID)
	if err != nil || settled.Status != string(GeneratedAssetFailed) || settled.Error.Code != "media_damaged" {
		t.Fatalf("the next pass did not settle the asset: %+v, %v", settled, err)
	}
}

// The start waits for this search, so it must not read the finished jobs, however many there are.
func TestExpiredLeasesAreFoundWithoutReadingFinishedJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.sql.ExecContext(ctx, `ALTER TABLE operational_jobs SET (autovacuum_enabled=false)`); err != nil {
		t.Fatal(err)
	}
	insertOwnedJobs(t, database, "library", "", "finished-", 20_000)
	insertOwnedJobs(t, database, "library", "", "queued-", 5_000)
	insertOwnedJobs(t, database, "library", "", "running-", 3)
	if _, err := database.sql.ExecContext(ctx, `UPDATE operational_jobs SET status='queued' WHERE id LIKE 'queued-%'`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := database.sql.ExecContext(ctx, `UPDATE operational_jobs SET status='running',lease_owner='gone',
		lease_expires_at=CASE id WHEN 'running-3' THEN $1::text ELSE $2::text END WHERE id LIKE 'running-%'`,
		formatTime(now.Add(time.Hour)), formatTime(now.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	for _, statistics := range []bool{false, true} {
		if statistics {
			if _, err := database.sql.ExecContext(ctx, `VACUUM ANALYZE operational_jobs`); err != nil {
				t.Fatal(err)
			}
		}
		for _, cost := range randomPageCosts {
			scan := explainSearchAtPageCost(t, database, cost, expiredJobLeasesSQL, []any{formatTime(now), 500})
			t.Logf("statistics %v, page cost %s: %v rows, %v pages", statistics, cost, scan.rows["operational_jobs"], scan.buffers)
			if scan.matches != 2 || scan.rows["operational_jobs"] > 10 || scan.buffers > 60 {
				t.Errorf("statistics %v, page cost %s: found %v, read %v rows and %v pages", statistics, cost, scan.matches,
					scan.rows["operational_jobs"], scan.buffers)
			}
		}
	}
	recovered, err := database.RecoverExpiredJobLeases(ctx, now, 500)
	if err != nil || len(recovered) != 2 {
		t.Fatalf("recovered %d jobs: %v", len(recovered), err)
	}
}
