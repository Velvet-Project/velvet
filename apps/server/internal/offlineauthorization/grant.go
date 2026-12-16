package offlineauthorization

import (
	"encoding/hex"
	"errors"
	"regexp"
	"time"
)

// GrantType is the JWS typ of an offline playback grant. It differs from the
// download authorization's typ so neither token is accepted as the other.
const GrantType = "velvet-offline-grant+jwt"

// GrantLifetime is the longest an offline playback grant lives before the
// device must refresh it online. It also bounds how long a revocation can go
// unseen by a disconnected device. The issuer shortens it further to the
// download reservation and the policy's retention.
const GrantLifetime = 7 * 24 * time.Hour

// Progress limits local progress edits to the categories observed at issue.
type Progress struct {
	Resume  int64 `json:"resume"`
	History int64 `json:"history"`
}

// GrantClaims authorize local playback of one downloaded rendition on one
// installation of one account. Every identifier is opaque.
type GrantClaims struct {
	Progress       *Progress   `json:"progress,omitempty"`
	Version        string      `json:"version"`
	ID             string      `json:"jti"`
	Issuer         string      `json:"iss"`
	Subject        string      `json:"sub"`
	Installation   string      `json:"installation"`
	Environment    string      `json:"environment"`
	LibraryID      string      `json:"libraryId"`
	SceneID        string      `json:"sceneId"`
	EditionID      string      `json:"editionId"`
	PresentationID string      `json:"presentationId"`
	RenditionID    string      `json:"renditionId"`
	SHA256         string      `json:"sha256"`
	SizeBytes      int64       `json:"sizeBytes"`
	PolicyRevision int64       `json:"policyRevision"`
	Permissions    Permissions `json:"permissions"`
	IssuedAt       int64       `json:"iat"`
	ExpiresAt      int64       `json:"exp"`
}

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidUUID reports whether value is a lowercase canonical UUID, the only
// form grant and installation ids take.
func ValidUUID(value string) bool { return canonicalUUID.MatchString(value) }

// IssueGrant signs an offline playback grant valid from now until expiresAt.
// Its owner resolves every claim from the principal, catalog and effective
// policy; nothing here accepts caller-controlled clocks or lifetimes.
func (s *Signer) IssueGrant(claims GrantClaims, now, expiresAt time.Time) (string, error) {
	lifetime := expiresAt.Sub(now)
	if lifetime < time.Second || lifetime > MaximumLifetime || claims.SizeBytes <= 0 || claims.PolicyRevision < 0 ||
		len(claims.Subject) != 64 || (claims.Environment != "production" && claims.Environment != "demo") ||
		!ValidUUID(claims.ID) || !ValidUUID(claims.Installation) {
		return "", errors.New("invalid offline playback grant")
	}
	if subject, err := hex.DecodeString(claims.Subject); err != nil || hex.EncodeToString(subject) != claims.Subject {
		return "", errors.New("invalid offline playback grant account")
	}
	digest, err := hex.DecodeString(claims.SHA256)
	if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != claims.SHA256 {
		return "", errors.New("offline playback grant requires canonical content digest")
	}
	for _, id := range []string{claims.LibraryID, claims.SceneID, claims.EditionID, claims.PresentationID, claims.RenditionID} {
		if len(id) == 0 || len(id) > 64 {
			return "", errors.New("invalid offline media identity")
		}
	}
	claims.Version, claims.Issuer = "v1", s.id
	claims.IssuedAt, claims.ExpiresAt = now.Unix(), expiresAt.Unix()
	return s.sign(GrantType, claims)
}

// ServerID is the key fingerprint used as JWS kid and grant issuer.
func (s *Signer) ServerID() string { return s.id }
