package pluginsources_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

const officialOtherID = "app.velvetproject.other"

// release is one version an official index offers.
type release struct {
	id, version string
	body        []byte
	minServer   string // defaults to 0.9.0
	unsigned    bool   // no package bundle
	badChecksum bool
	badBundle   bool // a bundle signed over other bytes
}

type officialFixture struct {
	registry  *extensions.Registry
	catalog   *pluginsources.Catalog
	store     *memoryStore
	fetcher   *pluginsources.MemoryFetcher
	counter   *countingFetcher
	authority *signtest.Authority
	audited   []pluginsources.OfficialUpdateResult
}

func newOfficialFixture(t *testing.T, autoUpdate bool) *officialFixture {
	t.Helper()
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	f := &officialFixture{registry: registry, store: &memoryStore{}, authority: signtest.New(t),
		counter: &countingFetcher{MemoryFetcher: pluginsources.NewMemoryFetcher()}}
	f.fetcher = f.counter.MemoryFetcher
	f.catalog = pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy:        pluginsources.Config{OfficialURL: officialURL, AutoUpdateOfficial: autoUpdate},
		ServerVersion: "1.0.0", Sources: f.store, Fetcher: f.counter, Installer: registry,
		Signatures: f.authority.Verifier(t, pluginsign.OfficialIdentities...),
	})
	return f
}

// publish serves a signed official index offering releases, revoking revoked.
func (f *officialFixture) publish(t *testing.T, releases []release, revoked ...pluginsources.RevokedVersion) {
	t.Helper()
	base := officialURL[:strings.LastIndex(officialURL, "/")+1]
	index := pluginsources.Index{SchemaVersion: "1", Name: "Official", Revoked: revoked, Plugins: []pluginsources.Plugin{}}
	for _, item := range releases {
		name := item.id + "-" + item.version + ".vpkg"
		entry := pluginsources.Version{Version: item.version, MinServerVersion: "0.9.0", URL: name,
			SHA256: checksum(item.body), ReleasedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
		if item.minServer != "" {
			entry.MinServerVersion = item.minServer
		}
		if item.badChecksum {
			entry.SHA256 = checksum([]byte("other package"))
		}
		f.fetcher.Serve(base+name, item.body)
		if !item.unsigned {
			entry.SigstoreBundle = name + pluginsign.BundleSuffix
			signed := item.body
			if item.badBundle {
				signed = []byte("other package")
			}
			f.fetcher.Serve(base+entry.SigstoreBundle, f.authority.Sign(t, releaseSigner, signed))
		}
		found := false
		for i := range index.Plugins {
			if index.Plugins[i].ID == item.id {
				index.Plugins[i].Versions = append(index.Plugins[i].Versions, entry)
				found = true
			}
		}
		if !found {
			index.Plugins = append(index.Plugins, pluginsources.Plugin{ID: item.id, Name: item.id, Description: "Test",
				Versions: []pluginsources.Version{entry}})
		}
	}
	body, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	f.authority.ServeSigned(t, f.fetcher, officialURL, body)
}

// install installs body from origin and, when approve, approves it with grants.
func (f *officialFixture) install(t *testing.T, origin extensions.Origin, body []byte, approve bool,
	grants []extensions.Permission) extensions.Installation {
	t.Helper()
	ctx := context.Background()
	manifest, executable, digest, err := extensions.VerifyPackage(body)
	if err != nil {
		t.Fatal(err)
	}
	item, err := f.registry.Install(ctx, origin, manifest, executable, digest)
	if err != nil {
		t.Fatal(err)
	}
	if !approve {
		return item
	}
	if item, err = f.registry.Approve(ctx, manifest.ID, digest, grants); err != nil {
		t.Fatalf("approve installed version: %v", err)
	}
	return item
}

func officialOrigin() extensions.Origin {
	return extensions.OfficialOrigin(pluginsources.OfficialID, releaseSigner.Subject)
}

func (f *officialFixture) run(t *testing.T) []pluginsources.OfficialUpdateResult {
	t.Helper()
	results, err := f.catalog.UpdateOfficial(context.Background(), f.registry,
		func(_ context.Context, result pluginsources.OfficialUpdateResult) {
			f.audited = append(f.audited, result)
		})
	if err != nil {
		t.Fatalf("update official plugins: %v", err)
	}
	return results
}

func (f *officialFixture) get(t *testing.T, id string) extensions.Installation {
	t.Helper()
	items, err := f.registry.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Manifest.ID == id {
			return item
		}
	}
	t.Fatalf("%s is not installed: %#v", id, items)
	return extensions.Installation{}
}

