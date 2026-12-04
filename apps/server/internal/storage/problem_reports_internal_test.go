package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

// testProblemReportKey is the installation key the fixture stores; reports
// are created under it.
var testProblemReportKey = bytes.Repeat([]byte{7}, 32)

// openProblemReportFixture is a database holding testProblemReportKey.
func openProblemReportFixture(t *testing.T) *Database {
	t.Helper()
	database := openProblemReportFixtureWithoutKey(t)
	if _, err := database.sql.ExecContext(context.Background(),
		`INSERT INTO server_settings (key,value,updated_at) VALUES ($1,$2,$3)`, problemReportSecretKey,
		fmt.Sprintf("%x", testProblemReportKey), formatTime(time.Now())); err != nil {
		t.Fatal(err)
	}
	return database
}

func openProblemReportFixtureWithoutKey(t *testing.T) *Database {
	t.Helper()
	database, err := Open(context.Background(), Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func problemReportOwner(name string) string { return SubjectDigest("problem-report-owner:" + name) }

var testProblemReportLimits = ProblemReportLimits{MaxPartBytes: 3 << 20, MaxTextBytes: 1 << 20,
	MaxReportBytes: 4 << 20, MaxInFlightAll: 3, MaxStagingBytes: 16 << 20}

var testTextParts = map[string]bool{"device": true, "logs": true, "errors": true, "playback": true}

const testChunk = 4

func createParams(owner, code string, parts map[string]int64, now time.Time) CreateProblemReportParams {
	return CreateProblemReportParams{ReferenceCode: code, OwnerDigest: owner, Key: testProblemReportKey,
		Platform: "web", AppVersion: "1.0",
		Parts: parts, TextParts: testTextParts, Now: now, ReceiveWindow: 30 * time.Minute, Limits: testProblemReportLimits}
}

func createProblemReport(t *testing.T, database *Database, owner, code string, parts map[string]int64,
	now time.Time) ProblemReport {
	t.Helper()
	report, err := database.CreateProblemReport(context.Background(), createParams(owner, code, parts, now))
	if err != nil {
		t.Fatalf("create problem report %s: %v", code, err)
	}
	return report
}

// sendChunks sends value as testChunk-sized chunks.
func sendChunks(t *testing.T, database *Database, report ProblemReport, owner, part, value string, now time.Time) {
	t.Helper()
	for offset := 0; offset < len(value); offset += testChunk {
		end := min(len(value), offset+testChunk)
		if _, err := database.AppendProblemReportPart(context.Background(), report.ID, owner, part, int64(offset),
			[]byte(value[offset:end]), testChunk, now); err != nil {
			t.Fatalf("append %s@%d: %v", part, offset, err)
		}
	}
}

func finishProblemReport(t *testing.T, database *Database, report ProblemReport, owner string, now time.Time,
	content map[string]string) ProblemReport {
	t.Helper()
	ctx := context.Background()
	for name, value := range content {
		sendChunks(t, database, report, owner, name, value, now)
	}
	claim, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	stored := map[string]StoredProblemReportPart{}
	for name, value := range claim.Contents {
		stored[name] = StoredProblemReportPart{Content: value, ContentType: "application/json"}
	}
	ready, err := database.CompleteProblemReport(ctx, CompleteProblemReportParams{ID: report.ID, OwnerDigest: owner,
		ClaimToken: claim.Token, Parts: stored, SnapshotJSON: `{"sessions":[]}`, CompletedAt: now, ExpiresAt: now.Add(14 * 24 * time.Hour)})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	return ready
}

func TestProblemReportChunksAreFixedSizeRowsAndAssembledInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("a")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-AAAA-0001", map[string]int64{"logs": 10, "device": 2}, now)
	append := func(part string, offset int64, chunk string) (int64, error) {
		return database.AppendProblemReportPart(ctx, report.ID, owner, part, offset, []byte(chunk), testChunk, now)
	}
	// One-byte (or any short) chunks are refused except as a part's last.
	if _, err := append("logs", 0, "0"); !errors.Is(err, ErrProblemReportChunkSize) {
		t.Fatalf("short chunk err = %v", err)
	}
	if _, err := append("logs", 0, "01234"); !errors.Is(err, ErrProblemReportChunkSize) {
		t.Fatalf("oversized chunk err = %v", err)
	}
	if _, err := append("logs", 0, "0123"); err != nil {
		t.Fatal(err)
	}
	// The same chunk again (its answer was lost) is accepted; other bytes are not.
	if received, err := append("logs", 0, "0123"); err != nil || received != 4 {
		t.Fatalf("retry = %d, %v", received, err)
	}
	var offsetErr *ProblemReportOffsetError
	if _, err := append("logs", 0, "xxxx"); !errors.As(err, &offsetErr) || offsetErr.Received != 4 {
		t.Fatalf("changed retry err = %v", err)
	}
	if _, err := append("logs", 8, "89"); !errors.As(err, &offsetErr) {
		t.Fatalf("gap err = %v", err)
	}
	if _, err := database.AppendProblemReportPart(ctx, report.ID, problemReportOwner("b"), "logs", 4, []byte("4567"), testChunk, now); !errors.Is(err, ErrProblemReportNotFound) {
		t.Fatalf("foreign owner err = %v", err)
	}
	if _, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease); !errors.Is(err, ErrProblemReportIncomplete) {
		t.Fatalf("incomplete claim err = %v", err)
	}
	for _, chunk := range []struct {
		part   string
		offset int64
		value  string
	}{{"logs", 4, "4567"}, {"logs", 8, "89"}, {"device", 0, "{}"}} {
		if _, err := append(chunk.part, chunk.offset, chunk.value); err != nil {
			t.Fatalf("%+v: %v", chunk, err)
		}
	}
	// Every chunk is its own row: nothing stored is rewritten as a part grows.
	var rows int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM problem_report_chunks WHERE report_id=$1`, report.ID).Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("chunk rows = %d, %v", rows, err)
	}
	claim, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if err != nil || string(claim.Contents["logs"]) != "0123456789" || string(claim.Contents["device"]) != "{}" {
		t.Fatalf("claimed %q, %v", claim.Contents, err)
	}
	ready, err := database.CompleteProblemReport(ctx, CompleteProblemReportParams{ID: report.ID, OwnerDigest: owner,
		ClaimToken: claim.Token, Parts: map[string]StoredProblemReportPart{"logs": {Content: []byte(`{"entries":[]}`), ContentType: "application/json"},
			"device": {Content: []byte(`{}`), ContentType: "application/json"}},
		SnapshotJSON: `{"x":1}`, CompletedAt: now, ExpiresAt: now.Add(time.Hour)})
	// The size counts every stored byte: parts 16, snapshot 7, no description.
	if err != nil || ready.State != "ready" || ready.TotalBytes != 23 {
		t.Fatalf("ready = %+v, %v", ready, err)
	}
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM problem_report_chunks WHERE report_id=$1`, report.ID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("raw chunks kept after completion: %d", rows)
	}
}

