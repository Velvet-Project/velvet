package storage

import (
	"context"
	"testing"
	"time"
)

func TestVideoRetentionRequiresNewerReadyMontage(t *testing.T) {
	ctx := context.Background()
	f := newRankingFixture(t, ctx)
	db := f.database
	source, err := db.ResolveClipThumbnailSource(ctx, createCoverFixtureScene(t, ctx, db, f.library.ID))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i, id := range []string{"original", "range", "replacement"} {
		version := "preview-video-v2"
		if i == 0 {
			version = "preview-video-v1"
		}
		at := formatTime(now.AddDate(0, 0, i-7))
		_, err := db.sql.ExecContext(ctx, db.bind(`INSERT INTO generated_assets
 (id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,status,attempt_count,created_at,updated_at,storage_key,size_bytes)
 VALUES (?,?,?,'preview',?,'{}',?,'ready',1,?,?,?,10)`), id, source.LibraryID, source.BlobID, version, id, at, at, id+".mp4")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.sql.ExecContext(ctx, db.bind(`INSERT INTO generated_asset_renditions(asset_id,rendition_id) VALUES (?,?)`), id, source.RenditionID); err != nil {
			t.Fatal(err)
		}
	}
	var files removedFiles
	prune := func(want int64) {
		t.Helper()
		n, err := db.PruneGeneratedVideos(ctx, now, 100, files.remove)
		if err != nil || n != want {
			t.Fatalf("deleted %d, want %d: %v", n, want, err)
		}
	}
	prune(0)
	if _, err := db.sql.ExecContext(ctx, `UPDATE generated_assets SET parameters_json='{"segmentStarts":[0]}',status='pending' WHERE id='replacement'`); err != nil {
		t.Fatal(err)
	}
	prune(0)
	if _, err := db.sql.ExecContext(ctx, `UPDATE generated_assets SET status='ready' WHERE id='replacement'`); err != nil {
		t.Fatal(err)
	}
	prune(1)
	prune(0)
	if len(files.keys) != 1 || files.keys[0] != "original.mp4" {
		t.Fatal(files.keys)
	}
}
