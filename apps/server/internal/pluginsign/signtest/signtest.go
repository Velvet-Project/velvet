// Package signtest makes real Sigstore bundles from a local test CA and log,
// with a matching trusted root, so tests run without the network.
package signtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/url"
	"testing"
	"time"

	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/tlog"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
)

// Release is the plugins release workflow's identity on a version tag, run by
// a push to the plugins repository.
var Release = pluginsign.Signer{Issuer: "https://token.actions.githubusercontent.com",
	Subject:             "https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v1.0.0",
	Trigger:             "push",
	SourceRepositoryURI: "https://github.com/Velvet-Project/velvet-plugins"}

// Server serves documents, like pluginsources.MemoryFetcher.
type Server interface {
	Serve(url string, body []byte)
}

// Authority is a test Fulcio CA and Rekor log. The CA is its own, so its
// certificates can carry the build claims Fulcio adds; the log is sigstore-go's
// virtual one.
type Authority struct {
	virtual         *ca.VirtualSigstore
	intermediate    *x509.Certificate
	intermediateKey *ecdsa.PrivateKey
	logID           string
	// TrustedRoot is the trusted_root.json for this authority.
	TrustedRoot []byte
}

// Options change a bundle to exercise failures.
type Options struct {
	NoTlogEntry      bool
	NoInclusionProof bool
}

