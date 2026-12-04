package storage_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// TestPostgresGPUQuarantineRecordsListsAndAuditsDecisions keeps the
// quarantine list across a restart (the table), names the file for the
// administrator (its scene's title and its file name), counts each stall,
// and audits every decision with the file it applied to: allow GPU releases
// the file until it stalls again, keep on CPU holds it.
func TestPostgresGPUQuarantineRecordsListsAndAuditsDecisions(t *testing.T) {
	t.Parallel()
	database, _, blobID, _ := sceneOpenFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 19, 9, 30, 0, 0, time.UTC)
	stall := hardwarestall.FileStall{BlobID: blobID, Operation: hardwarestall.OperationStereoPreview,
		Device: "/dev/dri/renderD128", Trigger: hardwarestall.TriggerStallTimeout,
		Source: hardwarestall.SourceGeneratedAssets, At: at,
		Media: hardwarestall.Media{Codec: "hevc", Width: 8192, Height: 4096, BitDepth: 8, VR: true}, Revision: 10}
	if _, err := database.RecordGPUFileStall(ctx, stall); err != nil {
		t.Fatal(err)
	}
	// A later playback stall knows less of the media: what was known stays.
	later := stall
	later.At, later.Operation, later.Source = at.Add(time.Minute), hardwarestall.OperationPlaybackTranscode,
		hardwarestall.SourcePlayback
	later.Media = hardwarestall.Media{Codec: "hevc", VR: true}
	later.Revision = 20
	if _, err := database.RecordGPUFileStall(ctx, later); err != nil {
		t.Fatal(err)
	}
	files, highest, err := database.GPUQuarantineState(ctx)
	if err != nil || len(files) != 1 || files[blobID].Decision != hardwarestall.DecisionPending ||
		files[blobID].Revision != 20 || highest != 20 {
		t.Fatalf("files = %v, highest %d, %v", files, highest, err)
	}
	entries, _, err := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	entry := entries[0]
	if entry.SceneID == "" || entry.SceneTitle == "" || entry.FileName == "" || strings.Contains(entry.FileName, "/") ||
		entry.SourceClass != "hevc-8bit-beyond_uhd-vr" || entry.Stalls != 2 ||
		entry.Operation != hardwarestall.OperationPlaybackTranscode || entry.Source != hardwarestall.SourcePlayback ||
		!entry.FirstStalledAt.Equal(at) || !entry.LastStalledAt.Equal(at.Add(time.Minute)) || entry.DecidedAt != nil {
		t.Fatalf("entry = %+v", entry)
	}

	audit := storage.RecordAuthorizationAuditEventParams{ActorKind: "oidc_user", ActorSubjectDigest: strings.Repeat("d", 64),
		ActorRole: "admin", Action: "processing.gpu_quarantine.allow_gpu", Outcome: "succeeded", RequestID: "request-1"}
	decided, err := database.DecideGPUQuarantine(ctx, []string{blobID, blobID, "not-listed"},
		hardwarestall.DecisionAllowGPU, 30, audit)
	if err != nil || len(decided.Changed) != 1 || decided.Changed[0] != blobID {
		t.Fatalf("allow = %+v, %v", decided, err)
	}
	// It returns each requested file's row after it; one not listed has none.
	if row, known := decided.Rows[blobID]; !known || len(decided.Rows) != 1 ||
		row != (hardwarestall.QuarantineEntry{Decision: hardwarestall.DecisionAllowGPU, Revision: 30,
			Device: "/dev/dri/renderD128"}) {
		t.Fatalf("rows after the decision = %+v", decided.Rows)
	}
	if files, _, _ := database.GPUQuarantineState(ctx); files[blobID].Decision != hardwarestall.DecisionAllowGPU {
		t.Fatalf("an allowed file is still kept off the GPU: %v", files)
	}
	if entries, _, _ := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{}); len(entries) != 0 {
		t.Fatalf("an allowed file is still listed: %+v", entries)
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Target != "gpu_file:"+blobID+":allow_gpu" ||
		events[0].Action != "processing.gpu_quarantine.allow_gpu" {
		t.Fatalf("audit = %+v, %v", events, err)
	}
	// Allowing it again changes nothing and audits nothing.
	if decided, err := database.DecideGPUQuarantine(ctx, []string{blobID}, hardwarestall.DecisionAllowGPU,
		31, audit); err != nil || len(decided.Changed) != 0 {
		t.Fatalf("repeat allow = %+v, %v", decided, err)
	}
	// A stall from before the decision whose write arrives after it only
	// counts: it never reopens the file.
	late := stall
	late.Revision, late.Operation = 25, hardwarestall.OperationSprite
	// It returns the row as it is after the write, the decision's: the list
	// in memory takes that row, so it agrees with the table.
	if row, err := database.RecordGPUFileStall(ctx, late); err != nil ||
		row != (hardwarestall.QuarantineEntry{Decision: hardwarestall.DecisionAllowGPU, Revision: 30,
			Device: "/dev/dri/renderD128"}) {
		t.Fatalf("a late stall write = %+v, %v; want the decision's row", row, err)
	}
	if files, _, _ := database.GPUQuarantineState(ctx); files[blobID].Decision != hardwarestall.DecisionAllowGPU ||
		files[blobID].Revision != 30 {
		t.Fatalf("a late stall write reopened the file: %+v", files[blobID])
	}
	if entries, _, _ := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{}); len(entries) != 0 {
		t.Fatalf("a late stall write listed the file again: %+v", entries)
	}

	// It stalls again after the decision: straight back, its count one
	// higher for each stall, the late one included.
	stall.Revision = 40
	if _, err := database.RecordGPUFileStall(ctx, stall); err != nil {
		t.Fatal(err)
	}
	if entries, _, _ := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{}); len(entries) != 1 || entries[0].Stalls != 4 ||
		entries[0].Decision != hardwarestall.DecisionPending || entries[0].Operation != hardwarestall.OperationStereoPreview {
		t.Fatalf("after another stall = %+v", entries)
	}
	audit.Action = "processing.gpu_quarantine.keep_cpu"
	// A decision older than the file's revision is refused too.
	if decided, err := database.DecideGPUQuarantine(ctx, []string{blobID}, hardwarestall.DecisionKeepCPU,
		35, audit); err != nil || len(decided.Changed) != 0 {
		t.Fatalf("an older keep = %+v, %v", decided, err)
	}
	if decided, err := database.DecideGPUQuarantine(ctx, []string{blobID}, hardwarestall.DecisionKeepCPU,
		50, audit); err != nil || len(decided.Changed) != 1 {
		t.Fatalf("keep = %+v, %v", decided, err)
	}
	stall.Revision = 60
	if _, err := database.RecordGPUFileStall(ctx, stall); err != nil {
		t.Fatal(err)
	}
	entries, _, _ = database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{})
	if len(entries) != 1 || entries[0].Decision != hardwarestall.DecisionKeepCPU || entries[0].DecidedAt == nil ||
		entries[0].Stalls != 5 {
		t.Fatalf("a kept file = %+v", entries)
	}
	for _, invalid := range [][]string{nil, {""}, {strings.Repeat("x", 37)}} {
		if _, err := database.DecideGPUQuarantine(ctx, invalid, hardwarestall.DecisionKeepCPU,
			70, audit); !errors.Is(err, storage.ErrGPUQuarantineInvalid) {
			t.Fatalf("decision on %q = %v", invalid, err)
		}
	}
	if _, err := database.DecideGPUQuarantine(ctx, []string{blobID}, "pending",
		70, audit); !errors.Is(err, storage.ErrGPUQuarantineInvalid) {
		t.Fatalf("an unknown decision = %v", err)
	}
}