func otherPackage(t *testing.T, version string) []byte {
	t.Helper()
	manifest := upgradeManifest(version, runTasks, nil)
	manifest.ID = officialOtherID
	return packageFor(t, manifest)
}

func hubPackage(t *testing.T, version string) []byte {
	t.Helper()
	return clientbundletest.Package(t, hubID, version, clientbundletest.Bundle(t, clientbundletest.Options{}))
}

func singleResult(t *testing.T, results []pluginsources.OfficialUpdateResult, id, from, to string,
	outcome pluginsources.UpdateOutcome) {
	t.Helper()
	if len(results) != 1 || results[0] != (pluginsources.OfficialUpdateResult{ExtensionID: id, FromVersion: from,
		ToVersion: to, Outcome: outcome}) {
		t.Fatalf("results = %#v, want %s %s→%s %s", results, id, from, to, outcome)
	}
}

func TestOfficialUpdateAppliesAVersionAskingForNothingNew(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})

	singleResult(t, f.run(t), upgradePluginID, "1.0.0", "1.1.0", pluginsources.BundledUpgraded)
	item := f.get(t, upgradePluginID)
	if item.Manifest.Version != "1.1.0" || item.State != extensions.StateEnabled || item.PendingUpdate != nil ||
		len(item.GrantedPermissions) != 1 || item.GrantedPermissions[0] != extensions.PermissionTasksRun ||
		item.Origin.Kind != extensions.OriginOfficial || item.Origin.Signer != releaseSigner.Subject {
		t.Fatalf("updated plugin = %#v", item)
	}
	if len(f.audited) != 1 || f.audited[0].Outcome != pluginsources.BundledUpgraded {
		t.Fatalf("audited = %#v", f.audited)
	}
}

func TestOfficialUpdateStagesAVersionAskingForMore(t *testing.T) {
	f := newOfficialFixture(t, true)
	before := f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	wider := []extensions.Permission{extensions.PermissionTasksRun, extensions.PermissionCatalogRead}
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", wider, nil)}})

	singleResult(t, f.run(t), upgradePluginID, "1.0.0", "1.1.0", pluginsources.BundledStagedForReview)
	item := f.get(t, upgradePluginID)
	if item.Manifest.Version != "1.0.0" || item.Digest != before.Digest || item.State != extensions.StateEnabled ||
		item.PendingUpdate == nil || item.PendingUpdate.Manifest.Version != "1.1.0" {
		t.Fatalf("staged plugin = %#v", item)
	}
	// A staged version is not downloaded again.
	calls := f.counter.calls.Load()
	if again := f.run(t); len(again) != 0 || f.counter.calls.Load()-calls != 2 {
		t.Fatalf("second run: %#v, %d fetches", again, f.counter.calls.Load()-calls)
	}
}

func TestOfficialUpdateKeepsADisabledPluginDisabled(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	if _, err := f.registry.Disable(context.Background(), upgradePluginID); err != nil {
		t.Fatal(err)
	}
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})

	singleResult(t, f.run(t), upgradePluginID, "1.0.0", "1.1.0", pluginsources.BundledUpgraded)
	if item := f.get(t, upgradePluginID); item.Manifest.Version != "1.1.0" || item.State != extensions.StateDisabled {
		t.Fatalf("disabled plugin after update = %#v", item)
	}
}

func TestOfficialUpdateRestagesAPluginAwaitingReview(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), false, nil)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})

	singleResult(t, f.run(t), upgradePluginID, "1.0.0", "1.1.0", pluginsources.BundledRestaged)
	if item := f.get(t, upgradePluginID); item.Manifest.Version != "1.1.0" || item.State != extensions.StateAwaitingReview {
		t.Fatalf("restaged plugin = %#v", item)
	}
}