// New makes an authority valid for about an hour.
func New(t testing.TB) *Authority {
	t.Helper()
	virtual, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	rootCert, rootKey, err := ca.GenerateRootCa()
	if err != nil {
		t.Fatal(err)
	}
	intermediate, intermediateKey, err := ca.GenerateFulcioIntermediate(rootCert, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	logs := map[string]*root.TransparencyLog{}
	logID := ""
	for id, log := range virtual.RekorLogs() {
		copied := *log
		// The trusted root stores the raw key ID.
		if copied.ID, err = hex.DecodeString(id); err != nil {
			t.Fatal(err)
		}
		logs[id], logID = &copied, id
	}
	fulcio := []root.CertificateAuthority{&root.FulcioCertificateAuthority{Root: rootCert,
		Intermediates: []*x509.Certificate{intermediate}, ValidityPeriodStart: time.Now().Add(-time.Hour),
		ValidityPeriodEnd: time.Now().Add(time.Hour), URI: "https://fulcio.example.test"}}
	trusted, err := root.NewTrustedRoot(root.TrustedRootMediaType01, fulcio, virtual.CTLogs(),
		virtual.TimestampingAuthorities(), logs)
	if err != nil {
		t.Fatal(err)
	}
	body, err := trusted.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return &Authority{virtual: virtual, intermediate: intermediate, intermediateKey: intermediateKey, logID: logID,
		TrustedRoot: body}
}

// Verifier verifies against this authority.
func (authority *Authority) Verifier(t testing.TB, identities ...pluginsign.Identity) *pluginsign.Verifier {
	t.Helper()
	verifier, err := pluginsign.New(authority.TrustedRoot, identities)
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

// ServeSigned serves body at url and a Release bundle beside it.
func (authority *Authority) ServeSigned(t testing.TB, server Server, url string, body []byte) {
	t.Helper()
	server.Serve(url, body)
	server.Serve(url+pluginsign.BundleSuffix, authority.Sign(t, Release, body))
}

// Sign returns a v0.3 bundle signing artifact as signer, with a certificate
// carrying the signer's issuer, trigger and source repository claims.
func (authority *Authority) Sign(t testing.TB, signer pluginsign.Signer, artifact []byte, options ...Options) []byte {
	t.Helper()
	var option Options
	if len(options) > 0 {
		option = options[0]
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := authority.leafCertificate(t, signer, key)
	digest := sha256.Sum256(artifact)
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	material := &protobundle.VerificationMaterial{Content: &protobundle.VerificationMaterial_Certificate{
		Certificate: &protocommon.X509Certificate{RawBytes: leaf.Raw}}}
	if !option.NoTlogEntry {
		material.TlogEntries = []*protorekor.TransparencyLogEntry{
			authority.logEntry(t, hashedRekord(t, leaf, digest[:], signature), !option.NoInclusionProof)}
	}
	media, err := bundle.MediaTypeString("0.3")
	if err != nil {
		t.Fatal(err)
	}
	body, err := protojson.Marshal(&protobundle.Bundle{MediaType: media, VerificationMaterial: material,
		Content: &protobundle.Bundle_MessageSignature{MessageSignature: &protocommon.MessageSignature{
			MessageDigest: &protocommon.HashOutput{Algorithm: protocommon.HashAlgorithm_SHA2_256, Digest: digest[:]},
			Signature:     signature,
		}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// leafCertificate issues a short-lived code-signing certificate for signer,
// with its subject as the SAN and Fulcio's issuer and build claim extensions.
func (authority *Authority) leafCertificate(t testing.TB, signer pluginsign.Signer, key *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()
	derString := func(value string) []byte {
		encoded, err := asn1.MarshalWithParams(value, "utf8")
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	extensions := []pkix.Extension{
		{Id: certificate.OIDIssuer, Value: []byte(signer.Issuer)},
		{Id: certificate.OIDIssuerV2, Value: derString(signer.Issuer)},
	}
	if signer.Trigger != "" {
		extensions = append(extensions, pkix.Extension{Id: certificate.OIDGitHubWorkflowTrigger, Value: []byte(signer.Trigger)},
			pkix.Extension{Id: certificate.OIDBuildTrigger, Value: derString(signer.Trigger)})
	}
	if signer.SourceRepositoryURI != "" {
		extensions = append(extensions, pkix.Extension{Id: certificate.OIDSourceRepositoryURI,
			Value: derString(signer.SourceRepositoryURI)})
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: time.Now().Add(-time.Minute),
		NotAfter: time.Now().Add(10 * time.Minute), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning}, ExtraExtensions: extensions}
	if subject, err := url.Parse(signer.Subject); err == nil && subject.Scheme != "" {
		template.URIs = []*url.URL{subject}
	} else {
		template.EmailAddresses = []string{signer.Subject}
	}
	raw, err := x509.CreateCertificate(rand.Reader, template, authority.intermediate, &key.PublicKey, authority.intermediateKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

// hashedRekord is the log body Rekor records for a signed artifact digest.
func hashedRekord(t testing.TB, leaf *x509.Certificate, digest, signature []byte) []byte {
	t.Helper()
	type content struct {
		Content string `json:"content"`
	}
	body, err := json.Marshal(map[string]any{
		"apiVersion": "0.0.1", "kind": "hashedrekord",
		"spec": map[string]any{
			"data": map[string]any{"hash": map[string]string{"algorithm": "sha256", "value": hex.EncodeToString(digest)}},
			"signature": map[string]any{"content": base64.StdEncoding.EncodeToString(signature),
				"publicKey": content{Content: base64.StdEncoding.EncodeToString(
					pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw}))}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// logEntry records body in the virtual log with its inclusion promise and,
// when asked, a one-leaf inclusion proof.
func (authority *Authority) logEntry(t testing.TB, body []byte, proof bool) *protorekor.TransparencyLogEntry {
	t.Helper()
	logID, err := hex.DecodeString(authority.logID)
	if err != nil {
		t.Fatal(err)
	}
	integrated, index := time.Now().Unix(), int64(1000)
	set, err := authority.virtual.RekorSignPayload(tlog.RekorPayload{Body: base64.StdEncoding.EncodeToString(body),
		IntegratedTime: integrated, LogIndex: index, LogID: authority.logID})
	if err != nil {
		t.Fatal(err)
	}
	result := &protorekor.TransparencyLogEntry{
		LogIndex: index, LogId: &protocommon.LogId{KeyId: logID},
		KindVersion:       &protorekor.KindVersion{Kind: "hashedrekord", Version: "0.0.1"},
		IntegratedTime:    integrated,
		InclusionPromise:  &protorekor.InclusionPromise{SignedEntryTimestamp: set},
		CanonicalizedBody: body,
	}
	if proof {
		inclusion, err := authority.virtual.GetInclusionProof(body)
		if err != nil {
			t.Fatal(err)
		}
		rootHash, err := hex.DecodeString(*inclusion.RootHash)
		if err != nil {
			t.Fatal(err)
		}
		result.InclusionProof = &protorekor.InclusionProof{LogIndex: *inclusion.LogIndex, RootHash: rootHash,
			TreeSize: *inclusion.TreeSize, Checkpoint: &protorekor.Checkpoint{Envelope: *inclusion.Checkpoint}}
	}
	return result
}
