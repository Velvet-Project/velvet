package storage_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func openGrantDatabase(t *testing.T) *storage.Database {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func TestOfflineGrantsRecordReplaceRevokeAndExpire(t *testing.T) {
	t.Parallel()
	assertOfflineGrantLifecycle(t, storagetest.Open(t))
}

func TestOfflineGrantRevocationsStayBounded(t *testing.T) {
	t.Parallel()
	assertOfflineGrantRevocationsStayBounded(t, storagetest.Open(t))
}

func TestConcurrentOfflineGrantIssueKeepsOneGrantAndTheInstallationLimit(t *testing.T) {
	t.Parallel()
	assertConcurrentOfflineGrantIssue(t, storagetest.Open(t))
}

func grantInstallationID(n int) string { return fmt.Sprintf("0e0e0e0e-0000-4000-8000-%012d", n) }

type grantFixture struct {
	t        *testing.T
	database *storage.Database
	library  string
	now      time.Time
}

func newGrantFixture(t *testing.T, database *storage.Database) grantFixture {
	t.Helper()
	library, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: "Offline grants " + t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	return grantFixture{t: t, database: database, library: library.ID, now: time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)}
}

func (f grantFixture) grant(account, installation, rendition string, expires time.Duration) storage.OfflineGrant {
	return storage.OfflineGrant{Environment: "production", AccountID: account, InstallationID: installation,
		LibraryID: f.library, SceneID: "scene-a", RenditionID: rendition, ContentSHA256: strings.Repeat("c", 64),
		IssuedAt: f.now, ExpiresAt: f.now.Add(expires)}
}

func (f grantFixture) record(value storage.OfflineGrant, at time.Time) string {
	f.t.Helper()
	id, err := f.database.RecordOfflineGrant(context.Background(), value, at)
	if err != nil {
		f.t.Fatalf("record grant: %v", err)
	}
	return id
}

func (f grantFixture) lookup(account, installation string, at time.Time, ids ...string) map[string]storage.OfflineGrant {
	f.t.Helper()
	found, err := f.database.OfflineGrants(context.Background(), "production", account, installation, ids, at)
	if err != nil {
		f.t.Fatal(err)
	}
	result := map[string]storage.OfflineGrant{}
	for _, item := range found {
		result[item.ID] = item
	}
	return result
}

func (f grantFixture) revoke(revocation storage.OfflineGrantRevocation, at time.Time) int64 {
	f.t.Helper()
	revocation.Environment = "production"
	revoked, err := f.database.RevokeOfflineGrants(context.Background(), revocation, at)
	if err != nil {
		f.t.Fatal(err)
	}
	return revoked
}

