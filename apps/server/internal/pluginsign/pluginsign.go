// Package pluginsign verifies Sigstore bundles on official plugin releases
// offline, against an embedded trusted root.
package pluginsign

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// publicGoodRoot is the Sigstore public-good trusted root. Refresh it with
// scripts/refresh-sigstore-root.sh during release prep.
//
//go:embed trusted_root.json
var publicGoodRoot []byte

// MaxBundleBytes bounds a downloaded bundle.
const MaxBundleBytes int64 = 1 << 20

// BundleSuffix names a bundle beside the file it signs.
const BundleSuffix = ".sigstore.json"

// Identity is one allowed signer: the certificate's OIDC issuer and subject
// (SAN). A subject ending in "*" matches any suffix. Trigger and
// SourceRepositoryURI, when set, must equal the certificate's build trigger
// and source repository claims.
type Identity struct {
	Issuer              string
	Subject             string
	Trigger             string
	SourceRepositoryURI string
}

// OfficialIdentities sign the official plugin source: the plugins release
// workflow on any v* tag, started by a push to the plugins repository. Add an
// entry to move the release without breaking installs.
var OfficialIdentities = []Identity{{
	Issuer:              "https://token.actions.githubusercontent.com",
	Subject:             "https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v*",
	Trigger:             "push",
	SourceRepositoryURI: "https://github.com/Velvet-Project/velvet-plugins",
	// Require RunnerEnvironment "github-hosted" once publishing moves off self-hosted runners.
}}

var (
	ErrMissingBundle    = errors.New("signature bundle is missing")
	ErrInvalidSignature = errors.New("signature does not verify")
	ErrWrongSigner      = errors.New("signature is not from an allowed signer")
)

// Signer is the verified certificate identity and the build claims the
// allowed identities check.
type Signer struct {
	Issuer              string `json:"issuer"`
	Subject             string `json:"subject"`
	Trigger             string `json:"trigger,omitempty"`
	SourceRepositoryURI string `json:"sourceRepositoryUri,omitempty"`
}

// Verifier checks bundles against one trusted root and identity list. It
// makes no network calls.
type Verifier struct {
	verifier   *verify.Verifier
	identities []Identity
}

// NewPublicGood verifies against the embedded public-good trusted root.
func NewPublicGood(identities []Identity) (*Verifier, error) {
	return New(publicGoodRoot, identities)
}

// New verifies against trustedRoot (trusted_root.json).
func New(trustedRoot []byte, identities []Identity) (*Verifier, error) {
	if len(identities) == 0 {
		return nil, errors.New("no signer identities")
	}
	for _, identity := range identities {
		if identity.Issuer == "" || strings.TrimSuffix(identity.Subject, "*") == "" {
			return nil, errors.New("invalid signer identity")
		}
	}
	material, err := root.NewTrustedRootFromJSON(trustedRoot)
	if err != nil {
		return nil, fmt.Errorf("read trusted root: %w", err)
	}
	// A tlog entry is required; its integrated time or a TSA timestamp
	// dates the short-lived Fulcio certificate.
	verifier, err := verify.NewVerifier(material, verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		return nil, err
	}
	return &Verifier{verifier: verifier, identities: append([]Identity(nil), identities...)}, nil
}

// Verify checks that bundleJSON signs artifact, with an inclusion proof in a
// trusted log and a certificate from an allowed identity.
func (v *Verifier) Verify(bundleJSON, artifact []byte) (Signer, error) {
	if len(bundleJSON) == 0 {
		return Signer{}, ErrMissingBundle
	}
	var parsed bundle.Bundle
	if err := parsed.UnmarshalJSON(bundleJSON); err != nil {
		return Signer{}, fmt.Errorf("%w: %w", ErrInvalidSignature, err)
	}
	entries, err := parsed.TlogEntries()
	if err != nil || len(entries) == 0 {
		return Signer{}, fmt.Errorf("%w: no transparency log entry", ErrInvalidSignature)
	}
	for _, entry := range entries {
		if !entry.HasInclusionProof() {
			return Signer{}, fmt.Errorf("%w: no inclusion proof", ErrInvalidSignature)
		}
	}
	// Identity is checked below so a wrong signer reads differently from a
	// bad signature.
	result, err := v.verifier.Verify(&parsed, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(artifact)),
		verify.WithoutIdentitiesUnsafe()))
	if err != nil {
		return Signer{}, fmt.Errorf("%w: %w", ErrInvalidSignature, err)
	}
	if result.Signature == nil || result.Signature.Certificate == nil {
		return Signer{}, fmt.Errorf("%w: no certificate", ErrInvalidSignature)
	}
	certificate := result.Signature.Certificate
	trigger := certificate.BuildTrigger
	if trigger == "" {
		trigger = certificate.GithubWorkflowTrigger
	}
	signer := Signer{Issuer: certificate.Issuer, Subject: certificate.SubjectAlternativeName, Trigger: trigger,
		SourceRepositoryURI: certificate.SourceRepositoryURI}
	for _, identity := range v.identities {
		if identity.matches(signer) {
			return signer, nil
		}
	}
	return signer, ErrWrongSigner
}

func (identity Identity) matches(signer Signer) bool {
	if signer.Issuer != identity.Issuer ||
		(identity.Trigger != "" && signer.Trigger != identity.Trigger) ||
		(identity.SourceRepositoryURI != "" && signer.SourceRepositoryURI != identity.SourceRepositoryURI) {
		return false
	}
	if prefix, ok := strings.CutSuffix(identity.Subject, "*"); ok {
		return len(signer.Subject) > len(prefix) && strings.HasPrefix(signer.Subject, prefix)
	}
	return signer.Subject == identity.Subject
}
