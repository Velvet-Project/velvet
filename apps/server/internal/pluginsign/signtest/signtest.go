// Package signtest makes real Sigstore bundles from a local test CA and log,
// with a matching trusted root, so tests run without the network.
package signtest

import (
	"encoding/base64"
	"encoding/hex"
	"testing"

	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/tlog"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
)

// Release is the plugins release workflow's identity on a version tag.
var Release = pluginsign.Signer{Issuer: "https://token.actions.githubusercontent.com",
	Subject: "https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v1.0.0"}

// Server serves documents, like pluginsources.MemoryFetcher.
type Server interface {
	Serve(url string, body []byte)
}

// Authority is a test Fulcio CA and Rekor log.
type Authority struct {
	virtual *ca.VirtualSigstore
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
	logs := map[string]*root.TransparencyLog{}
	for id, log := range virtual.RekorLogs() {
		copied := *log
		// The trusted root stores the raw key ID.
		if copied.ID, err = hex.DecodeString(id); err != nil {
			t.Fatal(err)
		}
		logs[id] = &copied
	}
	trusted, err := root.NewTrustedRoot(root.TrustedRootMediaType01, virtual.FulcioCertificateAuthorities(),
		virtual.CTLogs(), virtual.TimestampingAuthorities(), logs)
	if err != nil {
		t.Fatal(err)
	}
	body, err := trusted.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return &Authority{virtual: virtual, TrustedRoot: body}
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

// Sign returns a v0.3 bundle signing artifact as signer.
func (authority *Authority) Sign(t testing.TB, signer pluginsign.Signer, artifact []byte, options ...Options) []byte {
	t.Helper()
	var option Options
	if len(options) > 0 {
		option = options[0]
	}
	entity, err := authority.virtual.Sign(signer.Subject, signer.Issuer, artifact)
	if err != nil {
		t.Fatal(err)
	}
	verification, _ := entity.VerificationContent()
	content, _ := entity.SignatureContent()
	signature := content.MessageSignatureContent()
	entries, _ := entity.TlogEntries()
	material := &protobundle.VerificationMaterial{Content: &protobundle.VerificationMaterial_Certificate{
		Certificate: &protocommon.X509Certificate{RawBytes: verification.(*bundle.Certificate).Certificate().Raw}}}
	if !option.NoTlogEntry {
		material.TlogEntries = []*protorekor.TransparencyLogEntry{authority.logEntry(t, entries[0], !option.NoInclusionProof)}
	}
	media, err := bundle.MediaTypeString("0.3")
	if err != nil {
		t.Fatal(err)
	}
	body, err := protojson.Marshal(&protobundle.Bundle{MediaType: media, VerificationMaterial: material,
		Content: &protobundle.Bundle_MessageSignature{MessageSignature: &protocommon.MessageSignature{
			MessageDigest: &protocommon.HashOutput{Algorithm: protocommon.HashAlgorithm_SHA2_256, Digest: signature.Digest()},
			Signature:     signature.Signature(),
		}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// logEntry rebuilds the virtual log's entry with its inclusion promise and,
// when asked, a one-leaf inclusion proof.
func (authority *Authority) logEntry(t testing.TB, entry *tlog.Entry, proof bool) *protorekor.TransparencyLogEntry {
	t.Helper()
	original := entry.TransparencyLogEntry()
	logID := original.GetLogId().GetKeyId()
	set, err := authority.virtual.RekorSignPayload(tlog.RekorPayload{
		Body:           base64.StdEncoding.EncodeToString(original.GetCanonicalizedBody()),
		IntegratedTime: original.GetIntegratedTime(), LogIndex: original.GetLogIndex(), LogID: hex.EncodeToString(logID),
	})
	if err != nil {
		t.Fatal(err)
	}
	result := &protorekor.TransparencyLogEntry{
		LogIndex: original.GetLogIndex(), LogId: &protocommon.LogId{KeyId: logID},
		KindVersion:       &protorekor.KindVersion{Kind: "hashedrekord", Version: "0.0.1"},
		IntegratedTime:    original.GetIntegratedTime(),
		InclusionPromise:  &protorekor.InclusionPromise{SignedEntryTimestamp: set},
		CanonicalizedBody: original.GetCanonicalizedBody(),
	}
	if proof {
		inclusion, err := authority.virtual.GetInclusionProof(original.GetCanonicalizedBody())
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