func assertOfflineGrantLifecycle(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	f := newGrantFixture(t, database)
	account, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	installation := "11111111-1111-4111-8111-111111111111"
	now := f.now

	first := f.record(f.grant(account, installation, "rendition-a", time.Hour), now)
	second := f.record(f.grant(account, installation, "rendition-b", time.Hour), now)
	unknown := "00000000-0000-4000-8000-000000000099"
	found := f.lookup(account, installation, now, first, second, unknown)
	if len(found) != 2 || !found[first].ExpiresAt.Equal(now.Add(time.Hour)) || !found[first].RevokedAt.IsZero() ||
		found[first].LibraryID != f.library || found[second].RenditionID != "rendition-b" {
		t.Fatalf("recorded grants: %#v", found)
	}
	// Another account, installation or environment sees nothing.
	if len(f.lookup(other, installation, now, first)) != 0 || len(f.lookup(account, "22222222-2222-4222-8222-222222222222", now, first)) != 0 {
		t.Fatal("a grant leaked to another account or installation")
	}
	if demo, err := database.OfflineGrants(ctx, "demo", account, installation, []string{first}, now); err != nil || len(demo) != 0 {
		t.Fatalf("a grant leaked to the demo environment: %v %v", demo, err)
	}

	// A refresh replaces the grant for the same rendition.
	third := f.record(f.grant(account, installation, "rendition-a", 2*time.Hour), now.Add(time.Second))
	if found := f.lookup(account, installation, now, first, third); len(found) != 1 || found[third].ID == "" {
		t.Fatalf("refresh kept the replaced grant: %#v", found)
	}

	// Another account cannot revoke it; this account revokes the listed grant only.
	if revoked := f.revoke(storage.OfflineGrantRevocation{AccountID: other, InstallationID: installation, GrantIDs: []string{third}}, now); revoked != 0 {
		t.Fatalf("another account revoked a grant: %d", revoked)
	}
	if revoked := f.revoke(storage.OfflineGrantRevocation{AccountID: account, InstallationID: installation, GrantIDs: []string{third}}, now); revoked != 1 {
		t.Fatalf("revoke listed grant: %d", revoked)
	}
	found = f.lookup(account, installation, now, second, third, first)
	if found[third].RevokedAt.IsZero() || !found[second].RevokedAt.IsZero() || found[first].RevokedAt.IsZero() {
		t.Fatalf("revocation state (an earlier grant for the rendition reads revoked too): %#v", found)
	}
	// A new grant for the rendition is not revoked, even issued in the same instant.
	fourth := f.record(f.grant(account, installation, "rendition-a", time.Hour), now)
	if found := f.lookup(account, installation, now, third, fourth); len(found) != 2 || found[third].RevokedAt.IsZero() || !found[fourth].RevokedAt.IsZero() {
		t.Fatalf("refresh after revocation: %#v", found)
	}

	// Whole-installation and whole-account revocation.
	secondInstallation := "33333333-3333-4333-8333-333333333333"
	fifth := f.record(f.grant(account, secondInstallation, "rendition-a", time.Hour), now)
	if revoked := f.revoke(storage.OfflineGrantRevocation{AccountID: account, InstallationID: secondInstallation}, now); revoked != 1 {
		t.Fatalf("revoke installation: %d", revoked)
	}
	if found := f.lookup(account, secondInstallation, now, fifth); found[fifth].RevokedAt.IsZero() {
		t.Fatalf("installation revocation not reported: %#v", found)
	}
	if revoked := f.revoke(storage.OfflineGrantRevocation{AccountID: account}, now); revoked != 2 {
		t.Fatalf("revoke account (grants for renditions a and b were live): %d", revoked)
	}
	if _, err := database.RevokeOfflineGrants(ctx, storage.OfflineGrantRevocation{Environment: "production", AccountID: account, GrantIDs: []string{fourth}}, now); !errors.Is(err, storage.ErrInvalidOfflineGrant) {
		t.Fatalf("listed grants without an installation were accepted: %v", err)
	}

	// Expired grants and revocation records are purged on the account's next write.
	later := now.Add(3 * time.Hour)
	f.revoke(storage.OfflineGrantRevocation{AccountID: account}, later)
	if found := f.lookup(account, installation, later, second, third, fourth); len(found) != 0 {
		t.Fatalf("expired grants or revocations were kept: %#v", found)
	}

	// At most MaxOfflineGrantInstallations installations hold grants; a known one can still refresh.
	limitAccount := strings.Repeat("d", 64)
	for index := 0; index < storage.MaxOfflineGrantInstallations; index++ {
		f.record(f.grant(limitAccount, grantInstallationID(500+index), "rendition-a", time.Hour), now)
	}
	if _, err := database.RecordOfflineGrant(ctx, f.grant(limitAccount, grantInstallationID(600), "rendition-a", time.Hour), now); !errors.Is(err, storage.ErrOfflineGrantInstallationLimit) {
		t.Fatalf("a seventeenth installation was accepted: %v", err)
	}
	f.record(f.grant(limitAccount, grantInstallationID(500), "rendition-b", time.Hour), now)
	// A revoked installation keeps its slot until its revocation expires.
	f.revoke(storage.OfflineGrantRevocation{AccountID: limitAccount, InstallationID: grantInstallationID(501)}, now)
	if _, err := database.RecordOfflineGrant(ctx, f.grant(limitAccount, grantInstallationID(600), "rendition-a", time.Hour), now); !errors.Is(err, storage.ErrOfflineGrantInstallationLimit) {
		t.Fatalf("a revoked installation freed its slot before expiry: %v", err)
	}

	// Invalid records are refused.
	invalid := f.grant(account, installation, "rendition-a", time.Hour)
	invalid.InstallationID = "AAAAAAAA-1111-4111-8111-111111111111"
	if _, err := database.RecordOfflineGrant(ctx, invalid, now); !errors.Is(err, storage.ErrInvalidOfflineGrant) {
		t.Fatalf("an uppercase installation id was accepted: %v", err)
	}
	if _, err := database.RecordOfflineGrant(ctx, f.grant(account, installation, "rendition-a", time.Hour), now.Add(2*time.Hour)); !errors.Is(err, storage.ErrInvalidOfflineGrant) {
		t.Fatalf("an expired grant was recorded: %v", err)
	}
	withID := f.grant(account, installation, "rendition-a", time.Hour)
	withID.ID = "00000000-0000-4000-8000-000000000001"
	if _, err := database.RecordOfflineGrant(ctx, withID, now); !errors.Is(err, storage.ErrInvalidOfflineGrant) {
		t.Fatalf("a caller-chosen grant id was accepted: %v", err)
	}
}

