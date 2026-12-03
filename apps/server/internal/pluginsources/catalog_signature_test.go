package pluginsources_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

const officialBase = "https://plugins.example.test/official/"

var install010 = pluginsources.InstallRequest{SourceID: pluginsources.OfficialID, ExtensionID: pluginID, Version: "0.1.0"}

// signatureStates lists each available version's signature by source.
func signatureStates(t *testing.T, f fixture) map[string]*pluginsources.Signature {
	t.Helper()
	available, err := f.catalog.Available(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]*pluginsources.Signature{}
	for _, item := range available.Items {
		for _, version := range item.Versions {
			states[item.SourceID+" "+version.Version] = version.Signature
		}
	}
	return states
}

func installedFixture(version string) extensions.Installation {
	return extensions.Installation{Manifest: extensions.Manifest{ID: pluginID, Version: version},
		Origin: extensions.OfficialOrigin(pluginsources.OfficialID, releaseSigner.Subject), State: extensions.StateEnabled}
}

func TestOfficialInstallVerifiesSignaturesAndListsTheSigner(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publish(t, officialURL, "0.9.0", map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0")})
	state := signatureStates(t, f)["official 0.1.0"]
	if state == nil || state.Status != pluginsources.SignatureVerified || state.Signer != releaseSigner.Subject {
		t.Fatalf("signature state: %#v", state)
	}
	if _, err := f.catalog.Install(context.Background(), install010); err != nil {
		t.Fatal(err)
	}
}

func TestOfficialInstallRefusesBadPackageSignatures(t *testing.T) {
	other := signtest.New(t)
	for name, test := range map[string]struct {
		bundle func(f fixture, body []byte) []byte
		want   error
	}{
		"tampered package": {func(f fixture, _ []byte) []byte {
			return f.authority.Sign(t, releaseSigner, []byte("other package"))
		}, pluginsign.ErrInvalidSignature},
		"wrong identity": {func(f fixture, body []byte) []byte {
			return f.authority.Sign(t, pluginsign.Signer{Issuer: releaseSigner.Issuer,
				Subject: "https://github.com/someone/fork/.github/workflows/release.yml@refs/tags/v1.0.0"}, body)
		}, pluginsign.ErrWrongSigner},
		"wrong issuer": {func(f fixture, body []byte) []byte {
			return f.authority.Sign(t, pluginsign.Signer{Issuer: "https://issuer.example.test", Subject: releaseSigner.Subject}, body)
		}, pluginsign.ErrWrongSigner},
		"missing tlog entry": {func(f fixture, body []byte) []byte {
			return f.authority.Sign(t, releaseSigner, body, signtest.Options{NoTlogEntry: true})
		}, pluginsign.ErrInvalidSignature},
		"untrusted root": {func(_ fixture, body []byte) []byte {
			return other.Sign(t, releaseSigner, body)
		}, pluginsign.ErrInvalidSignature},
		"missing bundle": {func(fixture, []byte) []byte { return nil }, pluginsign.ErrMissingBundle},
	} {
		f := newFixture(t, "1.0.0")
		body := extensionPackage(t, pluginID, "0.1.0")
		f.publish(t, officialURL, "0.9.0", map[string][]byte{"0.1.0": body})
		if bundle := test.bundle(f, body); bundle != nil {
			f.fetcher.Serve(officialBase+"0.1.0.vpkg.sigstore.json", bundle)
		} else {
			f.fetcher.Unserve(officialBase + "0.1.0.vpkg.sigstore.json")
		}
		_, err := f.catalog.Install(context.Background(), install010)
		if !errors.Is(err, test.want) || len(f.installer.actions) != 0 {
			t.Errorf("%s: err=%v actions=%v", name, err, f.installer.actions)
		}
	}
}

func TestOfficialIndexSignatureFailuresListTheReasonAndBlockInstalls(t *testing.T) {
	for name, test := range map[string]struct {
		bundle func(f fixture, index []byte) []byte
		status string
		signer string
		want   error
	}{
		"tampered index": {func(f fixture, _ []byte) []byte {
			return f.authority.Sign(t, releaseSigner, []byte("{}"))
		}, pluginsources.SignatureInvalid, "", pluginsign.ErrInvalidSignature},
		"wrong identity": {func(f fixture, index []byte) []byte {
			return f.authority.Sign(t, pluginsign.Signer{Issuer: releaseSigner.Issuer, Subject: "https://example.test/ci"}, index)
		}, pluginsources.SignatureUntrustedSigner, "https://example.test/ci", pluginsign.ErrWrongSigner},
		"unsigned index": {nil, pluginsources.SignatureUnsigned, "", pluginsign.ErrMissingBundle},
	} {
		f := newFixture(t, "1.0.0")
		f.publish(t, officialURL, "0.9.0", map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0"),
			"0.2.0": extensionPackage(t, pluginID, "0.2.0")})
		index, err := f.fetcher.Fetch(context.Background(), officialURL, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		f.installer.installed = append(f.installer.installed, installedFixture("0.1.0"))
		if test.bundle == nil {
			f.fetcher.Unserve(officialURL + ".sigstore.json")
		} else {
			f.fetcher.Serve(officialURL+".sigstore.json", test.bundle(f, index))
		}
		available, err := f.catalog.Available(context.Background())
		if err != nil || len(available.Items) != 1 || available.Items[0].UpdateAvailable {
			t.Fatalf("%s: an unverified index must stay listed without offering updates: %#v %v", name, available, err)
		}
		for _, version := range available.Items[0].Versions {
			if version.Signature == nil || version.Signature.Status != test.status || version.Signature.Signer != test.signer {
				t.Errorf("%s: version %s signature %#v", name, version.Version, version.Signature)
			}
		}
		request := install010
		request.Version = "0.2.0"
		if _, err := f.catalog.Install(context.Background(), request); !errors.Is(err, test.want) || len(f.installer.actions) != 0 {
			t.Errorf("%s: upgrade err=%v actions=%v", name, err, f.installer.actions)
		}
	}
}

func TestUnsignedOfficialVersionsAreListedButNotInstallable(t *testing.T) {
	f := newFixture(t, "1.0.0")
	signed, unsigned := extensionPackage(t, pluginID, "0.2.0"), extensionPackage(t, pluginID, "0.1.0")
	f.fetcher.Serve(officialBase+"0.1.0.vpkg", unsigned)
	f.fetcher.Serve(officialBase+"0.2.0.vpkg", signed)
	f.fetcher.Serve(officialBase+"0.2.0.vpkg.sigstore.json", f.authority.Sign(t, releaseSigner, signed))
	released := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	f.serveSignedIndex(t, officialURL, pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: []pluginsources.Plugin{{
		ID: pluginID, Name: "User data", Versions: []pluginsources.Version{
			{Version: "0.1.0", MinServerVersion: "0.9.0", URL: "0.1.0.vpkg", SHA256: checksum(unsigned), ReleasedAt: released},
			{Version: "0.2.0", MinServerVersion: "0.9.0", URL: "0.2.0.vpkg", SHA256: checksum(signed), ReleasedAt: released,
				SigstoreBundle: "0.2.0.vpkg.sigstore.json"},
		}}}})
	states := signatureStates(t, f)
	if states["official 0.1.0"].Status != pluginsources.SignatureUnsigned ||
		states["official 0.2.0"].Status != pluginsources.SignatureVerified {
		t.Fatalf("per-version states: %#v %#v", states["official 0.1.0"], states["official 0.2.0"])
	}
	if _, err := f.catalog.Install(context.Background(), install010); !errors.Is(err, pluginsign.ErrMissingBundle) {
		t.Fatalf("unsigned version: %v", err)
	}
	request := install010
	request.Version = "0.2.0"
	if _, err := f.catalog.Install(context.Background(), request); err != nil {
		t.Fatalf("signed version beside an unsigned one: %v", err)
	}
}

