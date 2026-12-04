package storage_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// These tests pin the OperationalJob transitions that generated-asset work
// drives: cancel-by-reprioritize, supersession and the lease-checked retry.
// They run against the production storage boundary and
// observe only durable job, event and asset rows.

type assetTransitionFixture struct {
	ctx         context.Context
	database    *storage.Database
	raw         *sql.DB
	libraryID   string
	blobID      string
	renditionID string
}

func withAssetTransitionDatabase(t *testing.T, run func(t *testing.T, fixture assetTransitionFixture)) {
	t.Helper()
	run(t, newAssetTransitionFixture(t))
}

func newAssetTransitionFixture(t *testing.T) assetTransitionFixture {
	t.Helper()
	ctx := t.Context()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Asset transitions"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("asset transition source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 24,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations: %#v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID,
		Title: "Asset transitions", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Main",
					Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return assetTransitionFixture{ctx: ctx, database: database, raw: raw, libraryID: library.ID,
		blobID: locations[0].BlobID, renditionID: graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID}
}

// requestPreview queues a preview whose identity is set by its duration.
func (fixture assetTransitionFixture) requestPreview(t *testing.T, key string, durationMS int64,
	interactive bool) (storage.GeneratedAsset, storage.Job, bool, error) {
	t.Helper()
	return fixture.database.RequestSeekAsset(fixture.ctx, fixture.libraryID, fixture.blobID, key,
		storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: fixture.renditionID,
			Width: 320, Height: 180, DurationMS: durationMS, Interactive: interactive})
}

func (fixture assetTransitionFixture) mustPreview(t *testing.T, key string, durationMS int64,
	interactive bool) (storage.GeneratedAsset, storage.Job) {
	t.Helper()
	asset, job, created, err := fixture.requestPreview(t, key, durationMS, interactive)
	if err != nil || !created {
		t.Fatalf("request preview %q: %#v %#v %v %v", key, asset, job, created, err)
	}
	return asset, job
}

func (fixture assetTransitionFixture) job(t *testing.T, id string) storage.Job {
	t.Helper()
	job, err := fixture.database.GetJob(fixture.ctx, fixture.libraryID, id)
	if err != nil {
		t.Fatalf("get job %s: %v", id, err)
	}
	return job
}

func (fixture assetTransitionFixture) asset(t *testing.T, id string) storage.GeneratedAsset {
	t.Helper()
	asset, err := fixture.database.GetGeneratedAsset(fixture.ctx, fixture.libraryID, id)
	if err != nil {
		t.Fatalf("get asset %s: %v", id, err)
	}
	return asset
}

func (fixture assetTransitionFixture) events(t *testing.T, jobID string) []storage.JobEvent {
	t.Helper()
	events, err := fixture.database.ListJobEvents(fixture.ctx, fixture.libraryID, jobID, 0, 100)
	if err != nil {
		t.Fatalf("list events %s: %v", jobID, err)
	}
	return events
}