func TestOfficialUpdateIgnoresRevokedIncompatibleAndUnsignedVersions(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.publish(t, []release{
		{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)},
		{id: upgradePluginID, version: "1.2.0", body: upgradePackage(t, "1.2.0", runTasks, nil), minServer: "9.0.0"},
		{id: upgradePluginID, version: "1.3.0", body: upgradePackage(t, "1.3.0", runTasks, nil), unsigned: true},
	}, pluginsources.RevokedVersion{ID: upgradePluginID, Version: "1.1.0"})

	if results := f.run(t); len(results) != 0 {
		t.Fatalf("results = %#v", results)
	}
	if item := f.get(t, upgradePluginID); item.Manifest.Version != "1.0.0" || item.UpdateFailure != nil {
		t.Fatalf("plugin = %#v", item)
	}
	// Only the index and its bundle were read.
	if calls := f.counter.calls.Load(); calls != 2 {
		t.Fatalf("fetches = %d", calls)
	}
}

func TestOfficialUpdateRecordsVerificationFailuresAndContinues(t *testing.T) {
	for name, broken := range map[string]release{
		"bad checksum":  {badChecksum: true},
		"bad signature": {badBundle: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOfficialFixture(t, true)
			f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
			f.install(t, officialOrigin(), otherPackage(t, "1.0.0"), true, runTasks)
			broken.id, broken.version, broken.body = upgradePluginID, "1.1.0", upgradePackage(t, "1.1.0", runTasks, nil)
			f.publish(t, []release{broken, {id: officialOtherID, version: "1.1.0", body: otherPackage(t, "1.1.0")}})

			results := f.run(t)
			outcomes := map[string]pluginsources.UpdateOutcome{}
			for _, result := range results {
				outcomes[result.ExtensionID] = result.Outcome
			}
			if len(results) != 2 || outcomes[upgradePluginID] != pluginsources.BundledFailed ||
				outcomes[officialOtherID] != pluginsources.BundledUpgraded {
				t.Fatalf("results = %#v", results)
			}
			item := f.get(t, upgradePluginID)
			if item.Manifest.Version != "1.0.0" || item.State != extensions.StateEnabled || item.UpdateFailure == nil ||
				item.UpdateFailure.Version != "1.1.0" || item.UpdateFailure.Reason != extensions.UpdateVerificationFailed {
				t.Fatalf("failed plugin = %#v", item)
			}
			if other := f.get(t, officialOtherID); other.Manifest.Version != "1.1.0" {
				t.Fatalf("other plugin = %#v", other)
			}
			// The failed version is not downloaded again.
			calls := f.counter.calls.Load()
			if again := f.run(t); len(again) != 0 || f.counter.calls.Load()-calls != 2 {
				t.Fatalf("second run: %#v, %d fetches", again, f.counter.calls.Load()-calls)
			}
		})
	}
}

func TestOfficialUpdateRetriesAPackageThatWasNotReachable(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	body := upgradePackage(t, "1.1.0", runTasks, nil)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: body}})
	location := officialURL[:strings.LastIndex(officialURL, "/")+1] + upgradePluginID + "-1.1.0.vpkg"
	f.fetcher.Unserve(location)

	if results := f.run(t); len(results) != 0 || len(f.audited) != 0 {
		t.Fatalf("an unreachable package must be left for the next check: %#v %#v", results, f.audited)
	}
	if item := f.get(t, upgradePluginID); item.Manifest.Version != "1.0.0" || item.UpdateFailure != nil {
		t.Fatalf("plugin after an unreachable package = %#v", item)
	}
	f.fetcher.Serve(location, body)
	singleResult(t, f.run(t), upgradePluginID, "1.0.0", "1.1.0", pluginsources.BundledUpgraded)
}

func TestOfficialUpdateRetriesABundleThatWasNotReachable(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})
	location := officialURL[:strings.LastIndex(officialURL, "/")+1] + upgradePluginID + "-1.1.0.vpkg" + pluginsign.BundleSuffix
	bundle, err := f.fetcher.Fetch(context.Background(), location, pluginsign.MaxBundleBytes)
	if err != nil {
		t.Fatal(err)
	}
	f.fetcher.Unserve(location)

	if results := f.run(t); len(results) != 0 || len(f.audited) != 0 {
		t.Fatalf("an unreachable bundle must be left for the next check: %#v %#v", results, f.audited)
	}
	if item := f.get(t, upgradePluginID); item.Manifest.Version != "1.0.0" || item.UpdateFailure != nil {
		t.Fatalf("plugin after an unreachable bundle = %#v", item)
	}
	f.fetcher.Serve(location, bundle)
	singleResult(t, f.run(t), upgradePluginID, "1.0.0", "1.1.0", pluginsources.BundledUpgraded)
}

