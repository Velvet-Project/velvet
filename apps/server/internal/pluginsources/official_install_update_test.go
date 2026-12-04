package pluginsources_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

func (f *officialFixture) click(t *testing.T, sourceID, id, version string) (extensions.Installation, error) {
	t.Helper()
	return f.catalog.Install(context.Background(), pluginsources.InstallRequest{SourceID: sourceID,
		ExtensionID: id, Version: version})
}

func TestInstallAppliesAnOfficialUpdateAskingForNothingNew(t *testing.T) {
	for _, state := range []extensions.State{extensions.StateEnabled, extensions.StateDisabled} {
		t.Run(string(state), func(t *testing.T) {
			f := newOfficialFixture(t, true)
			f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
			if state == extensions.StateDisabled {
				if _, err := f.registry.Disable(context.Background(), upgradePluginID); err != nil {
					t.Fatal(err)
				}
			}
			f.publish(t, []release{{id: upgradePluginID, version: "1.1.0",
				body: upgradePackage(t, "1.1.0", runTasks, nil)}})

			item, err := f.click(t, pluginsources.OfficialID, upgradePluginID, "1.1.0")
			if err != nil {
				t.Fatalf("update: %v", err)
			}
			if item.Manifest.Version != "1.1.0" || item.State != state || item.PendingUpdate != nil ||
				len(item.GrantedPermissions) != 1 || item.GrantedPermissions[0] != extensions.PermissionTasksRun ||
				item.Origin.Kind != extensions.OriginOfficial {
				t.Fatalf("updated plugin = %#v", item)
			}
			if stored := f.get(t, upgradePluginID); stored.Manifest.Version != "1.1.0" || stored.State != state {
				t.Fatalf("stored plugin = %#v", stored)
			}
		})
	}
}

func TestInstallStagesAnOfficialUpdateAskingForMore(t *testing.T) {
	f := newOfficialFixture(t, true)
	before := f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	wider := []extensions.Permission{extensions.PermissionTasksRun, extensions.PermissionCatalogRead}
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", wider, nil)}})

	item, err := f.click(t, pluginsources.OfficialID, upgradePluginID, "1.1.0")
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if item.Manifest.Version != "1.0.0" || item.Digest != before.Digest || item.State != extensions.StateEnabled ||
		item.PendingUpdate == nil || item.PendingUpdate.Manifest.Version != "1.1.0" {
		t.Fatalf("staged plugin = %#v", item)
	}
}

// A plugin first installed from the bundle is first party too, so a click on
// the official source applies its update directly.
func TestInstallAppliesAnOfficialUpdateToABundledInstallation(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, extensions.BundledOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})

	item, err := f.click(t, pluginsources.OfficialID, upgradePluginID, "1.1.0")
	if err != nil || item.Manifest.Version != "1.1.0" || item.State != extensions.StateEnabled {
		t.Fatalf("update = %#v, %v", item, err)
	}
}

// deadlineInstaller records the deadline ApplyUpdate runs under.
type deadlineInstaller struct {
	*extensions.Registry
	applyLeft time.Duration
}

func (installer *deadlineInstaller) ApplyUpdate(ctx context.Context, origin extensions.Origin,
	manifest extensions.Manifest, executable []byte, digest string,
	grants []extensions.Permission) (extensions.Installation, error) {
	if deadline, ok := ctx.Deadline(); ok {
		installer.applyLeft = time.Until(deadline)
	}
	return installer.Registry.ApplyUpdate(ctx, origin, manifest, executable, digest, grants)
}

func TestInstallAppliesAnOfficialUpdateBeyondTheDownloadDeadline(t *testing.T) {
	f := newOfficialFixture(t, true)
	installer := &deadlineInstaller{Registry: f.registry}
	f.catalog = pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy:        pluginsources.Config{OfficialURL: officialURL, AutoUpdateOfficial: true},
		ServerVersion: "1.0.0", Sources: f.store, Fetcher: f.counter, Installer: installer,
		Signatures: f.authority.Verifier(t, pluginsign.OfficialIdentities...),
	})
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})

	if item, err := f.click(t, pluginsources.OfficialID, upgradePluginID, "1.1.0"); err != nil ||
		item.Manifest.Version != "1.1.0" {
		t.Fatalf("update = %#v, %v", item, err)
	}
	if installer.applyLeft <= pluginsources.DownloadTimeout {
		t.Fatalf("the update ran with %s left, within the download deadline of %s", installer.applyLeft,
			pluginsources.DownloadTimeout)
	}
}

