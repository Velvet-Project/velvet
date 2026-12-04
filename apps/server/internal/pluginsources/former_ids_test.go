package pluginsources_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

const (
	formerID  = "app.velvet.renamed"
	renamedID = "app.velvetproject.renamed"
)

// publishRenamed serves an index offering renamedID 2.0.0 with formerIDs.
func (f fixture) publishRenamed(t *testing.T, indexURL string, signed bool, formerIDs []string) {
	t.Helper()
	base := indexURL[:strings.LastIndex(indexURL, "/")+1]
	body := extensionPackage(t, renamedID, "2.0.0")
	version := pluginsources.Version{Version: "2.0.0", MinServerVersion: "0.9.0", URL: "renamed-2.0.0.vpkg",
		SHA256: checksum(body), ReleasedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	if signed {
		f.authority.ServeSigned(t, f.fetcher, base+"renamed-2.0.0.vpkg", body)
		version.SigstoreBundle = "renamed-2.0.0.vpkg.sigstore.json"
	} else {
		f.fetcher.Serve(base+"renamed-2.0.0.vpkg", body)
	}
	index := pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: []pluginsources.Plugin{{ID: renamedID,
		Name: "Renamed", Description: "Test", FormerIDs: formerIDs, Versions: []pluginsources.Version{version}}}}
	if signed {
		f.serveSignedIndex(t, indexURL, index)
		return
	}
	payload, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	f.fetcher.Serve(indexURL, payload)
}

func TestAnInstallationUnderAFormerIDIsTheSamePlugin(t *testing.T) {
	f := newFixture(t, "1.0.0")
	ctx := context.Background()
	f.installer.installed = []extensions.Installation{{Manifest: extensions.Manifest{ID: formerID, Version: "1.0.0"},
		Origin: extensions.OfficialOrigin(pluginsources.OfficialID, "signer")}}
	f.publishRenamed(t, officialURL, true, []string{formerID})
	available, err := f.catalog.Available(ctx)
	if err != nil || len(available.Items) != 1 || available.Items[0].InstalledVersion != "1.0.0" ||
		!available.Items[0].UpdateAvailable {
		t.Fatalf("the former installation was not recognized: %#v %v", available, err)
	}
	_, err = f.catalog.Install(ctx, pluginsources.InstallRequest{SourceID: pluginsources.OfficialID,
		ExtensionID: renamedID, Version: "2.0.0"})
	if !errors.Is(err, extensions.ErrConflict) || len(f.installer.actions) != 0 {
		t.Fatalf("a second copy was installed beside the former one: %v %v", err, f.installer.actions)
	}
}

func TestOnlyAFirstPartyIndexNamesFormerIDs(t *testing.T) {
	f := newFixture(t, "1.0.0")
	ctx := context.Background()
	f.installer.installed = []extensions.Installation{{Manifest: extensions.Manifest{ID: formerID, Version: "1.0.0"},
		Origin: extensions.OfficialOrigin(pluginsources.OfficialID, "signer")}}
	f.serveSignedIndex(t, officialURL, pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: []pluginsources.Plugin{}})
	if _, err := f.catalog.Sources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AddPluginSource(ctx, "community", communityURL); err != nil {
		t.Fatal(err)
	}
	f.publishRenamed(t, communityURL, false, []string{formerID})
	available, err := f.catalog.Available(ctx)
	if err != nil || len(available.Items) != 1 || available.Items[0].InstalledVersion != "" ||
		len(available.Items[0].FormerIDs) != 0 {
		t.Fatalf("a third-party index claimed an official installation: %#v %v", available, err)
	}
}

func TestIndexRejectsAmbiguousFormerIDs(t *testing.T) {
	for name, plugins := range map[string][]pluginsources.Plugin{
		"former ID of another plugin": {
			{ID: "app.velvetproject.one", FormerIDs: []string{"app.velvetproject.two"}},
			{ID: "app.velvetproject.two"},
		},
		"shared former ID": {
			{ID: "app.velvetproject.one", FormerIDs: []string{"app.velvet.one"}},
			{ID: "app.velvetproject.two", FormerIDs: []string{"app.velvet.one"}},
		},
		"own ID": {{ID: "app.velvetproject.one", FormerIDs: []string{"app.velvetproject.one"}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "1.0.0")
			for index := range plugins {
				plugins[index].Name, plugins[index].Description = "Plugin", "Test"
				plugins[index].Versions = []pluginsources.Version{{Version: "1.0.0", MinServerVersion: "0.9.0",
					URL: "one.vpkg", SHA256: strings.Repeat("a", 64), ReleasedAt: time.Now(),
					SigstoreBundle: "one.vpkg.sigstore.json"}}
			}
			f.serveSignedIndex(t, officialURL, pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: plugins})
			if _, err := f.catalog.Available(context.Background()); err == nil {
				t.Fatal("an index with ambiguous former IDs was read")
			}
		})
	}
}

func TestAnIndexFromBeforeTheMoveMatchesMovedInstallations(t *testing.T) {
	f := newFixture(t, "1.0.0")
	ctx := context.Background()
	f.installer.installed = []extensions.Installation{{Manifest: extensions.Manifest{ID: renamedID, Version: "1.0.0"},
		Origin: extensions.OfficialOrigin(pluginsources.OfficialID, "signer")}}
	base := officialURL[:strings.LastIndex(officialURL, "/")+1]
	body := extensionPackage(t, formerID, "1.1.0")
	f.authority.ServeSigned(t, f.fetcher, base+"legacy-1.1.0.vpkg", body)
	f.serveSignedIndex(t, officialURL, pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: []pluginsources.Plugin{{
		ID: formerID, Name: "Renamed", Description: "Test", Versions: []pluginsources.Version{{Version: "1.1.0",
			MinServerVersion: "0.9.0", URL: "legacy-1.1.0.vpkg", SHA256: checksum(body),
			ReleasedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), SigstoreBundle: "legacy-1.1.0.vpkg.sigstore.json"}}}}})
	available, err := f.catalog.Available(ctx)
	if err != nil || len(available.Items) != 1 || available.Items[0].ID != renamedID ||
		available.Items[0].InstalledVersion != "1.0.0" || !available.Items[0].UpdateAvailable {
		t.Fatalf("the legacy entry did not match the moved installation: %#v %v", available, err)
	}
	installed, err := f.catalog.Install(ctx, pluginsources.InstallRequest{SourceID: pluginsources.OfficialID,
		ExtensionID: renamedID, Version: "1.1.0"})
	if err != nil || installed.Manifest.ID != renamedID || len(f.installer.actions) != 1 ||
		f.installer.actions[0] != "upgrade 1.1.0" {
		t.Fatalf("the legacy package did not update the moved plugin: %#v %v %v", installed, err, f.installer.actions)
	}
}