// fakeOfficialUpdater lists fixed installations and refuses every update with applyErr.
type fakeOfficialUpdater struct {
	items    []extensions.Installation
	applyErr error
	applied  int
	recorded int
}

func (fake *fakeOfficialUpdater) List(context.Context) ([]extensions.Installation, error) {
	return append([]extensions.Installation(nil), fake.items...), nil
}

func (fake *fakeOfficialUpdater) Upgrade(context.Context, extensions.Origin, extensions.Manifest, []byte,
	string) (extensions.Installation, error) {
	fake.applied++
	return extensions.Installation{}, fake.applyErr
}

func (fake *fakeOfficialUpdater) StageUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte,
	string) (extensions.Installation, error) {
	fake.applied++
	return extensions.Installation{}, fake.applyErr
}

func (fake *fakeOfficialUpdater) ApplyUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string,
	[]extensions.Permission) (extensions.Installation, error) {
	fake.applied++
	return extensions.Installation{}, fake.applyErr
}

func (fake *fakeOfficialUpdater) RecordUpdateFailure(context.Context, string,
	extensions.UpdateFailure) (extensions.Installation, error) {
	fake.recorded++
	return extensions.Installation{}, nil
}

func (fake *fakeOfficialUpdater) Disable(context.Context, string) (extensions.Installation, error) {
	return extensions.Installation{}, nil
}

func enabledOfficial(version string) extensions.Installation {
	return extensions.Installation{Manifest: upgradeManifest(version, runTasks, nil), Digest: strings.Repeat("a", 64),
		Origin: officialOrigin(), State: extensions.StateEnabled, GrantedPermissions: runTasks}
}

func TestOfficialUpdateLeavesARacedUpdateForTheNextCheck(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})
	fake := &fakeOfficialUpdater{items: []extensions.Installation{enabledOfficial("1.0.0")}, applyErr: extensions.ErrConflict}

	results, err := f.catalog.UpdateOfficial(context.Background(), fake, nil)
	if err != nil || len(results) != 0 || fake.applied != 1 || fake.recorded != 0 {
		t.Fatalf("a conflict must not be recorded: results %#v, err %v, applied %d, recorded %d",
			results, err, fake.applied, fake.recorded)
	}
}

func TestOfficialUpdateSkipsAPluginWithAnUpdateInProgress(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})
	item := enabledOfficial("1.0.0")
	item.UpdateInProgress = &extensions.UpdateInProgress{ToVersion: "1.1.0"}
	fake := &fakeOfficialUpdater{items: []extensions.Installation{item}}

	results, err := f.catalog.UpdateOfficial(context.Background(), fake, nil)
	if err != nil || len(results) != 0 || fake.applied != 0 || fake.recorded != 0 || f.counter.calls.Load() != 0 {
		t.Fatalf("results %#v, err %v, applied %d, recorded %d, fetches %d",
			results, err, fake.applied, fake.recorded, f.counter.calls.Load())
	}
}

func TestOfficialUpdateLeavesOtherOriginsAlone(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, extensions.BundledOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	third := upgradeManifest("1.0.0", runTasks, nil)
	third.ID = "com.example.notes"
	f.install(t, extensions.ThirdPartyOrigin("community"), packageFor(t, third), true, runTasks)
	next := upgradeManifest("1.1.0", runTasks, nil)
	next.ID = third.ID
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)},
		{id: third.ID, version: "1.1.0", body: packageFor(t, next)}})

	if results := f.run(t); len(results) != 0 {
		t.Fatalf("results = %#v", results)
	}
	if f.get(t, upgradePluginID).Manifest.Version != "1.0.0" || f.get(t, third.ID).Manifest.Version != "1.0.0" {
		t.Fatal("an installation from another origin was updated")
	}
	if calls := f.counter.calls.Load(); calls != 0 {
		t.Fatalf("nothing is installed from the official source, yet it was fetched %d times", calls)
	}
}

func TestOfficialUpdateFetchesNothingWhenOffOrDisabled(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]func(*testing.T, *officialFixture){
		"switched off": func(*testing.T, *officialFixture) {},
		"source disabled": func(t *testing.T, f *officialFixture) {
			if _, err := f.catalog.Sources(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.SetPluginSourceEnabled(ctx, pluginsources.OfficialID, false); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOfficialFixture(t, name != "switched off")
			f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
			f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})
			setup(t, f)
			if results := f.run(t); len(results) != 0 || f.counter.calls.Load() != 0 {
				t.Fatalf("results %#v, %d fetches", results, f.counter.calls.Load())
			}
		})
	}
}