func TestProblemReportDeclaredSizesCannotOverflow(t *testing.T) {
	t.Parallel()
	database := openProblemReportFixture(t)
	params := createParams(problemReportOwner("a"), "VLV-OVER-0001",
		map[string]int64{"logs": math.MaxInt64, "errors": math.MaxInt64}, time.Now())
	if _, err := database.CreateProblemReport(context.Background(), params); !errors.Is(err, ErrProblemReportInvalid) {
		t.Fatalf("overflowing sizes accepted: %v", err)
	}
	params.Parts = map[string]int64{"logs": 1 << 20, "errors": 1}
	if _, err := database.CreateProblemReport(context.Background(), params); !errors.Is(err, ErrProblemReportInvalid) {
		t.Fatalf("text over 1 MiB accepted: %v", err)
	}
}

func TestProblemReportFinishIsClaimedOnceAndRetriedFinishGetsTheReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("a")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-CLAM-0001", map[string]int64{"logs": 2}, now)
	sendChunks(t, database, report, owner, "logs", "{}", now)
	var wins, finishing int
	var token string
	var mu sync.Mutex
	var group sync.WaitGroup
	for range 4 {
		group.Add(1)
		go func() {
			defer group.Done()
			claim, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
				token = claim.Token
			case errors.Is(err, ErrProblemReportFinishing):
				finishing++
			default:
				t.Errorf("claim err = %v", err)
			}
		}()
	}
	group.Wait()
	if wins != 1 || finishing != 3 {
		t.Fatalf("claims: %d won, %d refused", wins, finishing)
	}
	if _, err := database.CompleteProblemReport(ctx, CompleteProblemReportParams{ID: report.ID, OwnerDigest: owner,
		ClaimToken: token, Parts: map[string]StoredProblemReportPart{"logs": {Content: []byte("{}")}}, CompletedAt: now,
		ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	again, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if !errors.Is(err, ErrProblemReportReady) || again.Report.ReferenceCode != "VLV-CLAM-0001" {
		t.Fatalf("retried finish = %+v, %v", again, err)
	}
}

func TestProblemReportDeadlineIsEnforcedOnAppendAndFinish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("a")
	start := time.Now()
	late := start.Add(31 * time.Minute)
	report := createProblemReport(t, database, owner, "VLV-LATE-0001", map[string]int64{"logs": 8}, start)
	sendChunks(t, database, report, owner, "logs", "0123", start)
	if _, err := database.AppendProblemReportPart(ctx, report.ID, owner, "logs", 4, []byte("4567"), testChunk, late); !errors.Is(err, ErrProblemReportExpired) {
		t.Fatalf("late append err = %v", err)
	}
	// The expired upload is gone, with its bytes.
	if _, err := database.GetProblemReport(ctx, report.ID); !errors.Is(err, ErrProblemReportNotFound) {
		t.Fatalf("expired upload kept: %v", err)
	}
	var chunks int
	_ = database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM problem_report_chunks WHERE report_id=$1`, report.ID).Scan(&chunks)
	if chunks != 0 {
		t.Fatalf("expired upload left %d chunks", chunks)
	}
	second := createProblemReport(t, database, owner, "VLV-LATE-0002", map[string]int64{"logs": 2}, start)
	sendChunks(t, database, second, owner, "logs", "{}", start)
	if _, err := database.ClaimProblemReport(ctx, second.ID, owner, late, ProblemReportClaimLease); !errors.Is(err, ErrProblemReportExpired) {
		t.Fatalf("late finish err = %v", err)
	}
}

func TestProblemReportCreationReplacesTheAccountsUploadAndBoundsTheServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	now := time.Now()
	first := createProblemReport(t, database, problemReportOwner("a"), "VLV-BBBB-0001", map[string]int64{"logs": 1}, now)
	// Sending again (an answer lost) replaces the account's unfinished upload.
	createProblemReport(t, database, problemReportOwner("a"), "VLV-BBBB-0002", map[string]int64{"logs": 1}, now)
	if _, err := database.GetProblemReport(ctx, first.ID); !errors.Is(err, ErrProblemReportNotFound) {
		t.Fatalf("replaced upload kept: %v", err)
	}
	createProblemReport(t, database, problemReportOwner("b"), "VLV-BBBB-0003", map[string]int64{"logs": 1}, now)
	createProblemReport(t, database, problemReportOwner("c"), "VLV-BBBB-0004", map[string]int64{"logs": 1}, now)
	if _, err := database.CreateProblemReport(ctx, createParams(problemReportOwner("d"), "VLV-BBBB-0005",
		map[string]int64{"logs": 1}, now)); !errors.Is(err, ErrProblemReportServerBusy) {
		t.Fatalf("fourth in flight on the server: %v", err)
	}
	// Uploads past their deadline stop counting.
	later := now.Add(31 * time.Minute)
	createProblemReport(t, database, problemReportOwner("d"), "VLV-BBBB-0006", map[string]int64{"logs": 1}, later)
	// The server's staged bytes are bounded too.
	params := createParams(problemReportOwner("e"), "VLV-BBBB-0007", map[string]int64{"screenshot": 3 << 20}, later)
	params.Limits.MaxStagingBytes = 2 << 20
	if _, err := database.CreateProblemReport(ctx, params); !errors.Is(err, ErrProblemReportServerBusy) {
		t.Fatalf("staging bound not applied: %v", err)
	}
	// An account whose report is being finished cannot start another.
	finishing := createProblemReport(t, database, problemReportOwner("f"), "VLV-BBBB-0008", map[string]int64{"logs": 1}, later.Add(31*time.Minute))
	sendChunks(t, database, finishing, problemReportOwner("f"), "logs", "x", later.Add(31*time.Minute))
	if _, err := database.ClaimProblemReport(ctx, finishing.ID, problemReportOwner("f"), later.Add(31*time.Minute), ProblemReportClaimLease); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateProblemReport(ctx, createParams(problemReportOwner("f"), "VLV-BBBB-0009",
		map[string]int64{"logs": 1}, later.Add(31*time.Minute))); !errors.Is(err, ErrProblemReportBusy) {
		t.Fatalf("create while finishing: %v", err)
	}
	if _, err := database.CreateProblemReport(ctx, createParams(problemReportOwner("g"), "VLV-BBBB-0008",
		map[string]int64{"logs": 1}, later.Add(31*time.Minute))); !IsProblemReportCodeTaken(err) {
		t.Fatalf("duplicate reference code err = %v", err)
	}
}

func TestProblemReportOwnersSeeAndDeleteOnlyTheirOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	now := time.Now()
	mine := finishProblemReport(t, database, createProblemReport(t, database, problemReportOwner("a"), "VLV-CCCC-0001",
		map[string]int64{"logs": 2}, now), problemReportOwner("a"), now, map[string]string{"logs": "{}"})
	finishProblemReport(t, database, createProblemReport(t, database, problemReportOwner("b"), "VLV-CCCC-0002",
		map[string]int64{"logs": 2}, now), problemReportOwner("b"), now, map[string]string{"logs": "{}"})
	own, err := database.ListOwnProblemReports(ctx, problemReportOwner("a"))
	if err != nil || len(own) != 1 || own[0].ReferenceCode != mine.ReferenceCode {
		t.Fatalf("own = %+v, %v", own, err)
	}
	if err := database.DeleteOwnProblemReport(ctx, problemReportOwner("a"), "VLV-CCCC-0002"); !errors.Is(err, ErrProblemReportNotFound) {
		t.Fatalf("deleting another account's report: %v", err)
	}
	if err := database.DeleteOwnProblemReport(ctx, problemReportOwner("a"), mine.ReferenceCode); err != nil {
		t.Fatal(err)
	}
	var parts int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM problem_report_parts WHERE report_id=$1`, mine.ID).Scan(&parts); err != nil || parts != 0 {
		t.Fatalf("deleted report left %d parts (%v)", parts, err)
	}
	all, err := database.ListProblemReports(ctx, nil, ProblemReportMaxListLimit+1)
	if err != nil || len(all) != 1 {
		t.Fatalf("admin list with the lookahead row = %d, %v", len(all), err)
	}
	if _, err := database.ListProblemReports(ctx, nil, ProblemReportMaxListLimit+2); !errors.Is(err, ErrProblemReportInvalid) {
		t.Fatalf("oversized list accepted: %v", err)
	}
}