func TestThirdPartySourcesKeepTheChecksumCheckOnly(t *testing.T) {
	f := newFixture(t, "1.0.0")
	ctx := context.Background()
	body := extensionPackage(t, pluginID, "0.1.0")
	f.fetcher.Serve("https://community.example.test/0.1.0.vpkg", body)
	index, _ := json.Marshal(pluginsources.Index{SchemaVersion: "1", Name: "Community", Plugins: []pluginsources.Plugin{{
		ID: pluginID, Name: "User data", Versions: []pluginsources.Version{{Version: "0.1.0", MinServerVersion: "0.9.0",
			URL: "0.1.0.vpkg", SHA256: checksum(body), ReleasedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC),
			Signature: &pluginsources.Signature{Status: pluginsources.SignatureVerified}}}}}})
	f.fetcher.Serve(communityURL, index)
	if _, err := f.catalog.Sources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AddPluginSource(ctx, "community", communityURL); err != nil {
		t.Fatal(err)
	}
	if state, listed := signatureStates(t, f)["community 0.1.0"]; !listed || state != nil {
		t.Fatalf("a third-party version must carry no signature state, even one its index claims: %#v", state)
	}
	if _, err := f.catalog.Install(ctx, pluginsources.InstallRequest{SourceID: "community", ExtensionID: pluginID,
		Version: "0.1.0"}); err != nil {
		t.Fatal(err)
	}
}