// Repeated issue and revoke keeps at most one grant row and one
// revocation record per installation and rendition, and every revoked id
// still answers as revoked.
func assertOfflineGrantRevocationsStayBounded(t *testing.T, database *storage.Database) {
	t.Helper()
	f := newGrantFixture(t, database)
	account, installation := strings.Repeat("e", 64), grantInstallationID(1)
	var revoked []string
	for cycle := 0; cycle < 40; cycle++ {
		at := f.now.Add(time.Duration(cycle) * time.Millisecond)
		id := f.record(f.grant(account, installation, "rendition-a", time.Hour), at)
		if f.revoke(storage.OfflineGrantRevocation{AccountID: account, InstallationID: installation, GrantIDs: []string{id}}, at) != 1 {
			t.Fatal("revocation did not apply")
		}
		revoked = append(revoked, id)
	}
	live := f.record(f.grant(account, installation, "rendition-a", time.Hour), f.now)
	found := f.lookup(account, installation, f.now, append(revoked, live)...)
	for _, id := range revoked {
		if found[id].RevokedAt.IsZero() {
			t.Fatalf("revoked grant %s no longer reads revoked", id)
		}
	}
	if !found[live].RevokedAt.IsZero() || found[live].LibraryID == "" {
		t.Fatalf("the live grant reads revoked: %#v", found[live])
	}
	grants, revocations := database.OfflineGrantRowCounts(t, account)
	if grants != 1 || revocations != 1 {
		t.Fatalf("rows kept after 40 issue and revoke cycles: %d grants, %d revocation records", grants, revocations)
	}
}

