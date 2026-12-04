package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// TestBlobAudioStreamsReadsTheCompletedInspection: the
// playback planner reads a blob's inspected audio layout to plan an offset
// session's AAC; a blob without a completed inspection is unknown.
func TestBlobAudioStreamsReadsTheCompletedInspection(t *testing.T) {
	t.Parallel()
	checkBlobAudioStreams(t, storagetest.Open(t))
}

func checkBlobAudioStreams(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Audio")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Scene.mkv", strings.Repeat("b", 64), 42)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if _, known, err := database.BlobAudioStreams(ctx, work.BlobID); err != nil || known {
		t.Fatalf("before inspection: known %v, %v; want unknown", known, err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{
		BlobID: work.BlobID, Container: "matroska", DurationMS: 60_000, VideoCodec: "hevc", Width: 1920, Height: 1080,
		Audio: []storage.AudioStream{{Codec: "truehd", Channels: 8, ChannelLayout: "7.1"}},
	}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	streams, known, err := database.BlobAudioStreams(ctx, work.BlobID)
	if err != nil || !known || len(streams) != 1 || streams[0].Channels != 8 || streams[0].ChannelLayout != "7.1" {
		t.Fatalf("audio streams = %+v, known %v, %v", streams, known, err)
	}
}
