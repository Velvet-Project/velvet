// Package devicecredential issues and verifies account-bound media player
// credentials.
//
// A credential is a Core-chosen username plus a 12-character code, shown once
// at creation. Core stores only an HMAC-SHA256 digest of the username and code
// under a server key (VELVET_DEVICE_CREDENTIAL_KEY) and the owner's identity
// sealed under a key derived from the code, so a database copy alone reveals
// neither the codes nor whom they belong to, and gives nothing to guess
// against offline. HMAC rather than a slow KDF: codes are server-generated
// random values (about 59 bits), not human passwords, so a work factor adds
// nothing an attacker without the key could use, while every protocol
// request (each HLS segment) is verified and must stay cheap, and a keyed
// digest is a direct index lookup.
//
// Players never reach Core directly. The Web gateway's protocol adapters
// present the credential on behalf of the player, authenticated as the
// protocol service; Core then acts as the owner, revalidating the
// credential and its owner on every use.
package devicecredential

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/adminauth"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Account limits and lifetimes, carried over from the gateway credentials.
const (
	MaxGeneralPerAccount       = 20
	MaxDeoVRPerAccount         = 3
	DefaultGeneralLifetimeDays = 180
	MaxGeneralLifetimeDays     = 365
	DeoVRLifetimeDays          = 30
	MaxDeviceNameLength        = 100

	// DefaultOwnerRevalidation is how long a credential keeps working after
	// its owner's last OIDC request to Core.
	DefaultOwnerRevalidation = 30 * 24 * time.Hour

	// lastUsedInterval coalesces last-used writes: at most one per
	// credential per minute.
	lastUsedInterval = time.Minute
	// ownerSeenInterval coalesces owner-seen writes per account.
	ownerSeenInterval  = 10 * time.Minute
	maxCoalescedValues = 10_000
)

// Protocols the gateway names when it presents a credential. A deovr
// credential is accepted only by the headset protocols, DeoVR and HereSphere.
const (
	ProtocolJellyfin   = "jellyfin"
	ProtocolDeoVR      = "deovr"
	ProtocolHereSphere = "heresphere"
	ProtocolBrowser    = "browser"
)

// headsetProtocol reports whether a deovr credential may be used with protocol.
func headsetProtocol(protocol string) bool {
	return protocol == ProtocolDeoVR || protocol == ProtocolHereSphere
}

// Revocation reasons stored with a revoked credential.
const (
	ReasonOwner         = "owner"
	ReasonOwnerDisabled = "owner_disabled"
	ReasonAdministrator = "administrator"
	ReasonOwnerLogout   = "owner_logout"
)

var (
	// ErrInvalid reports invalid creation input.
	ErrInvalid = errors.New("device credential request is invalid")
	// ErrLimit reports that the account holds the maximum for the purpose.
	ErrLimit = storage.ErrDeviceCredentialLimit
	// ErrLogoutReplayed reports a back-channel logout token id already used.
	ErrLogoutReplayed = errors.New("logout token was already used")
	// ErrRejected is every authentication failure. Callers answer with one
	// generic error whatever the reason.
	ErrRejected = errors.New("device credential rejected")
)

// Rejection is a failed authentication. RetryAfter is set when the attempt
// was refused by a failure budget. Bursts lists budgets this attempt
// exhausted for the first time in their window, for the audit log.
//
// Unusable marks a credential that exists but cannot be used now (revoked,
// expired, its owner not seen within the window, another protocol's): the
// presenter holds a real code, so it is not a guess and spends no budget.
// Only the protocol service learns the difference; players never do.
type Rejection struct {
	RetryAfter time.Duration
	Bursts     []Burst
	Unusable   bool
	// Reason says why an unusable credential was refused (one of the
	// Unusable* values), for the audit log; empty for a guess.
	Reason string
	// CredentialID names the refused credential when it is known.
	CredentialID string
}

// Why a known credential was refused.
const (
	UnusableRevoked    = "revoked"
	UnusableExpired    = "expired"
	UnusableOwnerStale = "owner_stale"
	UnusableProtocol   = "protocol"
	UnusableSeal       = "seal"
	UnusableRetired    = "retired"
)

func (rejection *Rejection) Error() string { return ErrRejected.Error() }
func (rejection *Rejection) Is(target error) bool {
	return target == ErrRejected
}