func TestProblemReportQuotasCountEverythingStoredAndBoundTheServer(t *testing.T) {
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("a")
	start := time.Now()
	var codes []string
	for index := range 7 {
		at := start.Add(time.Duration(index) * time.Minute)
		code := fmt.Sprintf("VLV-DDDD-%04d", index)
		params := createParams(owner, code, map[string]int64{"logs": 4}, at)
		params.Description = "1234567890"
		report, err := database.CreateProblemReport(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		finishProblemReport(t, database, report, owner, at, map[string]string{"logs": "abcd"})
		codes = append(codes, code)
	}
	settings := DefaultProblemReportSettings()
	settings.MaxReportsPerAccount = 5
	removed, err := database.EnforceProblemReportQuotas(ctx, owner, settings, 40<<20)
	if err != nil || removed != 2 {
		t.Fatalf("removed %d, %v", removed, err)
	}
	// Each report stores 4 part bytes + 10 description + 15 snapshot = 29.
	own, _ := database.ListOwnProblemReports(ctx, owner)
	if len(own) != 5 || own[0].TotalBytes != 29 || own[0].ReferenceCode != codes[6] {
		t.Fatalf("kept %+v", own)
	}
	if removed, err := database.EnforceProblemReportQuotas(ctx, owner, settings, 3*29); err != nil || removed != 2 {
		t.Fatalf("byte quota removed %d, %v", removed, err)
	}
	maxProblemReportsTotal = 2
	t.Cleanup(func() { maxProblemReportsTotal = ProblemReportMaxReportsTotal })
	if removed, err := database.EnforceProblemReportQuotas(ctx, owner, DefaultProblemReportSettings(), 40<<20); err != nil || removed != 1 {
		t.Fatalf("server count bound removed %d, %v", removed, err)
	}
}

func TestPruneProblemReportsRemovesExpiredAbandonedAndFailedReports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	now := time.Now()
	old := now.Add(-30 * 24 * time.Hour)
	expired := finishProblemReport(t, database, createProblemReport(t, database, problemReportOwner("a"), "VLV-EEEE-0001",
		map[string]int64{"logs": 2}, old), problemReportOwner("a"), old, map[string]string{"logs": "{}"})
	kept := finishProblemReport(t, database, createProblemReport(t, database, problemReportOwner("b"), "VLV-EEEE-0002",
		map[string]int64{"logs": 2}, now), problemReportOwner("b"), now, map[string]string{"logs": "{}"})
	abandoned := createProblemReport(t, database, problemReportOwner("c"), "VLV-EEEE-0003", map[string]int64{"logs": 8}, now.Add(-31*time.Minute))
	sendChunks(t, database, abandoned, problemReportOwner("c"), "logs", "0123", now.Add(-31*time.Minute))
	stuck := createProblemReport(t, database, problemReportOwner("e"), "VLV-EEEE-0005", map[string]int64{"logs": 1}, now.Add(-31*time.Minute))
	sendChunks(t, database, stuck, problemReportOwner("e"), "logs", "x", now.Add(-31*time.Minute))
	if _, err := database.ClaimProblemReport(ctx, stuck.ID, problemReportOwner("e"), now.Add(-31*time.Minute), ProblemReportClaimLease); err != nil {
		t.Fatal(err)
	}
	failed := createProblemReport(t, database, problemReportOwner("d"), "VLV-EEEE-0004", map[string]int64{"logs": 2}, now.Add(-3*24*time.Hour))
	sendChunks(t, database, failed, problemReportOwner("d"), "logs", "{}", now.Add(-3*24*time.Hour))
	failing, err := database.ClaimProblemReport(ctx, failed.ID, problemReportOwner("d"), now.Add(-3*24*time.Hour), ProblemReportClaimLease)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.FailProblemReport(ctx, failed.ID, problemReportOwner("d"), failing.Token, "invalid_part", now.Add(-3*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	deleted, err := database.PruneProblemReports(ctx, now, now.Add(-24*time.Hour))
	if err != nil || deleted != 4 {
		t.Fatalf("pruned %d, %v", deleted, err)
	}
	for _, gone := range []string{expired.ID, abandoned.ID, stuck.ID, failed.ID} {
		if _, err := database.GetProblemReport(ctx, gone); !errors.Is(err, ErrProblemReportNotFound) {
			t.Errorf("%s survived the sweep", gone)
		}
	}
	var chunks int
	_ = database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM problem_report_chunks`).Scan(&chunks)
	if chunks != 0 {
		t.Errorf("the sweep left %d raw chunks", chunks)
	}
	if _, err := database.GetProblemReport(ctx, kept.ID); err != nil {
		t.Errorf("a current report was pruned: %v", err)
	}
}

func TestProblemReportSettingsDefaultAndBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	settings, err := database.ProblemReportSettings(ctx)
	if err != nil || settings != DefaultProblemReportSettings() || !settings.Enabled || settings.RetentionDays != 14 {
		t.Fatalf("defaults = %+v, %v", settings, err)
	}
	settings.RetentionDays = 91
	if err := database.SetProblemReportSettings(ctx, settings); !errors.Is(err, ErrProblemReportInvalid) {
		t.Fatalf("91 days err = %v", err)
	}
	settings.RetentionDays, settings.Enabled = 1, false
	if err := database.SetProblemReportSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if read, _ := database.ProblemReportSettings(ctx); read.Enabled || read.RetentionDays != 1 {
		t.Fatalf("read back %+v", read)
	}
}

func TestInstallationBackupsLeaveProblemReportsOut(t *testing.T) {
	t.Parallel()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("backup")
	createProblemReport(t, database, owner, "VLV-BBBB-0100", map[string]int64{"logs": 4}, time.Now())
	snapshot, err := database.ExportInstallationDatabase(context.Background())
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	for _, table := range snapshot.Tables {
		if strings.HasPrefix(table.Name, "problem_report") {
			t.Fatalf("installation backup carries %s, so a restore could bring back a deleted report", table.Name)
		}
	}
}

func TestProblemReportSecretIsMadeOnceAndKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixtureWithoutKey(t)
	first, err := database.ProblemReportSecret(ctx, true)
	if err != nil || len(first) != 32 {
		t.Fatalf("secret = %x, %v", first, err)
	}
	second, err := database.ProblemReportSecret(ctx, true)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatalf("secret changed: %x then %x (%v)", first, second, err)
	}
}

func TestSnapshotJobQueueReadsThePolicy(t *testing.T) {
	t.Parallel()
	database := openProblemReportFixture(t)
	snapshot, err := database.SnapshotJobQueue(context.Background(), time.Now().Add(-time.Hour))
	if err != nil || snapshot.Policy.Mode == "" {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
}

func TestProblemReportFinishLeaseIsFencedAndTakenOverOnceItRunsOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("lease")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-LEAS-0001", map[string]int64{"logs": 2}, now)
	sendChunks(t, database, report, owner, "logs", "{}", now)
	crashed, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if err != nil {
		t.Fatal(err)
	}
	// While the lease holds, another finish waits.
	if _, err := database.ClaimProblemReport(ctx, report.ID, owner, now.Add(time.Minute), ProblemReportClaimLease); !errors.Is(err, ErrProblemReportFinishing) {
		t.Fatalf("claim inside the lease: %v", err)
	}
	// Once it has run out, the next finish continues with the same bytes.
	later := now.Add(ProblemReportClaimLease + time.Second)
	retry, err := database.ClaimProblemReport(ctx, report.ID, owner, later, ProblemReportClaimLease)
	if err != nil || string(retry.Contents["logs"]) != "{}" || retry.Token == crashed.Token {
		t.Fatalf("takeover = %+v, %v", retry, err)
	}
	complete := func(token string) error {
		_, err := database.CompleteProblemReport(ctx, CompleteProblemReportParams{ID: report.ID, OwnerDigest: owner,
			ClaimToken: token, Parts: map[string]StoredProblemReportPart{"logs": {Content: []byte("{}")}},
			CompletedAt: later, ExpiresAt: later.Add(time.Hour)})
		return err
	}
	// The stalled finish waking up writes nothing: it no longer holds the claim.
	if err := complete(crashed.Token); !errors.Is(err, ErrProblemReportClaimLost) {
		t.Fatalf("fenced-off completion: %v", err)
	}
	if err := database.FailProblemReport(ctx, report.ID, owner, crashed.Token, "internal_error", later); !errors.Is(err, ErrProblemReportNotReceiving) {
		t.Fatalf("fenced-off failure: %v", err)
	}
	if err := complete(retry.Token); err != nil {
		t.Fatal(err)
	}
}

func TestAbandonedProblemReportClaimsAreRecoveredAndNeverBlockTheAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("abandoned")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-ABND-0001", map[string]int64{"logs": 2}, now)
	sendChunks(t, database, report, owner, "logs", "{}", now)
	if _, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease); err != nil {
		t.Fatal(err)
	}
	later := now.Add(ProblemReportClaimLease + time.Second)
	// A new send from the account is not held up by the crashed finish.
	if _, err := database.CreateProblemReport(ctx, createParams(owner, "VLV-ABND-0002", map[string]int64{"logs": 1}, later)); err != nil {
		t.Fatalf("create after an abandoned claim: %v", err)
	}
	second := createProblemReport(t, database, problemReportOwner("abandoned-2"), "VLV-ABND-0003", map[string]int64{"logs": 2}, now)
	sendChunks(t, database, second, problemReportOwner("abandoned-2"), "logs", "{}", now)
	if _, err := database.ClaimProblemReport(ctx, second.ID, problemReportOwner("abandoned-2"), now, ProblemReportClaimLease); err != nil {
		t.Fatal(err)
	}
	// Startup (and each sweep) returns it to receiving, chunks and all.
	if recovered, err := database.RecoverProblemReportClaims(ctx, now); err != nil || recovered != 0 {
		t.Fatalf("recovered a live claim: %d, %v", recovered, err)
	}
	if recovered, err := database.RecoverProblemReportClaims(ctx, later); err != nil || recovered != 1 {
		t.Fatalf("recovered %d, %v", recovered, err)
	}
	if got, _ := database.GetProblemReport(ctx, second.ID); got.State != "receiving" {
		t.Fatalf("state after recovery = %q", got.State)
	}
	if claim, err := database.ClaimProblemReport(ctx, second.ID, problemReportOwner("abandoned-2"), later, ProblemReportClaimLease); err != nil || string(claim.Contents["logs"]) != "{}" {
		t.Fatalf("claim after recovery = %+v, %v", claim, err)
	}
}

func TestReleasedProblemReportClaimCanBeFinishedAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("release")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-RELS-0001", map[string]int64{"logs": 2}, now)
	sendChunks(t, database, report, owner, "logs", "{}", now)
	claim, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.ReleaseProblemReportClaim(ctx, report.ID, owner, "not-the-holder"); !errors.Is(err, ErrProblemReportNotReceiving) {
		t.Fatalf("release by another: %v", err)
	}
	if err := database.ReleaseProblemReportClaim(ctx, report.ID, owner, claim.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease); err != nil {
		t.Fatalf("claim after release: %v", err)
	}
}

func TestAFailedProblemReportUploadAnswersFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("failed")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-FAIL-0001", map[string]int64{"logs": 8}, now)
	sendChunks(t, database, report, owner, "logs", "01234567", now)
	claim, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.FailProblemReport(ctx, report.ID, owner, claim.Token, "no_valid_parts", now); err != nil {
		t.Fatal(err)
	}
	if _, err := database.AppendProblemReportPart(ctx, report.ID, owner, "logs", 4, []byte("4567"), testChunk, now); !errors.Is(err, ErrProblemReportFailed) {
		t.Fatalf("append to a failed upload: %v", err)
	}
	if _, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease); !errors.Is(err, ErrProblemReportFailed) {
		t.Fatalf("finish of a failed upload: %v", err)
	}
}

func TestProblemReportKeyIsNeverMadeByAReadOrBesideExistingReports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixtureWithoutKey(t)
	if _, err := database.ProblemReportSecret(ctx, false); !errors.Is(err, ErrProblemReportKeyNotMade) {
		t.Fatalf("read without a key: %v", err)
	}
	if _, found, _ := database.ServerSetting(ctx, problemReportSecretKey); found {
		t.Fatal("a read made the key, which a restore would then refuse")
	}
	key, err := database.ProblemReportSecret(ctx, true)
	if err != nil || len(key) != 32 {
		t.Fatalf("first write = %x, %v", key, err)
	}
	params := createParams(problemReportOwner("keyed"), "VLV-KEYS-0001", map[string]int64{"logs": 2}, time.Now())
	params.Key = key
	if _, err := database.CreateProblemReport(ctx, params); err != nil {
		t.Fatal(err)
	}
	// The key goes missing while a report exists: no silent replacement.
	if _, err := database.sql.ExecContext(ctx, `DELETE FROM server_settings WHERE key=$1`, problemReportSecretKey); err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{true, false} {
		if _, err := database.ProblemReportSecret(ctx, create); !errors.Is(err, ErrProblemReportKeyMissing) {
			t.Fatalf("key read (create %v) beside existing reports: %v", create, err)
		}
	}
	if _, found, _ := database.ServerSetting(ctx, problemReportSecretKey); found {
		t.Fatal("a replacement key was stored")
	}
}

func TestProblemReportPagesContinueAfterTheCursorsReportIsDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("pages")
	start := time.Now()
	var reports []ProblemReport
	for index := range 3 {
		at := start.Add(time.Duration(index) * time.Minute)
		reports = append(reports, finishProblemReport(t, database, createProblemReport(t, database, owner,
			fmt.Sprintf("VLV-PAGE-%04d", index), map[string]int64{"logs": 2}, at), owner, at, map[string]string{"logs": "{}"}))
	}
	first, err := database.ListProblemReports(ctx, nil, 1)
	if err != nil || len(first) != 1 || first[0].ID != reports[2].ID {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	cursor := &ProblemReportCursor{CreatedUnixNano: first[0].CreatedAt.UnixNano(), ID: first[0].ID}
	if err := database.DeleteProblemReport(ctx, first[0].ID); err != nil {
		t.Fatal(err)
	}
	next, err := database.ListProblemReports(ctx, cursor, 5)
	if err != nil || len(next) != 2 || next[0].ID != reports[1].ID {
		t.Fatalf("page after a deleted cursor = %d reports, %v", len(next), err)
	}
}

// A report is stored only under the key its owner was made from: one made
// from a key a restore has since replaced writes nothing.
func TestProblemReportCreateRefusesAnOwnerFromAReplacedKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	params := createParams(problemReportOwner("stale"), "VLV-STAL-0001", map[string]int64{"logs": 2}, time.Now())
	params.Key = bytes.Repeat([]byte{9}, 32)
	if _, err := database.CreateProblemReport(ctx, params); !errors.Is(err, ErrProblemReportKeyChanged) {
		t.Fatalf("create under a replaced key: %v", err)
	}
	if usage, _ := database.ProblemReportUsage(ctx); usage.Reports != 0 {
		t.Fatalf("stored %d reports", usage.Reports)
	}
}

// A finish that outlived its lease learns what the report is now: the
// receipt once another finish received it, a retryable claim loss while it is
// being received again.
func TestAFinishThatLostItsLeaseIsToldWhatTheReportIsNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("outlived")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-LOST-0001", map[string]int64{"logs": 2}, now)
	sendChunks(t, database, report, owner, "logs", "{}", now)
	slow, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(ProblemReportClaimLease + time.Second)
	if _, err := database.RecoverProblemReportClaims(ctx, later); err != nil {
		t.Fatal(err)
	}
	complete := func(token string) (ProblemReport, error) {
		return database.CompleteProblemReport(ctx, CompleteProblemReportParams{ID: report.ID, OwnerDigest: owner,
			ClaimToken: token, Parts: map[string]StoredProblemReportPart{"logs": {Content: []byte("{}")}},
			CompletedAt: later, ExpiresAt: later.Add(time.Hour)})
	}
	if _, err := complete(slow.Token); !errors.Is(err, ErrProblemReportClaimLost) {
		t.Fatalf("completion after the claim went back to receiving: %v", err)
	}
	fresh, err := database.ClaimProblemReport(ctx, report.ID, owner, later, ProblemReportClaimLease)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := complete(fresh.Token); err != nil {
		t.Fatal(err)
	}
	if receipt, err := complete(slow.Token); !errors.Is(err, ErrProblemReportReady) || receipt.ReferenceCode != "VLV-LOST-0001" {
		t.Fatalf("completion after another finish received it: %+v, %v", receipt, err)
	}
}

// Creating the key and creating a report are serialized with a restore's
// choice of key, so a report is never stored under a key a restore replaced.
func TestProblemReportKeyChoiceAndCreationAreSerialized(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openProblemReportFixture(t)
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockProblemReportKey(ctx, tx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := database.CreateProblemReport(ctx, createParams(problemReportOwner("racing"), "VLV-RACE-0001",
			map[string]int64{"logs": 2}, time.Now()))
		done <- err
	}()
	// The holder (a restore) replaces the key while the create waits.
	if _, err := tx.ExecContext(ctx, `UPDATE server_settings SET value=$1 WHERE key=$2`,
		fmt.Sprintf("%x", bytes.Repeat([]byte{3}, 32)), problemReportSecretKey); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("create ran while the key lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrProblemReportKeyChanged) {
		t.Fatalf("create after the key changed: %v", err)
	}
}

// A database migrated at an earlier state of this migration (without the
// lease columns) gains them.
func TestProblemReportLeaseColumnsAreAddedToAnEarlierSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testDSN(t)
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`ALTER TABLE problem_reports DROP COLUMN claim_token`,
		`ALTER TABLE problem_reports DROP COLUMN claim_until_unix_nano`,
		`DELETE FROM schema_migrations WHERE version >= 20261120090100`,
	} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_ = database.Close()
	reopened, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	var columns int
	if err := reopened.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns
		WHERE table_name='problem_reports' AND column_name IN ('claim_token','claim_until_unix_nano')`).Scan(&columns); err != nil || columns != 2 {
		t.Fatalf("lease columns = %d, %v", columns, err)
	}
}

// A finish and a delete of the same report never deadlock: both lock the
// report before its parts. The delete holds the report while the finish
// completes; the finish then finds it gone.
func TestFinishingAndDeletingAReportNeverDeadlock(t *testing.T) {
	ctx := context.Background()
	database := openProblemReportFixture(t)
	owner := problemReportOwner("deadlock")
	now := time.Now()
	report := createProblemReport(t, database, owner, "VLV-DEAD-0001", map[string]int64{"logs": 2, "device": 2}, now)
	sendChunks(t, database, report, owner, "logs", "{}", now)
	sendChunks(t, database, report, owner, "device", "{}", now)
	claim, err := database.ClaimProblemReport(ctx, report.ID, owner, now, ProblemReportClaimLease)
	if err != nil {
		t.Fatal(err)
	}
	deleting, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deleting.Rollback() }()
	if _, err := deleting.ExecContext(ctx, `SELECT 1 FROM problem_reports WHERE id=$1 FOR UPDATE`, report.ID); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := database.CompleteProblemReport(ctx, CompleteProblemReportParams{ID: report.ID, OwnerDigest: owner,
			ClaimToken: claim.Token, Parts: map[string]StoredProblemReportPart{"logs": {Content: []byte("{}")},
				"device": {Content: []byte("{}")}}, CompletedAt: now, ExpiresAt: now.Add(time.Hour)})
		finished <- err
	}()
	// Let the finish reach its locks, then delete (which cascades to the parts).
	time.Sleep(300 * time.Millisecond)
	if _, err := deleting.ExecContext(ctx, `DELETE FROM problem_reports WHERE id=$1`, report.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := deleting.Commit(); err != nil {
		t.Fatalf("commit delete: %v", err)
	}
	if err := <-finished; !errors.Is(err, ErrProblemReportNotFound) {
		t.Fatalf("finish after the delete: %v", err)
	}
}