func TestOfficialUpdateIgnoresAnUnverifiedIndex(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})
	f.fetcher.Unserve(officialURL + pluginsign.BundleSuffix)

	if results := f.run(t); len(results) != 0 {
		t.Fatalf("results = %#v", results)
	}
	if item := f.get(t, upgradePluginID); item.Manifest.Version != "1.0.0" || item.UpdateFailure != nil {
		t.Fatalf("plugin = %#v", item)
	}
	// The index and its missing bundle only; no package.
	if calls := f.counter.calls.Load(); calls != 2 {
		t.Fatalf("fetches = %d", calls)
	}
}

func TestOfficialUpdateAppliesAClientPluginUpdate(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), hubPackage(t, "0.1.0"), true, nil)
	next := hubPackage(t, "0.2.0")
	f.publish(t, []release{{id: hubID, version: "0.1.0", body: hubPackage(t, "0.1.0")}, {id: hubID, version: "0.2.0", body: next}})

	singleResult(t, f.run(t), hubID, "0.1.0", "0.2.0", pluginsources.BundledUpgraded)
	_, _, digest, err := extensions.VerifyPackage(next)
	if err != nil {
		t.Fatal(err)
	}
	plugins, err := f.registry.ClientPlugins(context.Background())
	if err != nil || len(plugins) != 1 || plugins[0].Version != "0.2.0" || plugins[0].Digest != digest {
		t.Fatalf("client plugins: %#v %v", plugins, err)
	}
}

func TestOfficialUpdateDisablesARevokedClientPluginWithNoReplacement(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), hubPackage(t, "0.1.0"), true, nil)
	f.publish(t, []release{{id: hubID, version: "0.1.0", body: hubPackage(t, "0.1.0")}},
		pluginsources.RevokedVersion{ID: hubID, Version: "0.1.0"})

	singleResult(t, f.run(t), hubID, "0.1.0", "0.1.0", pluginsources.OfficialDisabledRevoked)
	if item := f.get(t, hubID); item.State != extensions.StateDisabled {
		t.Fatalf("revoked client plugin = %#v", item)
	}
	plugins, err := f.registry.ClientPlugins(context.Background())
	if err != nil || len(plugins) != 0 {
		t.Fatalf("a revoked client plugin is still served: %#v %v", plugins, err)
	}
	if len(f.audited) != 1 || f.audited[0].Outcome != pluginsources.OfficialDisabledRevoked {
		t.Fatalf("audited = %#v", f.audited)
	}
}

func TestOfficialUpdateReplacesARevokedClientPlugin(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), hubPackage(t, "0.1.0"), true, nil)
	f.publish(t, []release{{id: hubID, version: "0.1.0", body: hubPackage(t, "0.1.0")},
		{id: hubID, version: "0.2.0", body: hubPackage(t, "0.2.0")}},
		pluginsources.RevokedVersion{ID: hubID, Version: "0.1.0"})

	singleResult(t, f.run(t), hubID, "0.1.0", "0.2.0", pluginsources.BundledUpgraded)
	if item := f.get(t, hubID); item.Manifest.Version != "0.2.0" || item.State != extensions.StateEnabled {
		t.Fatalf("replaced client plugin = %#v", item)
	}
}

func TestOfficialUpdateReportsARevokedServerPlugin(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.publish(t, []release{{id: upgradePluginID, version: "1.0.0", body: upgradePackage(t, "1.0.0", runTasks, nil)}},
		pluginsources.RevokedVersion{ID: upgradePluginID, Version: "1.0.0"})

	singleResult(t, f.run(t), upgradePluginID, "1.0.0", "1.0.0", pluginsources.OfficialRevokedInstalled)
	if item := f.get(t, upgradePluginID); item.State != extensions.StateEnabled {
		t.Fatalf("a revoked server plugin is only reported: %#v", item)
	}
}

// racingUpdater is the registry, where before runs once just ahead of the
// first update it is asked to apply or stage.
type racingUpdater struct {
	*extensions.Registry
	before func()
}

func (racing *racingUpdater) race() {
	if racing.before != nil {
		racing.before()
		racing.before = nil
	}
}