// TestPostgresGPUFailingFilesWaitForAnAdministrator stores the GPU-failing
// mark without its automatic retry: files that stalled on a
// device found failing are gpu_failing with their evidence (a file kept on the
// CPU is not touched) and stay so until an administrator decides. Every
// write returns the rows it left, which the list in memory takes.
func TestPostgresGPUFailingFilesWaitForAnAdministrator(t *testing.T) {
	t.Parallel()
	database, _, blobID, _ := sceneOpenFixture(t)
	ctx := context.Background()
	stall := hardwarestall.FileStall{BlobID: blobID, Operation: hardwarestall.OperationPreview,
		Device: "/dev/dri/renderD128", Trigger: hardwarestall.TriggerStallTimeout,
		Source: hardwarestall.SourceGeneratedAssets, At: time.Now(), Revision: 10}
	if row, err := database.RecordGPUFileStall(ctx, stall); err != nil ||
		row != (hardwarestall.QuarantineEntry{Decision: hardwarestall.DecisionPending, Revision: 10, Device: stall.Device}) {
		t.Fatalf("the first stall = %+v, %v", row, err)
	}
	// An older mark changes nothing, and says so in the row it returns; a
	// blob with no row has none.
	rows, err := database.MarkGPUFailing(ctx, []string{blobID, "not-listed"}, "/dev/dri/renderD128", 5)
	if err != nil || len(rows) != 1 || rows[blobID].Decision != hardwarestall.DecisionPending || rows[blobID].Revision != 10 {
		t.Fatalf("an older mark = %+v, %v", rows, err)
	}
	rows, err = database.MarkGPUFailing(ctx, []string{blobID}, "/dev/dri/renderD128", 20)
	if err != nil || rows[blobID] != (hardwarestall.QuarantineEntry{Decision: hardwarestall.DecisionGPUFailing,
		Revision: 20, Device: "/dev/dri/renderD128"}) {
		t.Fatalf("the mark = %+v, %v", rows, err)
	}
	entries, _, err := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{})
	if err != nil || len(entries) != 1 || entries[0].Decision != hardwarestall.DecisionGPUFailing ||
		entries[0].Stalls != 1 || entries[0].Operation != hardwarestall.OperationPreview {
		t.Fatalf("a failing GPU's file = %+v, %v", entries, err)
	}
	// A newer stall of it is back awaiting review; a newer failure marks it
	// again.
	stall.Revision = 40
	if row, err := database.RecordGPUFileStall(ctx, stall); err != nil || row.Decision != hardwarestall.DecisionPending ||
		row.Revision != 40 {
		t.Fatalf("a newer stall = %+v, %v", row, err)
	}
	if rows, err := database.MarkGPUFailing(ctx, []string{blobID}, "/dev/dri/renderD128", 50); err != nil ||
		rows[blobID].Decision != hardwarestall.DecisionGPUFailing {
		t.Fatalf("a second failure = %+v, %v", rows, err)
	}
	// A file kept on the CPU is never marked.
	audit := storage.RecordAuthorizationAuditEventParams{ActorKind: "oidc_user", ActorSubjectDigest: strings.Repeat("d", 64),
		ActorRole: "admin", Action: "processing.gpu_quarantine.keep_cpu", Outcome: "succeeded", RequestID: "request-1"}
	if decided, err := database.DecideGPUQuarantine(ctx, []string{blobID}, hardwarestall.DecisionKeepCPU, 70,
		audit); err != nil || len(decided.Changed) != 1 || decided.Rows[blobID].Decision != hardwarestall.DecisionKeepCPU {
		t.Fatalf("keep = %+v, %v", decided, err)
	}
	if rows, err := database.MarkGPUFailing(ctx, []string{blobID}, "/dev/dri/renderD128", 80); err != nil ||
		rows[blobID] != (hardwarestall.QuarantineEntry{Decision: hardwarestall.DecisionKeepCPU, Revision: 70,
			Device: "/dev/dri/renderD128"}) {
		t.Fatalf("a kept file's mark = %+v, %v", rows, err)
	}
}

