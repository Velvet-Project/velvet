// Package adminauth authenticates the one server administrator configured by
// the operator. It has no registration, user store, roles, or password reset
// service. Recovery is changing the environment and restarting Core.
package adminauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Issuer and Subject identify the same owner after a credential change.
	// The reserved issuer cannot be an approved HTTPS OIDC issuer.
	Issuer          = "urn:velvet:administrator"
	Subject         = "administrator"
	SessionLifetime = 12 * time.Hour
	maxSessions     = 128
)

var (
	ErrCredentials = errors.New("incorrect administrator credentials")
	ErrCapacity    = errors.New("too many administrator sessions")
)

// Session tokens are random capabilities. Core keeps only their hashes, and
// every session ends on expiry, explicit sign-out, or a Core restart. This
// makes a credential reset immediately retire all previous sessions.
type Session struct {
	AccessToken string    `json:"accessToken,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Username    string    `json:"username"`
}

type Service struct {
	username    string
	key         [32]byte
	credentials [32]byte
	mu          sync.Mutex
	sessions    map[[32]byte]time.Time
}

func New(username, password string) (*Service, error) {
	if username == "" || len(username) > 64 || strings.TrimSpace(username) != username ||
		len(password) < 12 || len(password) > 1024 || !utf8.ValidString(username) || !utf8.ValidString(password) ||
		strings.ContainsFunc(username, unicode.IsControl) || strings.ContainsFunc(password, unicode.IsControl) {
		return nil, errors.New("VELVET_ADMIN_USERNAME must be 1–64 printable bytes without surrounding spaces and VELVET_ADMIN_PASSWORD must be 12–1024 printable bytes")
	}
	service := &Service{username: username, sessions: make(map[[32]byte]time.Time)}
	if _, err := rand.Read(service.key[:]); err != nil {
		return nil, errors.New("generate administrator credential key")
	}
	service.credentials = service.digest(username, password)
	return service, nil
}

// The password is not retained. A per-process key prevents the digest from
// becoming a reusable password verifier outside this process.
func (service *Service) digest(username, password string) [32]byte {
	mac := hmac.New(sha256.New, service.key[:])
	_, _ = mac.Write([]byte(username))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(password))
	var digest [32]byte
	copy(digest[:], mac.Sum(nil))
	return digest
}

func (service *Service) Login(username, password string) (Session, error) {
	if service == nil || len(username) > 64 || len(password) > 1024 {
		return Session{}, ErrCredentials
	}
	digest := service.digest(username, password)
	if subtle.ConstantTimeCompare(digest[:], service.credentials[:]) != 1 {
		return Session{}, ErrCredentials
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Session{}, errors.New("create administrator session")
	}
	token := "velvet_admin_" + base64.RawURLEncoding.EncodeToString(secret[:])
	expires := time.Now().UTC().Add(SessionLifetime)
	service.mu.Lock()
	defer service.mu.Unlock()
	for key, expiry := range service.sessions {
		if !time.Now().Before(expiry) {
			delete(service.sessions, key)
		}
	}
	if len(service.sessions) >= maxSessions {
		return Session{}, ErrCapacity
	}
	service.sessions[sha256.Sum256([]byte(token))] = expires
	return Session{AccessToken: token, ExpiresAt: expires, Username: service.username}, nil
}

func (service *Service) Session(token string) (Session, bool) {
	if service == nil || len(token) != len("velvet_admin_")+43 {
		return Session{}, false
	}
	key := sha256.Sum256([]byte(token))
	service.mu.Lock()
	defer service.mu.Unlock()
	expires, ok := service.sessions[key]
	if !ok || !time.Now().Before(expires) {
		delete(service.sessions, key)
		return Session{}, false
	}
	return Session{ExpiresAt: expires, Username: service.username}, true
}

func (service *Service) Revoke(token string) {
	if service == nil {
		return
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	delete(service.sessions, sha256.Sum256([]byte(token)))
}