func (racing *racingUpdater) ApplyUpdate(ctx context.Context, origin extensions.Origin, manifest extensions.Manifest,
	executable []byte, digest string, grants []extensions.Permission) (extensions.Installation, error) {
	racing.race()
	return racing.Registry.ApplyUpdate(ctx, origin, manifest, executable, digest, grants)
}

func (racing *racingUpdater) StageUpdate(ctx context.Context, origin extensions.Origin, manifest extensions.Manifest,
	executable []byte, digest string) (extensions.Installation, error) {
	racing.race()
	return racing.Registry.StageUpdate(ctx, origin, manifest, executable, digest)
}

func TestOfficialUpdateNeverAppliesOverAPluginThatChanged(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(*testing.T, *officialFixture){
		// A click applied a newer version than the check's index offers.
		"newer version applied": func(t *testing.T, f *officialFixture) {
			manifest, executable, digest, err := extensions.VerifyPackage(upgradePackage(t, "1.2.0", runTasks, nil))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.registry.ApplyUpdate(ctx, officialOrigin(), manifest, executable, digest, runTasks); err != nil {
				t.Fatal(err)
			}
		},
		// An administrator granted less than the check decided on.
		"grants narrowed": func(t *testing.T, f *officialFixture) {
			item := f.get(t, upgradePluginID)
			if _, err := f.registry.Approve(ctx, upgradePluginID, item.Digest, nil); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOfficialFixture(t, true)
			f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
			f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)}})
			before := extensions.Installation{}
			racing := &racingUpdater{Registry: f.registry, before: func() {
				change(t, f)
				before = f.get(t, upgradePluginID)
			}}

			results, err := f.catalog.UpdateOfficial(ctx, racing, func(_ context.Context, result pluginsources.OfficialUpdateResult) {
				f.audited = append(f.audited, result)
			})
			if err != nil || len(results) != 0 || len(f.audited) != 0 {
				t.Fatalf("a changed plugin must be left for the next check: %#v %#v %v", results, f.audited, err)
			}
			item := f.get(t, upgradePluginID)
			if item.Digest != before.Digest || item.State != extensions.StateEnabled || item.UpdateFailure != nil ||
				item.PendingUpdate != nil || len(item.GrantedPermissions) != len(before.GrantedPermissions) {
				t.Fatalf("plugin after a raced check = %#v, want %#v", item, before)
			}
		})
	}
}

func TestOfficialUpdateDisablesARevokedClientPluginItCouldNotReplaceYet(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), hubPackage(t, "0.1.0"), true, nil)
	f.publish(t, []release{{id: hubID, version: "0.1.0", body: hubPackage(t, "0.1.0")},
		{id: hubID, version: "0.2.0", body: hubPackage(t, "0.2.0")}},
		pluginsources.RevokedVersion{ID: hubID, Version: "0.1.0"})
	f.fetcher.Unserve(officialURL[:strings.LastIndex(officialURL, "/")+1] + hubID + "-0.2.0.vpkg")

	singleResult(t, f.run(t), hubID, "0.1.0", "0.1.0", pluginsources.OfficialDisabledRevoked)
	if item := f.get(t, hubID); item.Manifest.Version != "0.1.0" || item.State != extensions.StateDisabled ||
		item.UpdateFailure != nil {
		t.Fatalf("revoked client plugin = %#v", item)
	}
	plugins, err := f.registry.ClientPlugins(context.Background())
	if err != nil || len(plugins) != 0 {
		t.Fatalf("a revoked client plugin is still served: %#v %v", plugins, err)
	}
}