func TestInstallSendsOtherUpdatesToReview(t *testing.T) {
	t.Run("downgrade", func(t *testing.T) {
		f := newOfficialFixture(t, true)
		f.install(t, officialOrigin(), upgradePackage(t, "1.1.0", runTasks, nil), true, runTasks)
		f.publish(t, []release{{id: upgradePluginID, version: "1.0.0",
			body: upgradePackage(t, "1.0.0", runTasks, nil)}})
		awaitsReview(t, f, pluginsources.OfficialID, upgradePluginID, "1.0.0")
	})
	t.Run("switched off", func(t *testing.T) {
		f := newOfficialFixture(t, false)
		f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
		f.publish(t, []release{{id: upgradePluginID, version: "1.1.0",
			body: upgradePackage(t, "1.1.0", runTasks, nil)}})
		awaitsReview(t, f, pluginsources.OfficialID, upgradePluginID, "1.1.0")
	})
	t.Run("third-party source", func(t *testing.T) {
		f := newOfficialFixture(t, true)
		third := upgradeManifest("1.0.0", runTasks, nil)
		third.ID = "com.example.notes"
		f.install(t, extensions.ThirdPartyOrigin("community"), packageFor(t, third), true, runTasks)
		next := upgradeManifest("1.1.0", runTasks, nil)
		next.ID = third.ID
		f.publishCommunity(t, next.ID, "1.1.0", packageFor(t, next))
		awaitsReview(t, f, "community", next.ID, "1.1.0")
	})
}

func TestInstallKeepsInstallerErrorsOfAnOfficialUpdate(t *testing.T) {
	f := newOfficialFixture(t, true)
	third := upgradeManifest("1.0.0", runTasks, nil)
	third.ID = "com.example.notes"
	f.install(t, extensions.ThirdPartyOrigin("community"), packageFor(t, third), true, runTasks)
	next := upgradeManifest("1.1.0", runTasks, nil)
	next.ID = third.ID
	f.publish(t, []release{{id: next.ID, version: "1.1.0", body: packageFor(t, next)}})

	_, err := f.click(t, pluginsources.OfficialID, next.ID, "1.1.0")
	if !errors.Is(err, pluginsources.ErrInstaller) || !errors.Is(err, extensions.ErrOriginMismatch) {
		t.Fatalf("cross-origin update error = %v", err)
	}
	if item := f.get(t, next.ID); item.Manifest.Version != "1.0.0" || item.State != extensions.StateEnabled {
		t.Fatalf("plugin after a refused update = %#v", item)
	}
}

func awaitsReview(t *testing.T, f *officialFixture, sourceID, id, version string) {
	t.Helper()
	item, err := f.click(t, sourceID, id, version)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if item.Manifest.Version != version || item.State != extensions.StateAwaitingReview || item.PendingUpdate != nil {
		t.Fatalf("plugin = %#v, want %s awaiting review", item, version)
	}
}

// publishCommunity serves an unsigned third-party index offering one version
// and adds its source.
func (f *officialFixture) publishCommunity(t *testing.T, id, version string, body []byte) {
	t.Helper()
	ctx := context.Background()
	name := id + "-" + version + ".vpkg"
	f.fetcher.Serve("https://community.example.test/"+name, body)
	index, err := json.Marshal(pluginsources.Index{SchemaVersion: "1", Name: "Community", Plugins: []pluginsources.Plugin{{
		ID: id, Name: id, Description: "Test", Versions: []pluginsources.Version{{Version: version,
			MinServerVersion: "0.9.0", URL: name, SHA256: checksum(body),
			ReleasedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.fetcher.Serve(communityURL, index)
	if _, err := f.catalog.Sources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AddPluginSource(ctx, "community", communityURL); err != nil {
		t.Fatal(err)
	}
}