// Store is the storage the service needs; *storage.Database implements it.
type Store interface {
	CreateDeviceCredential(ctx context.Context, credential storage.DeviceCredential, limit int, now time.Time) error
	ListDeviceCredentials(ctx context.Context, environment, accountID string, now time.Time) ([]storage.DeviceCredential, error)
	DeviceCredentialByDigest(ctx context.Context, environment, digest string) (storage.DeviceCredential, bool, error)
	RevokeDeviceCredential(ctx context.Context, environment, accountID, id, reason string, now time.Time) (bool, error)
	RevokeAccountDeviceCredentials(ctx context.Context, environment, accountID, reason string, now time.Time) (int64, error)
	TouchDeviceCredential(ctx context.Context, id string, usedAt time.Time) error
	TouchIdleDeviceCredential(ctx context.Context, id string, usedAt time.Time, idle time.Duration) error
	ListAllDeviceCredentials(ctx context.Context, environment string, now time.Time) ([]storage.DeviceCredential, error)
	RevokeAnyDeviceCredential(ctx context.Context, environment, id, reason string, now time.Time) (string, bool, error)
	CreateDevicePairing(ctx context.Context, pairing storage.DevicePairing, maxLive int, now time.Time) error
	LiveDevicePairingByCode(ctx context.Context, environment, kind, codeDigest string, now time.Time) (storage.DevicePairing, bool, error)
	DevicePairingBySecret(ctx context.Context, environment, secretDigest string) (storage.DevicePairing, bool, error)
	ApproveDevicePairing(ctx context.Context, environment, id, accountID, ownerSeal string, now time.Time) (bool, error)
	RedeemDevicePairing(ctx context.Context, environment, id, from string, credential storage.DeviceCredential, limit int, now time.Time) error
	ObserveDeviceCredentialOwner(ctx context.Context, environment, accountID string, seenAt time.Time) error
	DeviceCredentialRetired(ctx context.Context, environment, digest string, now time.Time) (bool, error)
	RevokeAccountOnLogout(ctx context.Context, environment, tokenDigest string, replayUntil time.Time,
		accountID, reason string, now time.Time) (int64, bool, error)
}

// Owner is the account a credential acts for: its OIDC issuer and subject,
// and AccountID, the principal identity digest of that OIDC user.
type Owner struct {
	Issuer    string
	Subject   string
	AccountID string
}

// Issued is a newly created credential with its username and code. The code
// exists only in this value; it is never stored or logged.
type Issued struct {
	Credential storage.DeviceCredential
	Username   string
	Code       string
}

// Authenticated is a verified credential and the owner it acts for.
type Authenticated struct {
	Owner      Owner
	Credential storage.DeviceCredential
}

// Attempt is one presented credential. Source is the player's address as the
// gateway saw it.
type Attempt struct {
	Username string
	Code     string
	Protocol string
	Source   string
}

// Service creates, lists, revokes and verifies device credentials.
type Service struct {
	store             Store
	key               []byte
	environment       string
	ownerRevalidation time.Duration
	now               func() time.Time
	throttle          *throttle

	mu        sync.Mutex
	lastUsed  map[string]time.Time
	ownerSeen map[string]time.Time
}

// New returns a service keyed by a 32-byte server key. ownerRevalidation of
// zero uses DefaultOwnerRevalidation.
func New(store Store, key []byte, environment string, ownerRevalidation time.Duration) (*Service, error) {
	if store == nil || len(key) != 32 {
		return nil, fmt.Errorf("device credentials need a store and a 32-byte key")
	}
	if ownerRevalidation <= 0 {
		ownerRevalidation = DefaultOwnerRevalidation
	}
	return &Service{store: store, key: append([]byte(nil), key...), environment: environment,
		ownerRevalidation: ownerRevalidation, now: time.Now, throttle: newThrottle(),
		lastUsed: map[string]time.Time{}, ownerSeen: map[string]time.Time{}}, nil
}

// SetClock replaces the clock; tests use it.
func (service *Service) SetClock(now func() time.Time) { service.now = now }

func (service *Service) clock() time.Time { return service.now().UTC().Truncate(time.Second) }

// Username is the handle every credential of the account carries.
func (service *Service) Username(accountID string) string { return username(service.key, accountID) }