func (fixture assetTransitionFixture) jobCount(t *testing.T) int {
	t.Helper()
	jobs, err := fixture.database.ListJobs(fixture.ctx, storage.ListJobsParams{LibraryID: fixture.libraryID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(jobs)
}

// rawExec runs SQL outside the storage module, numbering ? placeholders.
func (fixture assetTransitionFixture) rawExec(t *testing.T, query string, args ...any) {
	t.Helper()
	for index := 1; strings.Contains(query, "?"); index++ {
		query = strings.Replace(query, "?", "$"+strconv.Itoa(index), 1)
	}
	if _, err := fixture.raw.ExecContext(fixture.ctx, query, args...); err != nil {
		t.Fatalf("raw statement %q: %v", query, err)
	}
}

func (fixture assetTransitionFixture) expireLease(t *testing.T, jobID string) {
	t.Helper()
	fixture.rawExec(t, `UPDATE operational_jobs SET lease_expires_at=? WHERE id=?`,
		time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano), jobID)
}

// failGeneratedAssetUpdates installs a database trigger that aborts any
// generated_assets update matching condition, so a transition fails after its
// job write but before commit.
func (fixture assetTransitionFixture) failGeneratedAssetUpdates(t *testing.T, condition string) {
	t.Helper()
	name := "test_fail_asset_update_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	fixture.rawExec(t, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected generated asset failure'; END $$`)
	fixture.rawExec(t, `CREATE TRIGGER `+name+` BEFORE UPDATE ON generated_assets FOR EACH ROW
		WHEN (`+condition+`) EXECUTE FUNCTION `+name+`()`)
	t.Cleanup(func() {
		_, _ = fixture.raw.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS `+name+` ON generated_assets`)
		_, _ = fixture.raw.ExecContext(context.Background(), `DROP FUNCTION IF EXISTS `+name+`()`)
	})
}

type wantEvent struct {
	Type   string
	Status storage.JobStatus
	Detail string
}

func requireEvents(t *testing.T, label string, events []storage.JobEvent, want ...wantEvent) {
	t.Helper()
	if len(events) != len(want) {
		t.Fatalf("%s: got %d events %s, want %d", label, len(events), describeEvents(events), len(want))
	}
	for index, event := range events {
		if event.Sequence != int64(index+1) || event.Type != want[index].Type || event.Status != want[index].Status ||
			(want[index].Detail != "" && string(event.DetailJSON) != want[index].Detail) {
			t.Fatalf("%s: event %d = %s, want %+v", label, index, describeEvents(events[index:index+1]), want[index])
		}
	}
}

func describeEvents(events []storage.JobEvent) string {
	parts := make([]string, 0, len(events))
	for _, event := range events {
		parts = append(parts, strconv.FormatInt(event.Sequence, 10)+":"+event.Type+"/"+string(event.Status)+
			string(event.DetailJSON))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func requireCancelledJob(t *testing.T, label string, job storage.Job, code, message string) {
	t.Helper()
	if job.Status != storage.JobCancelled || job.Error.Code != code || job.Error.Message != message ||
		job.CompletedAt == nil || job.LeaseOwner != "" || job.LeaseExpiresAt != nil || job.CancellationRequestedAt != nil {
		t.Fatalf("%s: job %#v, want canceled %s %q", label, job, code, message)
	}
}

func TestGeneratedAssetReprioritizeCancelsQueuedJob(t *testing.T) {
	t.Parallel()
	withAssetTransitionDatabase(t, func(t *testing.T, fixture assetTransitionFixture) {
		for _, path := range []string{"request", "regenerate", "thumbnail"} {
			t.Run(path, func(t *testing.T) {
				var asset storage.GeneratedAsset
				var background, promoted storage.Job
				var created bool
				var err error
				var repeat func() (storage.GeneratedAsset, storage.Job, bool, error)
				switch path {
				case "request":
					asset, background = fixture.mustPreview(t, "background-"+path, 10_000, false)
					asset, promoted, created, err = fixture.requestPreview(t, "interactive-"+path, 10_000, true)
					repeat = func() (storage.GeneratedAsset, storage.Job, bool, error) {
						return fixture.requestPreview(t, "interactive-again-"+path, 10_000, true)
					}
				case "regenerate":
					asset, background = fixture.mustPreview(t, "background-"+path, 11_000, false)
					asset, promoted, created, err = fixture.database.RegenerateThumbnail(fixture.ctx, fixture.libraryID,
						asset.ID, "operator-"+path, true)
					repeat = func() (storage.GeneratedAsset, storage.Job, bool, error) {
						return fixture.database.RegenerateThumbnail(fixture.ctx, fixture.libraryID, asset.ID, "operator-"+path, true)
					}
				case "thumbnail":
					params := storage.ThumbnailParameters{Width: 320, Height: 180, TimestampMS: 500}
					asset, background, created, err = fixture.database.RequestThumbnail(fixture.ctx, fixture.libraryID,
						fixture.blobID, "background-"+path, params)
					if err != nil || !created {
						t.Fatalf("background thumbnail: %v %v", created, err)
					}
					// An interactive request upgrades a background thumbnail
					// request through the replacement transition.
					interactive := params
					interactive.Interactive = true
					asset, promoted, created, err = fixture.database.RequestThumbnail(fixture.ctx, fixture.libraryID,
						fixture.blobID, "interactive-x-"+path, interactive)
					repeat = func() (storage.GeneratedAsset, storage.Job, bool, error) {
						return fixture.database.RequestThumbnail(fixture.ctx, fixture.libraryID, fixture.blobID,
							"interactive-y-"+path, interactive)
					}
				}
				if err != nil || !created || promoted.ID == background.ID || promoted.Status != storage.JobQueued ||
					!storage.JobRequestInteractive(string(promoted.RequestJSON)) {
					t.Fatalf("promote: %#v %v %v", promoted, created, err)
				}
				requireCancelledJob(t, "reprioritized", fixture.job(t, background.ID), "reprioritized",
					"Replaced by an interactive request.")
				requireEvents(t, "reprioritized", fixture.events(t, background.ID),
					wantEvent{"queued", storage.JobQueued, `{}`},
					wantEvent{"cancelled", storage.JobCancelled, `{"code":"reprioritized","reason":"interactive_request"}`})
				requireEvents(t, "promoted", fixture.events(t, promoted.ID),
					wantEvent{"queued", storage.JobQueued, `{"lane":"interactive","reason":"user_requested"}`})
				if stored := fixture.asset(t, asset.ID); stored.JobID != promoted.ID || stored.Status != string(storage.GeneratedAssetPending) {
					t.Fatalf("asset not attached to promoted job: %#v", stored)
				}

				// A duplicate interactive request finds the interactive job and
				// leaves both jobs' event logs alone.
				again, againJob, againCreated, err := repeat()
				if err != nil || againCreated || again.ID != asset.ID || againJob.ID != promoted.ID {
					t.Fatalf("duplicate promote: %#v %#v %v %v", again, againJob, againCreated, err)
				}
				if count := len(fixture.events(t, background.ID)); count != 2 {
					t.Fatalf("duplicate promote appended to the canceled job: %d", count)
				}
				if count := len(fixture.events(t, promoted.ID)); count != 1 {
					t.Fatalf("duplicate promote appended to the promoted job: %d", count)
				}
				// A duplicate terminal call on the canceled job is idempotent.
				finished, err := fixture.database.FinishJob(fixture.ctx, background.ID,
					storage.FinishJobParams{Status: storage.JobCancelled})
				if err != nil || finished.Status != storage.JobCancelled || len(fixture.events(t, background.ID)) != 2 {
					t.Fatalf("duplicate terminal finish: %#v %v", finished, err)
				}
				if _, err := fixture.database.FinishJob(fixture.ctx, background.ID,
					storage.FinishJobParams{Status: storage.JobSucceeded}); !errors.Is(err, storage.ErrJobConflict) {
					t.Fatalf("conflicting terminal finish: %v", err)
				}
			})
		}
	})
}

func TestGeneratedAssetSupersessionCancelsQueuedBackgroundJobs(t *testing.T) {
	t.Parallel()
	withAssetTransitionDatabase(t, func(t *testing.T, fixture assetTransitionFixture) {
		first, firstJob := fixture.mustPreview(t, "background-first", 10_000, false)
		second, secondJob := fixture.mustPreview(t, "background-second", 12_000, false)
		current, currentJob := fixture.mustPreview(t, "interactive-current", 14_000, true)
		const message = "Replaced by a current interactive generation request."
		for _, item := range []struct {
			asset storage.GeneratedAsset
			job   storage.Job
		}{{first, firstJob}, {second, secondJob}} {
			requireCancelledJob(t, "superseded", fixture.job(t, item.job.ID), "superseded", message)
			requireEvents(t, "superseded", fixture.events(t, item.job.ID),
				wantEvent{"queued", storage.JobQueued, `{}`},
				wantEvent{"cancelled", storage.JobCancelled, `{"code":"superseded","reason":"interactive_generation"}`})
			asset := fixture.asset(t, item.asset.ID)
			if asset.Status != string(storage.GeneratedAssetStale) || asset.Error.Code != "superseded" ||
				asset.Error.Message != message || asset.StaleAt == nil || asset.JobID != item.job.ID {
				t.Fatalf("superseded asset: %#v", asset)
			}
		}
		if job := fixture.job(t, currentJob.ID); job.Status != storage.JobQueued {
			t.Fatalf("current interactive job: %#v", job)
		}
		if asset := fixture.asset(t, current.ID); asset.Status != string(storage.GeneratedAssetPending) {
			t.Fatalf("current interactive asset: %#v", asset)
		}

		// Duplicate supersession, by a repeat and by a further interactive
		// identity, finds nothing queued on the background lane.
		if _, job, created, err := fixture.requestPreview(t, "interactive-current-again", 14_000, true); err != nil ||
			created || job.ID != currentJob.ID {
			t.Fatalf("duplicate interactive request: %#v %v %v", job, created, err)
		}
		fixture.mustPreview(t, "interactive-next", 16_000, true)
		for _, job := range []storage.Job{firstJob, secondJob} {
			if count := len(fixture.events(t, job.ID)); count != 2 {
				t.Fatalf("duplicate supersession appended to %s: %d", job.ID, count)
			}
		}
		if job := fixture.job(t, currentJob.ID); job.Status != storage.JobQueued || len(fixture.events(t, currentJob.ID)) != 1 {
			t.Fatalf("interactive work was superseded: %#v", job)
		}
	})
}

// claimFailedPreview leaves a preview's job running under worker with its
// asset failed, which is the state a retryable generation failure reaches.
func (fixture assetTransitionFixture) claimFailedPreview(t *testing.T, key, worker string,
	durationMS int64) (storage.GeneratedAsset, storage.Job) {
	t.Helper()
	asset, job := fixture.mustPreview(t, key, durationMS, false)
	fixture.claimAndFail(t, asset, job, worker)
	return asset, job
}

func (fixture assetTransitionFixture) claimAndFail(t *testing.T, asset storage.GeneratedAsset, job storage.Job, worker string) {
	t.Helper()
	if _, err := fixture.database.ClaimJob(fixture.ctx, job.ID, worker, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ClaimGeneratedAsset(fixture.ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.StartGeneratedAssetAttempt(fixture.ctx, asset.ID, job.ID, "ffmpeg", "preview"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.FailGeneratedAsset(fixture.ctx, asset.ID, job.ID, "decode_failed", "Decode failed."); err != nil {
		t.Fatal(err)
	}
}

func TestGeneratedAssetRetryRequiresTheCurrentLease(t *testing.T) {
	t.Parallel()
	withAssetTransitionDatabase(t, func(t *testing.T, fixture assetTransitionFixture) {
		asset, job := fixture.claimFailedPreview(t, "retry", "worker-a", 10_000)
		running := fixture.job(t, job.ID)
		started := []wantEvent{{"queued", storage.JobQueued, `{}`}, {"started", storage.JobRunning, `{}`}}

		// A worker that does not hold the lease cannot retry.
		if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-b", "transient", "Try later."); !errors.Is(err, storage.ErrJobConflict) {
			t.Fatalf("lease-owner mismatch: %v", err)
		}
		if after := fixture.job(t, job.ID); after.Status != storage.JobRunning || after.LeaseOwner != "worker-a" ||
			after.UpdatedUnixNano != running.UpdatedUnixNano {
			t.Fatalf("mismatched retry changed the job: %#v", after)
		}
		requireEvents(t, "mismatch", fixture.events(t, job.ID), started...)
		if stored := fixture.asset(t, asset.ID); stored.Status != string(storage.GeneratedAssetFailed) {
			t.Fatalf("mismatched retry changed the asset: %#v", stored)
		}

		retried, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-a", "transient", "Try later.")
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range []storage.Job{retried, fixture.job(t, job.ID)} {
			if candidate.Status != storage.JobQueued || candidate.Error.Code != "transient" ||
				candidate.Error.Message != "Try later." || candidate.LeaseOwner != "" || candidate.LeaseExpiresAt != nil ||
				candidate.Attempt != 1 || candidate.CompletedAt != nil {
				t.Fatalf("retried job: %#v", candidate)
			}
		}
		requireEvents(t, "retry", fixture.events(t, job.ID), append(started,
			wantEvent{"retry_scheduled", storage.JobQueued, `{}`})...)
		if stored := fixture.asset(t, asset.ID); stored.Status != string(storage.GeneratedAssetPending) ||
			stored.Error.Code != "transient" || stored.Error.Message != "Try later." || stored.JobID != job.ID {
			t.Fatalf("retried asset: %#v", stored)
		}

		// A duplicate retry is refused and leaves one retry event.
		if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-a", "transient", "Try later."); !errors.Is(err, storage.ErrJobConflict) {
			t.Fatalf("duplicate retry: %v", err)
		}
		if count := len(fixture.events(t, job.ID)); count != 3 {
			t.Fatalf("duplicate retry appended an event: %d", count)
		}

		// An expired lease is lost even to its owner.
		fixture.claimAndFail(t, asset, job, "worker-a")
		fixture.expireLease(t, job.ID)
		if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-a", "transient", "Try later."); !errors.Is(err, storage.ErrJobLeaseLost) {
			t.Fatalf("expired retry: %v", err)
		}
		if count := len(fixture.events(t, job.ID)); count != 4 {
			t.Fatalf("expired retry appended an event: %d", count)
		}

		// The final attempt cannot be retried.
		exhausted, exhaustedJob := fixture.mustPreview(t, "exhausted", 12_000, false)
		for attempt := 0; attempt < 3; attempt++ {
			fixture.claimAndFail(t, exhausted, exhaustedJob, "worker-a")
			if attempt < 2 {
				if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, exhaustedJob.ID, "worker-a", "transient", "Try later."); err != nil {
					t.Fatalf("retry attempt %d: %v", attempt+1, err)
				}
			}
		}
		if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, exhaustedJob.ID, "worker-a", "transient", "Try later."); !errors.Is(err, storage.ErrJobConflict) {
			t.Fatalf("exhausted retry: %v", err)
		}
	})
}

func TestGeneratedAssetRetryAfterLeaseReplacement(t *testing.T) {
	t.Parallel()
	withAssetTransitionDatabase(t, func(t *testing.T, fixture assetTransitionFixture) {
		asset, job := fixture.claimFailedPreview(t, "replaced", "worker-a", 10_000)
		fixture.expireLease(t, job.ID)
		replaced, err := fixture.database.ClaimJob(fixture.ctx, job.ID, "worker-b", time.Minute)
		if err != nil || replaced.LeaseOwner != "worker-b" || replaced.Attempt != 2 {
			t.Fatalf("replace lease: %#v %v", replaced, err)
		}
		// The retired worker's retry cannot settle the replacement lease.
		if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-a", "transient", "Try later."); !errors.Is(err, storage.ErrJobConflict) {
			t.Fatalf("retired worker retry: %v", err)
		}
		if after := fixture.job(t, job.ID); after.Status != storage.JobRunning || after.LeaseOwner != "worker-b" ||
			after.UpdatedUnixNano != replaced.UpdatedUnixNano {
			t.Fatalf("retired retry changed the replacement lease: %#v", after)
		}
		requireEvents(t, "replacement", fixture.events(t, job.ID),
			wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
			wantEvent{"started", storage.JobRunning, `{}`})
		if stored := fixture.asset(t, asset.ID); stored.Status != string(storage.GeneratedAssetFailed) {
			t.Fatalf("retired retry changed the asset: %#v", stored)
		}

		// Concurrent retries by the current owner settle exactly once.
		const callers = 4
		var wait sync.WaitGroup
		errs := make([]error, callers)
		for index := range callers {
			wait.Add(1)
			go func() {
				defer wait.Done()
				_, errs[index] = fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-b", "transient", "Try later.")
			}()
		}
		wait.Wait()
		succeeded := 0
		for _, err := range errs {
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, storage.ErrJobConflict), errors.Is(err, storage.ErrGeneratedAssetInvalid):
			default:
				t.Fatalf("concurrent retry: %v", err)
			}
		}
		if succeeded != 1 {
			t.Fatalf("concurrent retries succeeded %d times: %v", succeeded, errs)
		}
		requireEvents(t, "concurrent retry", fixture.events(t, job.ID),
			wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
			wantEvent{"started", storage.JobRunning, `{}`}, wantEvent{"retry_scheduled", storage.JobQueued, `{}`})
	})
}

// A retry racing a replacement claim either lands first, so the claim takes
// the requeued job, or wins against a claim that finds the lease still live.
// The event log stays strictly sequenced either way.
func TestGeneratedAssetRetryRacesAReplacementClaim(t *testing.T) {
	t.Parallel()
	withAssetTransitionDatabase(t, func(t *testing.T, fixture assetTransitionFixture) {
		for round := range 5 {
			asset, job := fixture.claimFailedPreview(t, "race-"+strconv.Itoa(round), "worker-a",
				int64(2_000+round*1_500))
			var wait sync.WaitGroup
			var retryErr, claimErr error
			wait.Add(2)
			go func() {
				defer wait.Done()
				_, retryErr = fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-a", "transient", "Try later.")
			}()
			go func() {
				defer wait.Done()
				_, claimErr = fixture.database.ClaimJob(fixture.ctx, job.ID, "worker-b", time.Minute)
			}()
			wait.Wait()
			if retryErr != nil {
				t.Fatalf("round %d retry: %v", round, retryErr)
			}
			queued := []wantEvent{{"queued", storage.JobQueued, `{}`}, {"started", storage.JobRunning, `{}`},
				{"retry_scheduled", storage.JobQueued, `{}`}}
			after := fixture.job(t, job.ID)
			switch {
			case claimErr == nil:
				if after.Status != storage.JobRunning || after.LeaseOwner != "worker-b" {
					t.Fatalf("round %d claimed job: %#v", round, after)
				}
				requireEvents(t, "race claim", fixture.events(t, job.ID), append(queued,
					wantEvent{"started", storage.JobRunning, `{}`})...)
			case errors.Is(claimErr, storage.ErrJobConflict):
				if after.Status != storage.JobQueued || after.LeaseOwner != "" {
					t.Fatalf("round %d requeued job: %#v", round, after)
				}
				requireEvents(t, "race retry", fixture.events(t, job.ID), queued...)
			default:
				t.Fatalf("round %d claim: %v", round, claimErr)
			}
			if stored := fixture.asset(t, asset.ID); stored.Status != string(storage.GeneratedAssetPending) {
				t.Fatalf("round %d asset: %#v", round, stored)
			}
		}
	})
}

func TestGeneratedAssetTransitionFailureRollsBackJobAssetAndEvents(t *testing.T) {
	t.Parallel()
	withAssetTransitionDatabase(t, func(t *testing.T, fixture assetTransitionFixture) {
		t.Run("supersession", func(t *testing.T) {
			asset, job := fixture.mustPreview(t, "rollback-supersede", 10_000, false)
			fixture.failGeneratedAssetUpdates(t, `NEW.status='stale'`)
			before := fixture.jobCount(t)
			if _, _, _, err := fixture.requestPreview(t, "rollback-interactive", 14_000, true); err == nil {
				t.Fatal("injected supersession failure was not reported")
			}
			if after := fixture.job(t, job.ID); after.Status != storage.JobQueued || after.Error.Code != "" || after.CompletedAt != nil {
				t.Fatalf("superseded job survived rollback: %#v", after)
			}
			requireEvents(t, "supersession rollback", fixture.events(t, job.ID), wantEvent{"queued", storage.JobQueued, `{}`})
			if stored := fixture.asset(t, asset.ID); stored.Status != string(storage.GeneratedAssetPending) || stored.StaleAt != nil {
				t.Fatalf("superseded asset survived rollback: %#v", stored)
			}
			if count := fixture.jobCount(t); count != before {
				t.Fatalf("interactive job survived rollback: %d jobs, want %d", count, before)
			}
		})
		for _, path := range []string{"request", "regenerate"} {
			t.Run("reprioritize "+path, func(t *testing.T) {
				duration := int64(20_000)
				if path == "regenerate" {
					duration = 22_000
				}
				asset, job := fixture.mustPreview(t, "rollback-"+path, duration, false)
				fixture.failGeneratedAssetUpdates(t, `NEW.job_id <> OLD.job_id`)
				before := fixture.jobCount(t)
				var err error
				if path == "request" {
					_, _, _, err = fixture.requestPreview(t, "rollback-interactive-"+path, duration, true)
				} else {
					_, _, _, err = fixture.database.RegenerateThumbnail(fixture.ctx, fixture.libraryID, asset.ID, "rollback-"+path, true)
				}
				if err == nil {
					t.Fatal("injected reprioritize failure was not reported")
				}
				if after := fixture.job(t, job.ID); after.Status != storage.JobQueued || after.Error.Code != "" || after.CompletedAt != nil {
					t.Fatalf("reprioritized job survived rollback: %#v", after)
				}
				requireEvents(t, "reprioritize rollback", fixture.events(t, job.ID), wantEvent{"queued", storage.JobQueued, `{}`})
				if stored := fixture.asset(t, asset.ID); stored.JobID != job.ID || stored.Status != string(storage.GeneratedAssetPending) {
					t.Fatalf("asset moved despite rollback: %#v", stored)
				}
				if count := fixture.jobCount(t); count != before {
					t.Fatalf("promoted job survived rollback: %d jobs, want %d", count, before)
				}
			})
		}
		t.Run("retry", func(t *testing.T) {
			asset, job := fixture.claimFailedPreview(t, "rollback-retry", "worker-a", 26_000)
			fixture.failGeneratedAssetUpdates(t, `NEW.status='pending'`)
			running := fixture.job(t, job.ID)
			if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-a", "transient", "Try later."); err == nil {
				t.Fatal("injected retry failure was not reported")
			}
			if after := fixture.job(t, job.ID); after.Status != storage.JobRunning || after.LeaseOwner != "worker-a" ||
				after.UpdatedUnixNano != running.UpdatedUnixNano || after.Error.Code != "" {
				t.Fatalf("retried job survived rollback: %#v", after)
			}
			requireEvents(t, "retry rollback", fixture.events(t, job.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`})
			if stored := fixture.asset(t, asset.ID); stored.Status != string(storage.GeneratedAssetFailed) {
				t.Fatalf("retried asset survived rollback: %#v", stored)
			}
		})
		t.Run("retry without a failed asset", func(t *testing.T) {
			asset, job := fixture.mustPreview(t, "rollback-running", 24_000, false)
			if _, err := fixture.database.ClaimJob(fixture.ctx, job.ID, "worker-a", time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.ClaimGeneratedAsset(fixture.ctx, asset.ID, job.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.RetryGeneratedAssetJob(fixture.ctx, job.ID, "worker-a", "transient", "Try later."); !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
				t.Fatalf("retry of running asset: %v", err)
			}
			if after := fixture.job(t, job.ID); after.Status != storage.JobRunning || after.LeaseOwner != "worker-a" {
				t.Fatalf("retry of running asset changed the job: %#v", after)
			}
			requireEvents(t, "running asset", fixture.events(t, job.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`})
		})
	})
}