// Concurrent issue for one installation and rendition leaves one grant; a
// race of new installations at the limit admits exactly the limit.
func assertConcurrentOfflineGrantIssue(t *testing.T, database *storage.Database) {
	t.Helper()
	f := newGrantFixture(t, database)
	account, installation := strings.Repeat("f", 64), grantInstallationID(2)
	var wait sync.WaitGroup
	ids := make([]string, 12)
	errs := make([]error, 12)
	for index := range ids {
		wait.Add(1)
		go func() {
			defer wait.Done()
			ids[index], errs[index] = database.RecordOfflineGrant(context.Background(), f.grant(account, installation, "rendition-a", time.Hour), f.now)
		}()
	}
	wait.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("concurrent refresh failed: %v", err)
		}
	}
	if found := f.lookup(account, installation, f.now, ids...); len(found) != 1 {
		t.Fatalf("concurrent refreshes left %d grants", len(found))
	}
	limitAccount := strings.Repeat("9", 64)
	admitted := make([]bool, storage.MaxOfflineGrantInstallations+6)
	for index := range admitted {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, err := database.RecordOfflineGrant(context.Background(), f.grant(limitAccount, grantInstallationID(700+index), "rendition-a", time.Hour), f.now)
			if err != nil && !errors.Is(err, storage.ErrOfflineGrantInstallationLimit) {
				t.Errorf("concurrent issue failed: %v", err)
			}
			admitted[index] = err == nil
		}()
	}
	wait.Wait()
	count := 0
	for _, ok := range admitted {
		if ok {
			count++
		}
	}
	if count != storage.MaxOfflineGrantInstallations {
		t.Fatalf("%d installations admitted concurrently, want %d", count, storage.MaxOfflineGrantInstallations)
	}
}

func TestClientDownloadReservationExpiryFollowsTheDownloadAuthorization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storagetest.Open(t)
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Reservations"})
	if err != nil {
		t.Fatal(err)
	}
	account := strings.Repeat("a", 64)
	if _, ok, err := database.ClientDownloadReservationExpiry(ctx, "production", account, library.ID, "reservation-a", time.Now()); err != nil || ok {
		t.Fatalf("missing reservation reported: %v %v", ok, err)
	}
	policy := storage.DefaultClientPolicy("production", time.Now())
	policy.Rules.DownloadRetentionHours = 2
	if err := database.AuthorizeClientDownload(ctx, "production", account, library.ID, "reservation-a", 10, policy); err != nil {
		t.Fatal(err)
	}
	until, ok, err := database.ClientDownloadReservationExpiry(ctx, "production", account, library.ID, "reservation-a", time.Now())
	if err != nil || !ok || until.Before(time.Now().Add(119*time.Minute)) || until.After(time.Now().Add(121*time.Minute)) {
		t.Fatalf("reservation expiry: %v %v %v", until, ok, err)
	}
	if _, ok, _ := database.ClientDownloadReservationExpiry(ctx, "production", account, library.ID, "reservation-a", time.Now().Add(3*time.Hour)); ok {
		t.Fatal("an ended reservation was reported live")
	}
	if _, ok, _ := database.ClientDownloadReservationExpiry(ctx, "production", strings.Repeat("b", 64), library.ID, "reservation-a", time.Now()); ok {
		t.Fatal("another account's reservation was reported")
	}
}

func TestOfflineGrantRevocationCoversReplacedGrantsAcrossClockSteps(t *testing.T) {
	t.Parallel()
	assertOfflineGrantRevocationCoversReplacedGrants(t, storagetest.Open(t))
}

// A revocation covers every grant the installation and
// rendition minted, replaced ones included, even when the server clock stepped
// back between them, and lasts until the latest of them expires.
func assertOfflineGrantRevocationCoversReplacedGrants(t *testing.T, database *storage.Database) {
	t.Helper()
	f := newGrantFixture(t, database)
	account, installation := strings.Repeat("c", 64), grantInstallationID(3)
	// A is minted at 12:00:10 and lives two hours; the clock steps back and B
	// replaces it at 12:00:00, living thirty minutes. Revoking B revokes A.
	at := func(offset time.Duration) time.Time { return f.now.Add(offset) }
	first := f.grant(account, installation, "rendition-a", 2*time.Hour)
	first.IssuedAt, first.ExpiresAt = at(10*time.Second), at(10*time.Second+2*time.Hour)
	a := f.record(first, at(10*time.Second))
	second := f.grant(account, installation, "rendition-a", 30*time.Minute)
	b := f.record(second, at(0))
	if f.revoke(storage.OfflineGrantRevocation{AccountID: account, InstallationID: installation, GrantIDs: []string{b}}, at(0)) != 1 {
		t.Fatal("revocation did not apply")
	}
	found := f.lookup(account, installation, at(time.Minute), a, b)
	if found[a].RevokedAt.IsZero() || found[b].RevokedAt.IsZero() {
		t.Fatalf("a grant minted later by the clock but earlier in the series escaped the revocation: %#v", found)
	}
	// After B has expired the revocation still answers for A, which has not.
	found = f.lookup(account, installation, at(time.Hour), a)
	if found[a].RevokedAt.IsZero() || !found[a].ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("the revocation expired before the grants it covers: %#v", found)
	}
	// A grant minted after the revocation, at any clock reading, is not revoked.
	third := f.grant(account, installation, "rendition-a", time.Hour)
	c := f.record(third, at(-time.Hour))
	if found := f.lookup(account, installation, at(-time.Hour), c); !found[c].RevokedAt.IsZero() {
		t.Fatalf("a grant minted after the revocation reads revoked: %#v", found[c])
	}
	// Once every covered grant has expired, the series goes.
	if found := f.lookup(account, installation, at(3*time.Hour), a); len(found) != 0 {
		t.Fatalf("an expired series still answers: %#v", found)
	}
}

