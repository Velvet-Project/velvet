package pluginsign_test

import (
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
)

const (
	issuer     = "https://token.actions.githubusercontent.com"
	workflow   = "https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/"
	repository = "https://github.com/Velvet-Project/velvet-plugins"
)

var release = pluginsign.Signer{Issuer: issuer, Subject: workflow + "v1.2.0", Trigger: "push", SourceRepositoryURI: repository}

// releaseWith is release with changes applied.
func releaseWith(change func(*pluginsign.Signer)) pluginsign.Signer {
	signer := release
	change(&signer)
	return signer
}

func TestVerifyAcceptsTheReleaseWorkflowOnAnyVersionTag(t *testing.T) {
	authority := signtest.New(t)
	verifier := authority.Verifier(t, pluginsign.OfficialIdentities...)
	artifact := []byte("package bytes")
	for _, tag := range []string{"v1.2.0", "v2.0.0-rc.1"} {
		signer := releaseWith(func(signer *pluginsign.Signer) { signer.Subject = workflow + tag })
		got, err := verifier.Verify(authority.Sign(t, signer, artifact), artifact)
		if err != nil || got != signer {
			t.Fatalf("%s: %#v %v", tag, got, err)
		}
	}
}

func TestVerifyRejects(t *testing.T) {
	authority := signtest.New(t)
	verifier := authority.Verifier(t, pluginsign.OfficialIdentities...)
	artifact := []byte("package bytes")
	other := signtest.New(t)
	for name, test := range map[string]struct {
		bundle []byte
		want   error
	}{
		"missing bundle":   {nil, pluginsign.ErrMissingBundle},
		"tampered":         {authority.Sign(t, release, []byte("other bytes")), pluginsign.ErrInvalidSignature},
		"not a bundle":     {[]byte(`{"mediaType":"x"}`), pluginsign.ErrInvalidSignature},
		"untrusted CA":     {other.Sign(t, release, artifact), pluginsign.ErrInvalidSignature},
		"no tlog entry":    {authority.Sign(t, release, artifact, signtest.Options{NoTlogEntry: true}), pluginsign.ErrInvalidSignature},
		"no proof":         {authority.Sign(t, release, artifact, signtest.Options{NoInclusionProof: true}), pluginsign.ErrInvalidSignature},
		"branch ref":       {authority.Sign(t, pluginsign.Signer{Issuer: issuer, Subject: workflow[:len(workflow)-5] + "heads/main"}, artifact), pluginsign.ErrWrongSigner},
		"bare tag prefix":  {authority.Sign(t, pluginsign.Signer{Issuer: issuer, Subject: workflow + "x1"}, artifact), pluginsign.ErrWrongSigner},
		"other repository": {authority.Sign(t, pluginsign.Signer{Issuer: issuer, Subject: "https://github.com/someone/velvet-plugins/.github/workflows/release.yml@refs/tags/v1.0.0"}, artifact), pluginsign.ErrWrongSigner},
		"wrong issuer":     {authority.Sign(t, pluginsign.Signer{Issuer: "https://issuer.example.test", Subject: release.Subject}, artifact), pluginsign.ErrWrongSigner},
		"manual trigger": {authority.Sign(t, releaseWith(func(signer *pluginsign.Signer) { signer.Trigger = "workflow_dispatch" }), artifact),
			pluginsign.ErrWrongSigner},
		"pull request trigger": {authority.Sign(t, releaseWith(func(signer *pluginsign.Signer) { signer.Trigger = "pull_request_target" }), artifact),
			pluginsign.ErrWrongSigner},
		"no trigger claim": {authority.Sign(t, releaseWith(func(signer *pluginsign.Signer) { signer.Trigger = "" }), artifact),
			pluginsign.ErrWrongSigner},
		"fork source repository": {authority.Sign(t, releaseWith(func(signer *pluginsign.Signer) {
			signer.SourceRepositoryURI = "https://github.com/someone/velvet-plugins"
		}), artifact), pluginsign.ErrWrongSigner},
		"no source repository claim": {authority.Sign(t, releaseWith(func(signer *pluginsign.Signer) { signer.SourceRepositoryURI = "" }), artifact),
			pluginsign.ErrWrongSigner},
	} {
		if _, err := verifier.Verify(test.bundle, artifact); !errors.Is(err, test.want) {
			t.Errorf("%s: got %v, want %v", name, err, test.want)
		}
	}
}

func TestVerifyAllowsAnyListedIdentity(t *testing.T) {
	authority := signtest.New(t)
	moved := pluginsign.Identity{Issuer: "https://ci.example.test", Subject: "https://ci.example.test/velvet/release"}
	verifier := authority.Verifier(t, append([]pluginsign.Identity{moved}, pluginsign.OfficialIdentities...)...)
	artifact := []byte("index")
	for _, signer := range []pluginsign.Signer{release, {Issuer: moved.Issuer, Subject: moved.Subject}} {
		if _, err := verifier.Verify(authority.Sign(t, signer, artifact), artifact); err != nil {
			t.Fatalf("%#v: %v", signer, err)
		}
	}
}

func TestEmbeddedTrustedRootLoads(t *testing.T) {
	if _, err := pluginsign.NewPublicGood(pluginsign.OfficialIdentities); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginsign.NewPublicGood(nil); err == nil {
		t.Fatal("empty identity list was accepted")
	}
}
