package pluginsources

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
)

// SignatureVerifier checks Sigstore bundles on the official source.
// Third-party sources keep the SHA-256 check only.
type SignatureVerifier interface {
	Verify(bundle, artifact []byte) (pluginsign.Signer, error)
}

// Signature states of an official version.
const (
	SignatureVerified        = "verified"
	SignatureUnsigned        = "unsigned"
	SignatureInvalid         = "invalid"
	SignatureUntrustedSigner = "untrusted_signer"
)

// Signature is an official version's signature state: the index bundle's
// result, and whether the version names a package bundle. The package bundle
// itself is verified at install.
type Signature struct {
	Status string `json:"status"`
	Signer string `json:"signer,omitempty"`
}

// signatureError reports whether err is a signature failure rather than a
// source failure.
func signatureError(err error) bool {
	return errors.Is(err, pluginsign.ErrMissingBundle) || errors.Is(err, pluginsign.ErrInvalidSignature) ||
		errors.Is(err, pluginsign.ErrWrongSigner)
}

func signatureState(err error, signer pluginsign.Signer) *Signature {
	switch {
	case err == nil:
		return &Signature{Status: SignatureVerified, Signer: signer.Subject}
	case errors.Is(err, pluginsign.ErrMissingBundle):
		return &Signature{Status: SignatureUnsigned}
	case errors.Is(err, pluginsign.ErrWrongSigner):
		return &Signature{Status: SignatureUntrustedSigner, Signer: signer.Subject}
	default:
		return &Signature{Status: SignatureInvalid}
	}
}

// verifySignature fetches the bundle at location and verifies it over
// artifact. A 404 is a missing bundle.
func (catalog *Catalog) verifySignature(ctx context.Context, location string, artifact []byte) (pluginsign.Signer, error) {
	if location == "" {
		return pluginsign.Signer{}, pluginsign.ErrMissingBundle
	}
	if catalog.signatures == nil {
		return pluginsign.Signer{}, fmt.Errorf("%w: no verifier", pluginsign.ErrInvalidSignature)
	}
	if err := catalog.policy.ValidateURL(location); err != nil {
		return pluginsign.Signer{}, err
	}
	bundle, err := catalog.fetcher.Fetch(ctx, location, pluginsign.MaxBundleBytes)
	if errors.Is(err, ErrDocumentNotFound) {
		return pluginsign.Signer{}, pluginsign.ErrMissingBundle
	}
	if err != nil {
		return pluginsign.Signer{}, err
	}
	return catalog.signatures.Verify(bundle, artifact)
}

// signIndex verifies the official index against the bundle beside it and
// marks every version. A signature failure keeps the index listed, with the
// reason, and blocks installs; any other failure fails the source.
func (catalog *Catalog) signIndex(ctx context.Context, raw string, body []byte, index *Index) error {
	location, err := url.Parse(raw)
	if err != nil {
		return ErrInvalidSource
	}
	location.Path += pluginsign.BundleSuffix
	location.RawPath = ""
	signer, err := catalog.verifySignature(ctx, location.String(), body)
	if err != nil && !signatureError(err) {
		return err
	}
	if err != nil {
		index.signatureErr = fmt.Errorf("official index: %w", err)
	}
	for i := range index.Plugins {
		for j := range index.Plugins[i].Versions {
			version := &index.Plugins[i].Versions[j]
			version.Signature = signatureState(err, signer)
			if err == nil && version.SigstoreBundle == "" {
				version.Signature = &Signature{Status: SignatureUnsigned}
			}
		}
	}
	return nil
}