func TestOfflineGrantScopeRevocationCoversSeriesWithoutACurrentGrant(t *testing.T) {
	t.Parallel()
	assertScopeRevocationCoversSeriesWithoutACurrentGrant(t, storagetest.Open(t))
}

// Revoking an installation or the account revokes every
// surviving series in scope, even one whose current grant has already expired
// while an earlier, replaced grant is still valid.
func assertScopeRevocationCoversSeriesWithoutACurrentGrant(t *testing.T, database *storage.Database) {
	t.Helper()
	f := newGrantFixture(t, database)
	account := strings.Repeat("7", 64)
	for index, scope := range []string{"installation", "account"} {
		installation := grantInstallationID(40 + index)
		a := f.record(f.grant(account, installation, "rendition-a", 2*time.Hour), f.now)
		f.record(f.grant(account, installation, "rendition-a", 30*time.Minute), f.now) // replaces A
		later := f.now.Add(time.Hour)
		revocation := storage.OfflineGrantRevocation{AccountID: account}
		if scope == "installation" {
			revocation.InstallationID = installation
		}
		f.revoke(revocation, later)
		if found := f.lookup(account, installation, later, a); found[a].RevokedAt.IsZero() || !found[a].ExpiresAt.Equal(f.now.Add(2*time.Hour)) {
			t.Fatalf("%s revocation missed a replaced grant whose replacement had expired: %#v", scope, found)
		}
	}
}

func TestOfflineGrantRevocationSurvivesARenditionKeyCollision(t *testing.T) {
	t.Parallel()
	assertRevocationSurvivesARenditionKeyCollision(t, storagetest.Open(t))
}

// These two rendition ids share the first 32 bits of
// their rendition hash. A revoked grant for one stays revoked after the other
// is issued on the same installation.
func assertRevocationSurvivesARenditionKeyCollision(t *testing.T, database *storage.Database) {
	t.Helper()
	f := newGrantFixture(t, database)
	account, installation := strings.Repeat("6", 64), grantInstallationID(50)
	a := f.record(f.grant(account, installation, "review-rendition-8072", time.Hour), f.now)
	f.revoke(storage.OfflineGrantRevocation{AccountID: account, InstallationID: installation, GrantIDs: []string{a}}, f.now)
	if found := f.lookup(account, installation, f.now, a); found[a].RevokedAt.IsZero() {
		t.Fatalf("revoked grant not reported: %#v", found)
	}
	b := f.record(f.grant(account, installation, "review-rendition-40618", time.Hour), f.now)
	found := f.lookup(account, installation, f.now, a, b)
	if found[a].RevokedAt.IsZero() || !found[b].RevokedAt.IsZero() {
		t.Fatalf("another rendition's series changed a revoked grant's status: %#v", found)
	}
}