// Create issues a credential for owner. purpose is general or deovr (empty
// means general); lifetimeDays of zero takes the purpose's default.
func (service *Service) Create(ctx context.Context, owner Owner, deviceName, purpose string, lifetimeDays int) (Issued, error) {
	name, ok := normalizeDeviceName(deviceName)
	if !ok || owner.Subject == "" || len(owner.AccountID) != 64 {
		return Issued{}, ErrInvalid
	}
	if purpose == "" {
		purpose = storage.DeviceCredentialPurposeGeneral
	}
	limit, maxDays, defaultDays := MaxGeneralPerAccount, MaxGeneralLifetimeDays, DefaultGeneralLifetimeDays
	switch purpose {
	case storage.DeviceCredentialPurposeGeneral:
	case storage.DeviceCredentialPurposeDeoVR:
		limit, maxDays, defaultDays = MaxDeoVRPerAccount, DeoVRLifetimeDays, DeoVRLifetimeDays
	default:
		return Issued{}, ErrInvalid
	}
	if lifetimeDays == 0 {
		lifetimeDays = defaultDays
	}
	if lifetimeDays < 1 || lifetimeDays > maxDays {
		return Issued{}, ErrInvalid
	}
	id, err := newID()
	if err != nil {
		return Issued{}, fmt.Errorf("create device credential id: %w", err)
	}
	code, err := newCode()
	if err != nil {
		return Issued{}, fmt.Errorf("create device credential code: %w", err)
	}
	user := service.Username(owner.AccountID)
	seal, err := sealOwner(service.key, id, user, code, owner.Issuer, owner.Subject)
	if err != nil {
		return Issued{}, fmt.Errorf("seal device credential owner: %w", err)
	}
	now := service.clock()
	credential := storage.DeviceCredential{ID: id, Environment: service.environment, AccountID: owner.AccountID,
		CodeDigest: codeDigest(service.key, user, code), OwnerSeal: seal, DeviceName: name, Purpose: purpose,
		CreatedAt: now, ExpiresAt: now.Add(time.Duration(lifetimeDays) * 24 * time.Hour), OwnerSeenAt: now}
	if err := service.store.CreateDeviceCredential(ctx, credential, limit, now); err != nil {
		return Issued{}, err
	}
	credential.Environment = normalizedEnvironment(service.environment)
	return Issued{Credential: credential, Username: user, Code: code}, nil
}

// List returns the account's live credentials, newest first.
func (service *Service) List(ctx context.Context, accountID string) ([]storage.DeviceCredential, error) {
	return service.store.ListDeviceCredentials(ctx, service.environment, accountID, service.clock())
}

// Revoke revokes one of the account's live credentials and reports whether
// it existed.
func (service *Service) Revoke(ctx context.Context, accountID, id string) (bool, error) {
	return service.store.RevokeDeviceCredential(ctx, service.environment, accountID, strings.ToLower(strings.TrimSpace(id)),
		ReasonOwner, service.clock())
}

// RevokeOnLogout revokes every credential of the account named by a verified
// back-channel logout token's issuer and subject. tokenID is the token's jti:
// it is claimed until expiresAt in the same transaction that revokes, so both
// commit or neither does. A replay of a committed logout is ErrLogoutReplayed
// (nothing changes, credentials paired since stay); a failed transaction
// leaves no claim, and the claim is never released separately.
func (service *Service) RevokeOnLogout(ctx context.Context, issuer, subject, tokenID string, expiresAt time.Time) (string, int64, error) {
	if subject == "" || tokenID == "" {
		return "", 0, ErrInvalid
	}
	account := OwnerAccountID(issuer, subject)
	sum := sha256.Sum256([]byte(issuer + "\x00" + tokenID))
	revoked, claimed, err := service.store.RevokeAccountOnLogout(ctx, service.environment, hex.EncodeToString(sum[:]),
		expiresAt, account, ReasonOwnerLogout, service.clock())
	if err != nil {
		return account, 0, err
	}
	if !claimed {
		return account, 0, ErrLogoutReplayed
	}
	return account, revoked, nil
}

// RevokeAccount revokes every credential of the account (an administrator,
// or the gateway relaying an identity provider's back-channel logout) and
// returns how many it revoked.
func (service *Service) RevokeAccount(ctx context.Context, accountID, reason string) (int64, error) {
	if len(accountID) != 64 {
		return 0, ErrInvalid
	}
	return service.store.RevokeAccountDeviceCredentials(ctx, service.environment, accountID, reason, service.clock())
}

