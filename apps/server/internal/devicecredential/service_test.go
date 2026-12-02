package devicecredential_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/devicecredential"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

// countingStore counts the coalesced writes.
type countingStore struct {
	*storage.Database
	touches, observations atomic.Int64
	failRevoke            bool
}

// RevokeAccountOnLogout fails, as a rolled-back transaction would, while failRevoke is set.
func (store *countingStore) RevokeAccountOnLogout(ctx context.Context, environment, digest string, until time.Time,
	account, reason string, at time.Time) (int64, bool, error) {
	if store.failRevoke {
		return 0, false, errors.New("database is unreachable")
	}
	return store.Database.RevokeAccountOnLogout(ctx, environment, digest, until, account, reason, at)
}

func (store *countingStore) TouchDeviceCredential(ctx context.Context, id string, at time.Time) error {
	store.touches.Add(1)
	return store.Database.TouchDeviceCredential(ctx, id, at)
}

func (store *countingStore) ObserveDeviceCredentialOwner(ctx context.Context, environment, account string, at time.Time) error {
	store.observations.Add(1)
	return store.Database.ObserveDeviceCredentialOwner(ctx, environment, account, at)
}

type fixture struct {
	t       *testing.T
	service *devicecredential.Service
	store   *countingStore
	now     time.Time
	owner   devicecredential.Owner
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	store := &countingStore{Database: database}
	service, err := devicecredential.New(store, testKey, "production", 0)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, service: service, store: store, now: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC),
		owner: devicecredential.Owner{Issuer: "https://id.example", Subject: "owner-subject",
			AccountID: devicecredential.OwnerAccountID("https://id.example", "owner-subject")}}
	service.SetClock(func() time.Time { return f.now })
	return f
}