func TestOfficialUpdateReportsARevokedServerPluginWhoseUpdateWasStaged(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	wider := []extensions.Permission{extensions.PermissionTasksRun, extensions.PermissionCatalogRead}
	f.publish(t, []release{{id: upgradePluginID, version: "1.0.0", body: upgradePackage(t, "1.0.0", runTasks, nil)},
		{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", wider, nil)}},
		pluginsources.RevokedVersion{ID: upgradePluginID, Version: "1.0.0"})

	results := f.run(t)
	if len(results) != 2 || results[0].Outcome != pluginsources.BundledStagedForReview ||
		results[1] != (pluginsources.OfficialUpdateResult{ExtensionID: upgradePluginID, FromVersion: "1.0.0",
			ToVersion: "1.0.0", Outcome: pluginsources.OfficialRevokedInstalled}) {
		t.Fatalf("results = %#v", results)
	}
	if item := f.get(t, upgradePluginID); item.Manifest.Version != "1.0.0" || item.State != extensions.StateEnabled ||
		item.PendingUpdate == nil || item.PendingUpdate.Manifest.Version != "1.1.0" {
		t.Fatalf("plugin = %#v", item)
	}
	if len(f.audited) != 2 {
		t.Fatalf("audited = %#v", f.audited)
	}
}

// cancellingUpdater is the registry, where the check's context is cancelled
// as the first update is applied.
type cancellingUpdater struct {
	*extensions.Registry
	cancel context.CancelFunc
}

func (cancelling *cancellingUpdater) ApplyUpdate(ctx context.Context, origin extensions.Origin,
	manifest extensions.Manifest, executable []byte, digest string,
	grants []extensions.Permission) (extensions.Installation, error) {
	cancelling.cancel()
	return cancelling.Registry.ApplyUpdate(ctx, origin, manifest, executable, digest, grants)
}

func TestOfficialUpdateStoppedMidApplyFinishesThatPluginOnly(t *testing.T) {
	f := newOfficialFixture(t, true)
	f.install(t, officialOrigin(), upgradePackage(t, "1.0.0", runTasks, nil), true, runTasks)
	f.install(t, officialOrigin(), otherPackage(t, "1.0.0"), true, runTasks)
	f.publish(t, []release{{id: upgradePluginID, version: "1.1.0", body: upgradePackage(t, "1.1.0", runTasks, nil)},
		{id: officialOtherID, version: "1.1.0", body: otherPackage(t, "1.1.0")}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	auditErrs := []error{}

	results, err := f.catalog.UpdateOfficial(ctx, &cancellingUpdater{Registry: f.registry, cancel: cancel},
		func(ctx context.Context, result pluginsources.OfficialUpdateResult) {
			f.audited = append(f.audited, result)
			auditErrs = append(auditErrs, ctx.Err())
		})
	if err != nil || len(results) != 1 || results[0].Outcome != pluginsources.BundledUpgraded {
		t.Fatalf("results = %#v, %v", results, err)
	}
	if len(f.audited) != 1 || auditErrs[0] != nil {
		t.Fatalf("the applied update must be audited under a live context: %#v %v", f.audited, auditErrs)
	}
	updated := f.get(t, results[0].ExtensionID)
	if updated.Manifest.Version != "1.1.0" || updated.State != extensions.StateEnabled || updated.UpdateFailure != nil {
		t.Fatalf("the update a stop interrupted must finish: %#v", updated)
	}
	other := upgradePluginID
	if results[0].ExtensionID == upgradePluginID {
		other = officialOtherID
	}
	if item := f.get(t, other); item.Manifest.Version != "1.0.0" || item.UpdateFailure != nil {
		t.Fatalf("the check must stop before the next plugin: %#v", item)
	}
}

func TestOfficialUpdateRefusesAClientPluginUpdateThatCouldNotBeEnabled(t *testing.T) {
	const twoID = "app.velvetproject.vr-hub-two"
	for name, options := range map[string]clientbundletest.Options{
		"unsupported API": {APIVersion: "v2"},
		"slug taken":      {Slug: "other-hub"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOfficialFixture(t, true)
			before := f.install(t, officialOrigin(), hubPackage(t, "0.1.0"), true, nil)
			f.install(t, officialOrigin(), clientbundletest.Package(t, twoID, "0.1.0",
				clientbundletest.Bundle(t, clientbundletest.Options{Slug: "other-hub"})), true, nil)
			f.publish(t, []release{{id: hubID, version: "0.2.0",
				body: clientbundletest.Package(t, hubID, "0.2.0", clientbundletest.Bundle(t, options))}})

			singleResult(t, f.run(t), hubID, "0.1.0", "0.2.0", pluginsources.BundledFailed)
			item := f.get(t, hubID)
			if item.Digest != before.Digest || item.State != extensions.StateEnabled || item.UpdateFailure == nil ||
				item.UpdateFailure.Version != "0.2.0" || item.UpdateFailure.Reason != extensions.UpdateStagingFailed {
				t.Fatalf("refused client plugin = %#v", item)
			}
			plugins, err := f.registry.ClientPlugins(context.Background())
			if err != nil || len(plugins) != 2 || plugins[0].ID != hubID || plugins[0].Digest != before.Digest {
				t.Fatalf("the old version must keep serving: %#v %v", plugins, err)
			}
		})
	}
}