// ListAll returns every account's live credentials, newest first, for
// administrators.
func (service *Service) ListAll(ctx context.Context) ([]storage.DeviceCredential, error) {
	return service.store.ListAllDeviceCredentials(ctx, service.environment, service.clock())
}

// RevokeAny revokes one live credential of any account (an administrator)
// and returns the account it belonged to, or false when there is none.
func (service *Service) RevokeAny(ctx context.Context, id string) (string, bool, error) {
	return service.store.RevokeAnyDeviceCredential(ctx, service.environment, strings.ToLower(strings.TrimSpace(id)),
		ReasonAdministrator, service.clock())
}

// Authenticate verifies a presented credential and its owner. Every failure
// is a *Rejection (errors.Is ErrRejected); storage outages are other errors.
func (service *Service) Authenticate(ctx context.Context, attempt Attempt) (Authenticated, error) {
	now := service.clock()
	user, userOK := NormalizeUsername(attempt.Username)
	code, codeOK := NormalizeCode(attempt.Code)
	subject := throttleSubject{source: service.opaque("source", attempt.Source), username: service.opaque("username", user)}
	blocked, scope, retryAfter := service.throttle.check(subject, now)
	if blocked && scope != ScopeUsername {
		return Authenticated{}, &Rejection{RetryAfter: max(retryAfter, time.Second)}
	}
	reject := func() error {
		rejection := &Rejection{Bursts: service.throttle.fail(subject, now)}
		if blocked {
			rejection.RetryAfter = max(retryAfter, time.Second)
		}
		return rejection
	}
	if !userOK || !codeOK {
		return Authenticated{}, reject()
	}
	digest := codeDigest(service.key, user, code)
	credential, found, err := service.store.DeviceCredentialByDigest(ctx, service.environment, digest)
	if err != nil {
		return Authenticated{}, err
	}
	// The index lookup already matched on the digest; compare again in
	// constant time so no path depends on a variable-time comparison.
	if !found || !hmac.Equal([]byte(credential.CodeDigest), []byte(digest)) ||
		credential.SecretKind == storage.DeviceCredentialTokenSecret {
		// A retired credential (revoked or expired, its row purged when its
		// owner paired a replacement) is still known: its player holds a
		// real code, so its retries are not guesses.
		retired, err := service.store.DeviceCredentialRetired(ctx, service.environment, digest, now)
		if err != nil {
			return Authenticated{}, err
		}
		if retired {
			return Authenticated{}, &Rejection{Unusable: true, Reason: UnusableRetired}
		}
		return Authenticated{}, reject()
	}
	// A known credential that is no longer usable is not a guess: refuse it
	// without spending the source's budget.
	if reason := service.unusable(credential, now); reason != "" {
		return Authenticated{}, &Rejection{Unusable: true, Reason: reason, CredentialID: credential.ID}
	}
	if credential.Purpose == storage.DeviceCredentialPurposeDeoVR && !headsetProtocol(attempt.Protocol) {
		return Authenticated{}, &Rejection{Unusable: true, Reason: UnusableProtocol, CredentialID: credential.ID}
	}
	issuer, ownerSubject, err := openOwner(service.key, credential.ID, user, code, credential.OwnerSeal)
	if err != nil || OwnerAccountID(issuer, ownerSubject) != credential.AccountID {
		slog.Error("device credential owner seal does not open", "credential_id", credential.ID)
		return Authenticated{}, &Rejection{Unusable: true, Reason: UnusableSeal, CredentialID: credential.ID}
	}
	service.recordUse(ctx, &credential, now)
	return Authenticated{Owner: Owner{Issuer: issuer, Subject: ownerSubject, AccountID: credential.AccountID},
		Credential: credential}, nil
}

// unusable says why a stored credential cannot be used at now, or "" when it
// can: revoked, expired (a paired token after its idle lifetime), or its
// owner not seen within the revalidation window.
func (service *Service) unusable(credential storage.DeviceCredential, now time.Time) string {
	switch {
	case !credential.RevokedAt.IsZero():
		return UnusableRevoked
	case !credential.ExpiresAt.After(now):
		return UnusableExpired
	case credential.OwnerSeenAt.Add(service.ownerRevalidation).Before(now):
		return UnusableOwnerStale
	}
	return ""
}