func (f *fixture) create(purpose string) devicecredential.Issued {
	f.t.Helper()
	issued, err := f.service.Create(context.Background(), f.owner, "Living room", purpose, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return issued
}

func (f *fixture) authenticate(username, code, protocol, source string) (devicecredential.Authenticated, error) {
	return f.service.Authenticate(context.Background(), devicecredential.Attempt{Username: username, Code: code,
		Protocol: protocol, Source: source})
}

func TestCreateShowsTheCodeOnceAndStoresOnlyDigests(t *testing.T) {
	f := newFixture(t)
	issued := f.create("")
	if !regexp.MustCompile(`^[a-z2-9]{12}$`).MatchString(issued.Code) || strings.ContainsAny(issued.Code, "ilo01") {
		t.Fatalf("code %q is not 12 unambiguous characters", issued.Code)
	}
	if got := devicecredential.FormatCode(issued.Code); !regexp.MustCompile(`^[a-z2-9]{4}-[a-z2-9]{4}-[a-z2-9]{4}$`).MatchString(got) {
		t.Fatalf("formatted code = %q", got)
	}
	if issued.Username != f.service.Username(f.owner.AccountID) || !strings.HasPrefix(issued.Username, "velvet-") {
		t.Fatalf("username %q is not the account's handle", issued.Username)
	}
	if issued.Credential.Purpose != "general" || !issued.Credential.ExpiresAt.Equal(f.now.Add(180*24*time.Hour)) {
		t.Fatalf("defaults = %+v", issued.Credential)
	}
	stored, found, err := f.store.DeviceCredentialByDigest(context.Background(), "production", issued.Credential.CodeDigest)
	if err != nil || !found {
		t.Fatalf("stored credential missing: %v", err)
	}
	for _, field := range []string{stored.CodeDigest, stored.OwnerSeal, stored.DeviceName, stored.AccountID} {
		for _, secret := range []string{issued.Code, f.owner.Subject, f.owner.Issuer} {
			if strings.Contains(field, secret) {
				t.Fatalf("stored field %q contains %q", field, secret)
			}
		}
	}
	other := f.create("")
	if other.Username != issued.Username || other.Code == issued.Code {
		t.Fatal("two credentials of one account must share the username and differ in code")
	}
}

func TestCreateValidatesPurposeLifetimeAndName(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	deovr, err := f.service.Create(ctx, f.owner, "Quest", "deovr", 0)
	if err != nil || !deovr.Credential.ExpiresAt.Equal(f.now.Add(30*24*time.Hour)) {
		t.Fatalf("deovr default = %+v %v", deovr.Credential, err)
	}
	for _, input := range []struct {
		name, purpose string
		days          int
	}{
		{"", "general", 0}, {"   ", "general", 0}, {strings.Repeat("x", 101), "general", 0}, {"bad\nname", "general", 0},
		{"TV", "jellyfin", 0}, {"TV", "general", 366}, {"TV", "general", -1}, {"Quest", "deovr", 31},
	} {
		if _, err := f.service.Create(ctx, f.owner, input.name, input.purpose, input.days); !errors.Is(err, devicecredential.ErrInvalid) {
			t.Fatalf("%+v = %v, want ErrInvalid", input, err)
		}
	}
	if issued, err := f.service.Create(ctx, f.owner, strings.Repeat("é", 100), "general", 365); err != nil ||
		!issued.Credential.ExpiresAt.Equal(f.now.Add(365*24*time.Hour)) {
		t.Fatalf("100-character name and 365 days = %v", err)
	}
	for range 2 {
		if _, err := f.service.Create(ctx, f.owner, "Quest", "deovr", 7); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.service.Create(ctx, f.owner, "Quest", "deovr", 7); !errors.Is(err, devicecredential.ErrLimit) {
		t.Fatalf("fourth deovr credential = %v", err)
	}
}

func TestAuthenticateActsForTheOwnerAndAcceptsTypedVariants(t *testing.T) {
	f := newFixture(t)
	issued := f.create("")
	typed := strings.ToUpper(devicecredential.FormatCode(issued.Code))
	result, err := f.authenticate(" "+strings.ToUpper(issued.Username)+" ", typed, "jellyfin", "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Owner != f.owner || result.Credential.ID != issued.Credential.ID {
		t.Fatalf("authenticated %+v", result)
	}
	if _, err := f.authenticate("velvet-other", issued.Code, "jellyfin", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
		t.Fatalf("another username with the right code = %v", err)
	}
}

func TestAuthenticateRefusesRevokedExpiredAndStaleOwners(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	revoked := f.create("")
	if ok, err := f.service.Revoke(ctx, f.owner.AccountID, revoked.Credential.ID); !ok || err != nil {
		t.Fatalf("revoke = %v %v", ok, err)
	}
	if _, err := f.authenticate(revoked.Username, revoked.Code, "jellyfin", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
		t.Fatal("a revoked credential was accepted")
	}

	live := f.create("")
	f.now = f.now.Add(29 * 24 * time.Hour)
	if _, err := f.authenticate(live.Username, live.Code, "jellyfin", "192.0.2.1"); err != nil {
		t.Fatalf("within the owner window: %v", err)
	}
	f.now = f.now.Add(2 * 24 * time.Hour)
	if _, err := f.authenticate(live.Username, live.Code, "jellyfin", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
		t.Fatal("a credential whose owner has not signed in for 31 days was accepted")
	}
	f.service.ObserveOwner(ctx, f.owner, true)
	if _, err := f.authenticate(live.Username, live.Code, "jellyfin", "192.0.2.1"); err != nil {
		t.Fatalf("after the owner signed in again: %v", err)
	}
	f.now = live.Credential.ExpiresAt
	f.service.ObserveOwner(ctx, f.owner, true)
	if _, err := f.authenticate(live.Username, live.Code, "jellyfin", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
		t.Fatal("an expired credential was accepted")
	}
}

func TestADisabledOwnerLosesEveryCredential(t *testing.T) {
	f := newFixture(t)
	first, second := f.create(""), f.create("deovr")
	f.service.ObserveOwner(context.Background(), f.owner, false)
	if _, err := f.authenticate(first.Username, first.Code, "jellyfin", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
		t.Fatal("a disabled owner's credential was accepted")
	}
	if _, err := f.authenticate(second.Username, second.Code, "deovr", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
		t.Fatal("a disabled owner's deovr credential was accepted")
	}
	stored, _, _ := f.store.DeviceCredentialByDigest(context.Background(), "production", first.Credential.CodeDigest)
	if stored.RevokedReason != devicecredential.ReasonOwnerDisabled {
		t.Fatalf("revocation reason = %q", stored.RevokedReason)
	}
}

func TestADeoVRCredentialServesOnlyTheHeadsetProtocols(t *testing.T) {
	f := newFixture(t)
	issued := f.create("deovr")
	for _, protocol := range []string{"jellyfin", "browser", "", "otherplayer"} {
		if _, err := f.authenticate(issued.Username, issued.Code, protocol, "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
			t.Fatalf("deovr credential accepted for %q", protocol)
		}
	}
	general := f.create("")
	for _, protocol := range []string{"deovr", "heresphere"} {
		if _, err := f.authenticate(issued.Username, issued.Code, protocol, "192.0.2.1"); err != nil {
			t.Fatalf("deovr credential refused by %s: %v", protocol, err)
		}
		if _, err := f.authenticate(general.Username, general.Code, protocol, "192.0.2.1"); err != nil {
			t.Fatalf("general credential refused by %s: %v", protocol, err)
		}
	}
}

func TestWritesAreCoalesced(t *testing.T) {
	f := newFixture(t)
	issued := f.create("")
	for range 5 {
		if _, err := f.authenticate(issued.Username, issued.Code, "jellyfin", "192.0.2.1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.store.touches.Load(); got != 1 {
		t.Fatalf("%d last-used writes within a minute, want 1", got)
	}
	f.now = f.now.Add(time.Minute)
	if result, _ := f.authenticate(issued.Username, issued.Code, "jellyfin", "192.0.2.1"); f.store.touches.Load() != 2 ||
		!result.Credential.LastUsedAt.Equal(f.now) {
		t.Fatalf("a use a minute later was not recorded (%d writes)", f.store.touches.Load())
	}
	for range 5 {
		f.service.ObserveOwner(context.Background(), f.owner, true)
	}
	if got := f.store.observations.Load(); got != 1 {
		t.Fatalf("%d owner-seen writes, want 1", got)
	}
}

func TestWrongGuessesExhaustTheSourceBudgetWithoutLockingOutOtherSources(t *testing.T) {
	f := newFixture(t)
	issued := f.create("")
	var bursts []devicecredential.Burst
	for attempt := range 20 {
		// Ten guesses at the owner's username spend the client budget; the
		// source keeps guessing at other usernames until its own is spent.
		username := issued.Username
		if attempt >= 10 {
			username = "velvet-guess" + string(rune('a'+attempt))
		}
		_, err := f.authenticate(username, "aaaa-aaaa-aaaa", "jellyfin", "198.51.100.7")
		var rejection *devicecredential.Rejection
		if !errors.As(err, &rejection) {
			t.Fatalf("wrong guess = %v", err)
		}
		bursts = append(bursts, rejection.Bursts...)
	}
	// The client budget (username and source, 10) is spent first, then the
	// source budget (20); each is reported once.
	if len(bursts) != 2 || bursts[0].Scope != "client" || bursts[1].Scope != "source" {
		t.Fatalf("bursts = %+v", bursts)
	}
	for _, burst := range bursts {
		if strings.Contains(burst.Key, "198.51") || strings.Contains(burst.Key, issued.Username) || len(burst.Key) != 16 {
			t.Fatalf("burst key %q is not opaque", burst.Key)
		}
	}
	_, err := f.authenticate(issued.Username, issued.Code, "jellyfin", "198.51.100.7")
	var rejection *devicecredential.Rejection
	if !errors.As(err, &rejection) || rejection.RetryAfter <= 0 {
		t.Fatalf("the blocked source was let through: %v", err)
	}
	if _, err := f.authenticate(issued.Username, issued.Code, "jellyfin", "203.0.113.9"); err != nil {
		t.Fatalf("another source was locked out: %v", err)
	}
	f.now = f.now.Add(15 * time.Minute)
	if _, err := f.authenticate(issued.Username, issued.Code, "jellyfin", "198.51.100.7"); err != nil {
		t.Fatalf("the source stayed blocked after its window: %v", err)
	}
}

func TestADistributedGuessNeverRefusesTheValidCredential(t *testing.T) {
	f := newFixture(t)
	issued := f.create("")
	var reported bool
	for source := range 60 {
		address := "192.0.2." + string(rune('0'+source/10)) + string(rune('0'+source%10))
		_, err := f.authenticate(issued.Username, "bbbb-bbbb-bbbb", "jellyfin", address)
		var rejection *devicecredential.Rejection
		if errors.As(err, &rejection) {
			for _, burst := range rejection.Bursts {
				reported = reported || burst.Scope == "username"
			}
		}
	}
	if !reported {
		t.Fatal("a distributed guess against one username was not reported")
	}
	_, err := f.authenticate(issued.Username, "cccc-cccc-cccc", "jellyfin", "203.0.113.50")
	var rejection *devicecredential.Rejection
	if !errors.As(err, &rejection) || rejection.RetryAfter <= 0 {
		t.Fatalf("a wrong guess for a username under attack = %v, want throttled", err)
	}
	if _, err := f.authenticate(issued.Username, issued.Code, "jellyfin", "203.0.113.51"); err != nil {
		t.Fatalf("the valid credential was refused during an attack on its username: %v", err)
	}
}

func TestAKnownButUnusableCredentialDoesNotSpendTheSourceBudget(t *testing.T) {
	f := newFixture(t)
	revoked, live := f.create(""), f.create("")
	if ok, _ := f.service.Revoke(context.Background(), f.owner.AccountID, revoked.Credential.ID); !ok {
		t.Fatal("revoke failed")
	}
	// A revoked player behind the household's address keeps retrying.
	for range 50 {
		if _, err := f.authenticate(revoked.Username, revoked.Code, "jellyfin", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
			t.Fatal("revoked credential accepted")
		}
	}
	if _, err := f.authenticate(live.Username, live.Code, "jellyfin", "192.0.2.1"); err != nil {
		t.Fatalf("a revoked player locked out the household: %v", err)
	}
}

// The Web gateway derives the same account id (core-device-credentials.js oidcAccountId) to
// relay a back-channel logout; both sides pin this vector.
func TestOwnerAccountIDIsThePrincipalIdentityDigest(t *testing.T) {
	if got := devicecredential.OwnerAccountID("https://issuer.example", "alice"); got != "775a0599ba23bc9d72986cc09e8ab0191fd523497d32128d69fe258e5645a147" {
		t.Fatalf("account id = %s", got)
	}
}

func TestRevokeAccountRevokesEveryCredentialOfTheAccount(t *testing.T) {
	f := newFixture(t)
	first, second := f.create(""), f.create("deovr")
	count, err := f.service.RevokeAccount(context.Background(), f.owner.AccountID, devicecredential.ReasonOwnerLogout)
	if err != nil || count != 2 {
		t.Fatalf("revoked %d, %v", count, err)
	}
	for _, issued := range []devicecredential.Issued{first, second} {
		_, err := f.authenticate(issued.Username, issued.Code, "deovr", "192.0.2.1")
		var rejection *devicecredential.Rejection
		if !errors.As(err, &rejection) || !rejection.Unusable {
			t.Fatalf("a revoked credential answered %v", err)
		}
	}
	if _, err := f.service.RevokeAccount(context.Background(), "short", devicecredential.ReasonAdministrator); !errors.Is(err, devicecredential.ErrInvalid) {
		t.Fatalf("a malformed account = %v", err)
	}
}

func TestARetiredDigestIsUnusableNotAGuess(t *testing.T) {
	f := newFixture(t)
	old, sibling := f.create(""), f.create("")
	if ok, _ := f.service.Revoke(context.Background(), f.owner.AccountID, old.Credential.ID); !ok {
		t.Fatal("revoke failed")
	}
	f.create("") // the replacement; its creation purges the revoked row
	for range 50 {
		_, err := f.authenticate(old.Username, old.Code, "jellyfin", "192.0.2.1")
		var rejection *devicecredential.Rejection
		if !errors.As(err, &rejection) || !rejection.Unusable || len(rejection.Bursts) != 0 {
			t.Fatalf("a retired code answered %v", err)
		}
	}
	if _, err := f.authenticate(sibling.Username, sibling.Code, "jellyfin", "192.0.2.1"); err != nil {
		t.Fatalf("the sibling was refused after the retired code's retries: %v", err)
	}
}

func TestRevokeOnLogoutRevokesOnceAndAReplayLeavesNewPlayersAlone(t *testing.T) {
	f := newFixture(t)
	issued := f.create("")
	ctx := context.Background()
	until := f.now.Add(12 * time.Minute)
	f.store.failRevoke = true
	if _, _, err := f.service.RevokeOnLogout(ctx, f.owner.Issuer, f.owner.Subject, "jti-1", until); err == nil {
		t.Fatal("a failed revocation reported success")
	}
	f.store.failRevoke = false
	if _, err := f.authenticate(issued.Username, issued.Code, "jellyfin", "192.0.2.1"); err != nil {
		t.Fatalf("a failed logout revoked the player: %v", err)
	}
	account, revoked, err := f.service.RevokeOnLogout(ctx, f.owner.Issuer, f.owner.Subject, "jti-1", until)
	if err != nil || revoked != 1 || account != f.owner.AccountID {
		t.Fatalf("retry after a failure = %s %d %v", account, revoked, err)
	}
	if _, err := f.authenticate(issued.Username, issued.Code, "jellyfin", "192.0.2.1"); !errors.Is(err, devicecredential.ErrRejected) {
		t.Fatal("a logged-out owner's player was accepted")
	}
	paired := f.create("")
	if _, _, err := f.service.RevokeOnLogout(ctx, f.owner.Issuer, f.owner.Subject, "jti-1", until); !errors.Is(err, devicecredential.ErrLogoutReplayed) {
		t.Fatalf("a replayed token id = %v", err)
	}
	if _, err := f.authenticate(paired.Username, paired.Code, "jellyfin", "192.0.2.1"); err != nil {
		t.Fatalf("a replay revoked a player paired after the logout: %v", err)
	}
	if _, _, err := f.service.RevokeOnLogout(ctx, f.owner.Issuer, "", "jti-2", until); !errors.Is(err, devicecredential.ErrInvalid) {
		t.Fatalf("a logout without a subject = %v", err)
	}
}

func TestNewRequiresAThirtyTwoByteKey(t *testing.T) {
	f := newFixture(t)
	if _, err := devicecredential.New(f.store, []byte("short"), "production", 0); err == nil {
		t.Fatal("a short key was accepted")
	}
}

func TestNormalizeCode(t *testing.T) {
	for input, want := range map[string]string{"abcd-efgh-jkmn": "abcdefghjkmn", " ABCD EFGH JKMN ": "abcdefghjkmn"} {
		if got, ok := devicecredential.NormalizeCode(input); !ok || got != want {
			t.Fatalf("NormalizeCode(%q) = %q %v", input, got, ok)
		}
	}
	for _, input := range []string{"", "abcd-efgh-jkm", "abcd-efgh-jkmnp", "abcd-efgh-jkm0", "abcd:efgh:jkmn"} {
		if _, ok := devicecredential.NormalizeCode(input); ok {
			t.Fatalf("NormalizeCode(%q) accepted", input)
		}
	}
}