// quarantineBlobs commits count files to a new library and returns their
// blobs.
func quarantineBlobs(t *testing.T, database *storage.Database, count int) []string {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "GPU quarantine pages"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Pages", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	files := make([]storage.ObservedFile, count)
	for index := range files {
		files[index] = storage.ObservedFile{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: fmt.Sprintf("file-%02d.mp4", index), SHA256: fmt.Sprintf("%064x", index+1),
			Size: 42, ModifiedAt: now, ObservedAt: now}
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != count {
		t.Fatalf("locations = %d, %v", len(locations), err)
	}
	blobs := make([]string, count)
	for index, location := range locations {
		blobs[index] = location.BlobID
	}
	return blobs
}

// TestPostgresGPUQuarantinePagesEveryFileOnceInOrder is a regression test: the list was cut at 500, so older files were unreachable.
// Small pages walk every file once, in the list's order (awaiting review,
// GPU was failing, kept on CPU; newest stall first; ties by blob), and the
// decision filter narrows it.
func TestPostgresGPUQuarantinePagesEveryFileOnceInOrder(t *testing.T) {
	t.Parallel()
	database := storagetest.Open(t)
	ctx := context.Background()
	blobs := quarantineBlobs(t, database, 9)
	base := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	for index, blob := range blobs {
		// Pairs share a stall time, so the blob breaks ties.
		stall := hardwarestall.FileStall{BlobID: blob, Operation: hardwarestall.OperationPreview, Device: "cuda:0",
			Trigger: hardwarestall.TriggerStallTimeout, At: base.Add(time.Duration(index/2) * time.Minute),
			Revision: int64(10 + index)}
		if _, err := database.RecordGPUFileStall(ctx, stall); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.MarkGPUFailing(ctx, blobs[0:3], "cuda:0", 100); err != nil {
		t.Fatal(err)
	}
	audit := storage.RecordAuthorizationAuditEventParams{ActorKind: "oidc_user", ActorSubjectDigest: strings.Repeat("d", 64),
		ActorRole: "admin", Action: "processing.gpu_quarantine.keep_cpu", Outcome: "succeeded", RequestID: "request-1"}
	if _, err := database.DecideGPUQuarantine(ctx, blobs[3:5], hardwarestall.DecisionKeepCPU, 200, audit); err != nil {
		t.Fatal(err)
	}
	all, next, err := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{Limit: 500})
	if err != nil || next != "" || len(all) != 9 {
		t.Fatalf("one page of all = %d, next %q, %v", len(all), next, err)
	}
	rank := map[string]int{hardwarestall.DecisionPending: 0, hardwarestall.DecisionGPUFailing: 1,
		hardwarestall.DecisionKeepCPU: 2}
	for index := 1; index < len(all); index++ {
		previous, current := all[index-1], all[index]
		ordered := rank[previous.Decision] < rank[current.Decision] ||
			rank[previous.Decision] == rank[current.Decision] && (previous.LastStalledAt.After(current.LastStalledAt) ||
				previous.LastStalledAt.Equal(current.LastStalledAt) && previous.BlobID < current.BlobID)
		if !ordered {
			t.Fatalf("entries %d and %d are out of order: %+v, %+v", index-1, index, previous, current)
		}
	}
	var walked []string
	cursor, pages := "", 0
	for {
		page, next, err := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, entry := range page {
			walked = append(walked, entry.BlobID)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if pages != 5 || len(walked) != 9 {
		t.Fatalf("pages = %d, files %d", pages, len(walked))
	}
	for index, entry := range all {
		if walked[index] != entry.BlobID {
			t.Fatalf("page walk = %v; want the one-page order", walked)
		}
	}
	for decision, want := range map[string]int{hardwarestall.DecisionPending: 4, hardwarestall.DecisionGPUFailing: 3,
		hardwarestall.DecisionKeepCPU: 2} {
		page, _, err := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{Decision: decision})
		if err != nil || len(page) != want {
			t.Fatalf("%s filter = %d, %v; want %d", decision, len(page), err, want)
		}
		for _, entry := range page {
			if entry.Decision != decision {
				t.Fatalf("%s filter listed %+v", decision, entry)
			}
		}
	}
	for _, page := range []storage.GPUQuarantinePage{{Cursor: "not-a-cursor"}, {Limit: 501},
		{Decision: hardwarestall.DecisionAllowGPU}} {
		if _, _, err := database.ListGPUQuarantine(ctx, page); !errors.Is(err, storage.ErrGPUQuarantineInvalid) {
			t.Fatalf("page %+v = %v", page, err)
		}
	}
}

// TestPostgresCoalescedStallWritesCountEveryStall: a write the writer
// coalesced from several stalls adds all of them and keeps the first
// stall's time.
func TestPostgresCoalescedStallWritesCountEveryStall(t *testing.T) {
	t.Parallel()
	database, _, blobID, _ := sceneOpenFixture(t)
	ctx := context.Background()
	first, last := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 19, 9, 5, 0, 0, time.UTC)
	stall := hardwarestall.FileStall{BlobID: blobID, Operation: hardwarestall.OperationPreview, Device: "cuda:0",
		Trigger: hardwarestall.TriggerStallTimeout, At: last, FirstAt: first, Count: 3, Revision: 10}
	if _, err := database.RecordGPUFileStall(ctx, stall); err != nil {
		t.Fatal(err)
	}
	stall.Count, stall.Revision, stall.FirstAt = 2, 20, last
	stall.At = last.Add(time.Minute)
	if _, err := database.RecordGPUFileStall(ctx, stall); err != nil {
		t.Fatal(err)
	}
	entries, _, err := database.ListGPUQuarantine(ctx, storage.GPUQuarantinePage{})
	if err != nil || len(entries) != 1 || entries[0].Stalls != 5 || !entries[0].FirstStalledAt.Equal(first) ||
		!entries[0].LastStalledAt.Equal(last.Add(time.Minute)) {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
}

// TestPostgresAStallOfARemovedFileIsGone: a stall of a blob the catalog no
// longer holds is hardwarestall.ErrFileGone, so the writer drops it.
func TestPostgresAStallOfARemovedFileIsGone(t *testing.T) {
	t.Parallel()
	database := storagetest.Open(t)
	_, err := database.RecordGPUFileStall(context.Background(), hardwarestall.FileStall{BlobID: "no-such-blob",
		Operation: hardwarestall.OperationPreview, Device: "cuda:0", At: time.Now(), Revision: 1})
	if !errors.Is(err, hardwarestall.ErrFileGone) {
		t.Fatalf("a stall of a missing blob = %v", err)
	}
}

// TestPostgresAPermanentStallRefusalIsMarked: a stall the database refuses
// for a reason retrying cannot change is hardwarestall.ErrPermanent, so the
// writer stops retrying that file.
func TestPostgresAPermanentStallRefusalIsMarked(t *testing.T) {
	t.Parallel()
	database, _, blobID, _ := sceneOpenFixture(t)
	// PostgreSQL text cannot hold a NUL byte: a data exception (22021).
	_, err := database.RecordGPUFileStall(context.Background(), hardwarestall.FileStall{BlobID: blobID,
		Operation: hardwarestall.OperationPreview, Device: "cuda:\x000", At: time.Now(), Revision: 1})
	if !errors.Is(err, hardwarestall.ErrPermanent) {
		t.Fatalf("a refused stall = %v; want ErrPermanent", err)
	}
}
