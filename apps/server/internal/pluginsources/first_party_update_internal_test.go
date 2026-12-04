package pluginsources

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

func TestNewestVersionSkipsRevokedAndUnsignedVersions(t *testing.T) {
	catalog := NewCatalog(CatalogConfig{ServerVersion: "dev"})
	item := extensions.Installation{Manifest: extensions.Manifest{ID: "app.velvetproject.example", Version: "1.0.0"}}
	verified := &Signature{Status: SignatureVerified}
	index := Index{Plugins: []Plugin{{ID: item.Manifest.ID, Versions: []Version{
		{Version: "1.1.0", SigstoreBundle: "1.1.0.vpkg.sigstore.json", Signature: verified},
		{Version: "1.2.0"},
		{Version: "1.3.0", SigstoreBundle: "1.3.0.vpkg.sigstore.json", Signature: verified, Revoked: true},
		// A bundle named by an index whose signature did not verify does not count.
		{Version: "1.1.5", SigstoreBundle: "1.1.5.vpkg.sigstore.json", Signature: &Signature{Status: SignatureInvalid}},
	}}}}
	for signed, want := range map[bool]string{false: "1.2.0", true: "1.1.0"} {
		if _, version, ok := catalog.newestVersion(index, item, signed); !ok || version.Version != want {
			t.Errorf("signed=%v: %s %v, want %s", signed, version.Version, ok, want)
		}
	}
	item.UpdateFailure = &extensions.UpdateFailure{Version: "1.1.0"}
	if _, version, ok := catalog.newestVersion(index, item, true); ok {
		t.Errorf("a failed version was offered again: %s", version.Version)
	}
}

type fakeUpdater struct{ applyErr error }

func (fakeUpdater) Upgrade(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error) {
	return extensions.Installation{}, nil
}

func (fakeUpdater) StageUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error) {
	return extensions.Installation{}, nil
}

func (updater fakeUpdater) ApplyUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string,
	[]extensions.Permission) (extensions.Installation, error) {
	return extensions.Installation{}, updater.applyErr
}

func TestApplyFirstPartyRecordsOnlyFailuresBeforeTheReplacement(t *testing.T) {
	ctx := context.Background()
	item := extensions.Installation{State: extensions.StateEnabled}
	replaced := fmt.Errorf("%w: activation", extensions.ErrUpdateFailed)
	for name, test := range map[string]struct {
		applyErr error
		outcome  UpdateOutcome
		reason   extensions.UpdateFailureCode
	}{
		"applied":            {nil, BundledUpgraded, ""},
		"refused before":     {extensions.ErrClientPluginSlugTaken, BundledFailed, extensions.UpdateStagingFailed},
		"failed after start": {replaced, BundledFailed, ""},
	} {
		outcome, reason, err := applyFirstParty(ctx, fakeUpdater{test.applyErr}, item, extensions.Origin{},
			extensions.Manifest{}, nil, "")
		if outcome != test.outcome || reason != test.reason || !errors.Is(err, test.applyErr) {
			t.Errorf("%s: %s %q %v", name, outcome, reason, err)
		}
	}
}