// recordUse writes the credential's last use, at most once a minute per
// credential. A paired token's idle expiry moves with it.
func (service *Service) recordUse(ctx context.Context, credential *storage.DeviceCredential, now time.Time) {
	if !service.due(credential.ID, lastUsedInterval, now, &service.lastUsed) {
		return
	}
	var err error
	if credential.SecretKind == storage.DeviceCredentialTokenSecret {
		err = service.store.TouchIdleDeviceCredential(ctx, credential.ID, now, TokenIdleLifetime)
	} else {
		err = service.store.TouchDeviceCredential(ctx, credential.ID, now)
	}
	if err != nil {
		slog.Warn("record device credential use", "credential_id", credential.ID, "error_code", "touch_failed")
		return
	}
	credential.LastUsedAt = now
	if credential.SecretKind == storage.DeviceCredentialTokenSecret {
		credential.ExpiresAt = now.Add(TokenIdleLifetime)
	}
}

// ObserveOwner records an authenticated OIDC request by owner. active is
// whether the owner still holds a role that may use Velvet; an owner seen
// without one has been disabled at the identity provider and loses every
// credential, and ObserveOwner returns how many it revoked. Writes are
// coalesced per account.
func (service *Service) ObserveOwner(ctx context.Context, owner Owner, active bool) int64 {
	if len(owner.AccountID) != 64 {
		return 0
	}
	now := service.clock()
	state := "active"
	if !active {
		state = "disabled"
	}
	if !service.due(state+"\x00"+owner.AccountID, ownerSeenInterval, now, &service.ownerSeen) {
		return 0
	}
	if active {
		if err := service.store.ObserveDeviceCredentialOwner(ctx, service.environment, owner.AccountID, now); err != nil {
			service.forget(state+"\x00"+owner.AccountID, &service.ownerSeen)
			slog.Warn("record device credential owner", "error_code", "owner_seen_failed")
		}
		return 0
	}
	revoked, err := service.store.RevokeAccountDeviceCredentials(ctx, service.environment, owner.AccountID, ReasonOwnerDisabled, now)
	if err != nil {
		service.forget(state+"\x00"+owner.AccountID, &service.ownerSeen)
		slog.Error("revoke disabled owner's device credentials", "error_code", "owner_revoke_failed")
		return 0
	}
	return revoked
}

// OwnerAccountID is the principal identity digest of a signed-in account,
// shared with playback sessions, downloads and offline grants. The local
// administrator's reserved issuer cannot be an HTTPS OIDC issuer.
func OwnerAccountID(issuer, subject string) string {
	kind := "oidc_user"
	if issuer == adminauth.Issuer {
		kind = "local_admin"
	}
	return storage.SubjectDigest(kind + "\x00" + issuer + "\x00" + subject)
}

// opaque is a keyed digest used for throttle keys and audit targets, so
// neither ever holds a username or an address.
func (service *Service) opaque(kind, value string) string {
	return hex.EncodeToString(keyed(service.key, throttleLabel, kind, value)[:8])
}

// due reports whether key's coalesced write is due and, if so, records now.
func (service *Service) due(key string, interval time.Duration, now time.Time, table *map[string]time.Time) bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	if last, seen := (*table)[key]; seen && now.Sub(last) < interval {
		return false
	}
	if len(*table) >= maxCoalescedValues {
		for stale, at := range *table {
			if now.Sub(at) >= interval {
				delete(*table, stale)
			}
		}
		if len(*table) >= maxCoalescedValues {
			clear(*table)
		}
	}
	(*table)[key] = now
	return true
}

func (service *Service) forget(key string, table *map[string]time.Time) {
	service.mu.Lock()
	defer service.mu.Unlock()
	delete(*table, key)
}

func normalizeDeviceName(value string) (string, bool) {
	name := strings.TrimSpace(value)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxDeviceNameLength {
		return "", false
	}
	for _, character := range name {
		if unicode.IsControl(character) {
			return "", false
		}
	}
	return name, true
}

func normalizedEnvironment(environment string) string {
	if strings.TrimSpace(environment) == "demo" {
		return "demo"
	}
	return "production"
}

func newID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}
