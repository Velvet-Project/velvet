package extensions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func TestPrivacyMigrationAndConsent(t *testing.T) {
	ctx := t.Context()
	key := bytes.Repeat([]byte{13}, 32)
	host, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
	defer host.Close()
	subject := ActorSubject(true, "https://test.invalid", "person")
	actor, err := host.extensionActor(UserDataPluginID, subject, "user")
	if err != nil {
		t.Fatal(err)
	}
	file := "collections/" + actor.ID + ".json"
	original := `{"history":[{"sceneId":"synthetic-record"}]}`
	writeOwned(t, host.Registry, file, original)
	if err := host.ConfigureUserDataPrivacy(ctx, key, nil); err != nil {
		t.Fatal(err)
	}
	encoded := []byte(readOwned(host.Registry, file))
	if !bytes.HasPrefix(encoded, []byte(recordPrefix)) || bytes.Contains(encoded, []byte("synthetic-record")) {
		t.Fatal("plaintext on disk")
	}
	if _, err := openRecord(host.privacy.records, "home-rails/"+actor.ID+".json", encoded); err == nil {
		t.Fatal("accepted substituted path")
	}
	if _, err := openRecord(host.privacy.records, "collections/"+strings.Repeat("c", 64)+".json", encoded); err == nil {
		t.Fatal("accepted substituted account")
	}
	encoded[len(encoded)-1] ^= 1
	if _, err := openRecord(host.privacy.records, file, encoded); err == nil {
		t.Fatal("accepted corrupt ciphertext")
	}
	originalHostKey, err := os.ReadFile(filepath.Join(host.root, ".identity-key"))
	if err != nil || len(originalHostKey) != 32 || !bytes.Equal(originalHostKey, host.identityKey) {
		t.Fatal("storage changed the shared identity key", err)
	}
	const otherPlugin = "test.unrelated"
	other, err := host.extensionActor(otherPlugin, subject, "user")
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range [][]byte{nil, bytes.Repeat([]byte{14}, 32)} {
		r, _ := NewRegistry(host.root)
		if err := r.ConfigureUserDataPrivacy(ctx, wrong, nil); err == nil {
			t.Fatal("accepted wrong key")
		}
		if len(r.privacy.records) != 0 {
			t.Fatal("sync stayed available after key failure")
		}
		if actor, err := r.extensionActor(otherPlugin, subject, "user"); err != nil || actor.ID != other.ID {
			t.Fatal("lost unrelated plugin identity", err)
		}
		_ = r.Close()
	}
	r, err := NewRegistry(host.root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.ConfigureUserDataPrivacy(ctx, key, nil); err != nil {
		t.Fatal(err)
	}
	again, err := r.extensionActor(UserDataPluginID, subject, "user")
	if err != nil || again.ID != actor.ID {
		t.Fatal("lost account identity on restart")
	}
	if got, err := openRecord(r.privacy.records, file, []byte(readOwned(r, file))); err != nil || string(got) != original {
		t.Fatalf("migration failed %v", err)
	}
	yes, no := true, false
	if _, err := r.UserDataConsent(ctx, subject, &yes); err == nil {
		t.Fatal("legacy grant skipped warning")
	}
	items, _ := r.List(ctx)
	grants := items[0].GrantedPermissions
	if _, err := r.Approve(ctx, UserDataPluginID, items[0].Digest, grants); err == nil {
		t.Fatal("missing warning accepted")
	}
	if _, err := r.Approve(WithStorageReview(ctx), UserDataPluginID, items[0].Digest, grants); err != nil {
		t.Fatal(err)
	}
	catalog := userdata.New(r.UserDataHost())
	// The reopened registry has a cold WASM worker, just like the fixture.
	catalog.SetTimeout(successDeadline(userdata.DefaultTimeout))
	check := func(sub string, enabled bool) {
		t.Helper()
		_, err := catalog.Invoke(ctx, sub, "user", listContinueRequest("library-a"))
		if enabled && err != nil || !enabled && !errors.Is(err, userdata.ErrUnavailable) {
			t.Fatalf("enabled=%v: %v", enabled, err)
		}
	}
	check(subject, false)
	if _, err := catalog.Invoke(ctx, subject, "admin", listContinueRequest("library-a")); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatal("admin bypassed consent")
	}
	if _, err := r.UserDataConsent(ctx, subject, &yes); err != nil {
		t.Fatal(err)
	}
	check(subject, true)
	if err := os.WriteFile(r.consentPath(actor.ID), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if enabled, err := r.UserDataConsent(ctx, subject, nil); enabled || !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatal("damaged consent was treated as a storage choice", err)
	}
	check(subject, false)
	if _, err := r.UserDataConsent(ctx, subject, &yes); err != nil {
		t.Fatal(err)
	}
	check(ActorSubject(true, "https://other.invalid", "person"), false)
	if _, err := r.UserDataConsent(ctx, subject, &no); err != nil {
		t.Fatal(err)
	}
	check(subject, false)
}

func TestPrivateWorkerReadsOnlyAuthenticatedDocuments(t *testing.T) {
	w := burstWorker{}
	scope := newDocumentScope()
	scope.grant("counter", bytes.Repeat([]byte{1}, 32))
	defer w.close()
	module := filepath.Join(t.TempDir(), "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "counter-guest"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	limits := Limits{MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20, TimeoutSeconds: 30}
	for i, op := range []string{"bump", "bump", "read"} {
		req := Request{documents: scope, Kind: "resource", Version: ContractVersion, RequestID: "test-" + op, Actor: &Actor{ID: "a"}, Payload: json.RawMessage(`{"operation":"` + op + `"}`)}
		res, err := w.run(t.Context(), module, dir, sharedTestCompilationCache, limits, req, op == "read")
		var result struct{ Counter int }
		if err != nil || json.Unmarshal(res.Payload, &result) != nil || result.Counter != min(i+1, 2) {
			t.Fatalf("worker result %d: %s %v", i, res.Payload, err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "counter"))
		if err != nil || !bytes.HasPrefix(raw, []byte(recordPrefix)) {
			t.Fatal("guest output was not sealed", err)
		}
	}
}

// Supply a local build of the independently released plugin to run the full
// storage contract without making Core tests depend on another checkout.
func TestPrivateSyncRealPlugin(t *testing.T) {
	module := os.Getenv("VELVET_TEST_USER_DATA_WASM")
	if module == "" {
		t.Skip("set VELVET_TEST_USER_DATA_WASM to a local user-data.wasm")
	}
	wasm, err := os.ReadFile(module)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	root := t.TempDir()
	key := bytes.Repeat([]byte{18}, 32)
	start := func() *Registry {
		r, err := NewRegistry(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.ConfigureUserDataPrivacy(ctx, key, nil); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close() })
		return r
	}
	r := start()
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.SensitiveData = true
	manifest.Tasks = []string{userdata.ClearGenerationsTask}
	manifest.Permissions = append(manifest.Permissions, PermissionTasksRun)
	manifest.ResourceContracts = map[string][]string{UserDataResource: {userdata.ContractV6}}
	if name := os.Getenv("VELVET_TEST_USER_DATA_MANIFEST"); name != "" {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		manifest = Manifest{}
		if err = json.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(err)
		}
	}
	digest := strings.Repeat("a", 64)
	if _, err = r.Install(ctx, testOrigin, manifest, wasm, digest); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Approve(WithStorageReview(ctx), UserDataPluginID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	sub := ActorSubject(true, "https://issuer.invalid", "synthetic")
	yes, no := true, false
	if _, err = r.UserDataConsent(ctx, sub, &yes); err != nil {
		t.Fatal(err)
	}
	call := func(req userdata.Request) userdata.Result {
		t.Helper()
		res, err := userdata.New(r.UserDataHost()).Invoke(ctx, sub, "user", req)
		if err != nil {
			t.Fatalf("%s: %v", req.Operation, err)
		}
		return res
	}
	generation := int64(0)
	scene := "synthetic-scene"
	call(userdata.Request{Operation: userdata.OpPutResume, LibraryID: "lib", SceneID: scene, At: time.Now(), DurationMS: 900000, PositionMS: 80000, ClearGeneration: &generation})
	actor, _ := r.extensionActor(UserDataPluginID, sub, "user")
	content := readOwned(r, "home-rails/"+actor.ID+".json")
	if strings.Contains(content, scene) || !strings.HasPrefix(content, recordPrefix) {
		t.Fatal("unencrypted resume")
	}
	_ = r.Close()
	r = start()
	get := userdata.Request{Operation: userdata.OpGetResume, LibraryID: "lib", SceneID: scene}
	if result := call(get); result.ResumeItem == nil || result.ResumeItem.PositionMS != 80000 {
		t.Fatalf("resume missing after restart: %v", result.ResumeItem)
	}
	// Rewrap without rewriting records or changing any actor.
	_ = r.Close()
	old := key
	key = bytes.Repeat([]byte{22}, 32)
	rotated, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := rotated.ConfigureUserDataPrivacy(ctx, key, old); err != nil {
		t.Fatal(err)
	}
	_ = rotated.Close()
	r = start()
	if result := call(get); result.ResumeItem == nil || readOwned(r, "home-rails/"+actor.ID+".json") != content {
		t.Fatal("key rotation changed stored record or consent")
	}
	var identity, pack, owned bytes.Buffer
	if err = r.ExportIdentity(ctx, &identity); err != nil || identity.Len() != 96 || bytes.Contains(identity.Bytes(), r.identityKey) || bytes.Contains(identity.Bytes(), r.privacy.seed) {
		t.Fatal("backup exposed key", err)
	}
	if err = r.ExportBackupPackage(ctx, UserDataPluginID, &pack); err != nil {
		t.Fatal(err)
	}
	if err = r.Export(ctx, UserDataPluginID, &owned); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(owned.Bytes())
	_ = r.Close()
	root = t.TempDir()
	r, err = NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.ConfigureBackupPrivacy(old); err != nil {
		t.Fatal(err)
	}
	if err = r.CheckBackupIdentity(identity.Bytes()); err == nil {
		t.Fatal("wrong recovery key accepted")
	}
	if err = r.ConfigureBackupPrivacy(key); err != nil {
		t.Fatal(err)
	}
	if err = r.RestoreIdentity(ctx, &identity); err != nil {
		t.Fatal(err)
	}
	if err = r.RestoreBackupBundle(ctx, &pack, &owned, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	r = start()
	if _, err = r.Approve(WithStorageReview(ctx), UserDataPluginID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.UserDataConsent(ctx, sub, nil); err != nil || ok {
		t.Fatal("restored a user's consent", err)
	}
	if _, err = r.UserDataConsent(ctx, sub, &yes); err != nil {
		t.Fatal(err)
	}
	if result := call(get); result.ResumeItem == nil || result.ResumeItem.PositionMS != 80000 {
		t.Fatal("lost resume on restore")
	}
	if _, err = r.UserDataConsent(ctx, sub, &no); err != nil {
		t.Fatal(err)
	}
	call(userdata.Request{Operation: userdata.OpEraseAll})
	if _, err = r.UserDataConsent(ctx, sub, &yes); err != nil {
		t.Fatal(err)
	}
	if result := call(get); result.ResumeItem != nil || result.ClearGenerations["resume"] == 0 {
		t.Fatal("erasure did not advance generation")
	}
	if err = r.Uninstall(ctx, UserDataPluginID, false); err != nil {
		t.Fatal(err)
	}
	if r.consented(actor.ID) {
		t.Fatal("retained data retained permission")
	}
	if ok, err := r.PrivateDataPresent(ctx); err != nil || !ok {
		t.Fatal("uninstall lost retained counters", err)
	}
	if err = os.Remove(r.seedPath()); err != nil {
		t.Fatal(err)
	}
	if err = r.ConfigureUserDataPrivacy(ctx, key, nil); err == nil || len(r.privacy.records) != 0 {
		t.Fatal("missing seed was silently replaced")
	}
	if _, err = os.Stat(r.seedPath()); !os.IsNotExist(err) {
		t.Fatal("missing seed regenerated")
	}
}

func TestPrivateStoragePreflight(t *testing.T) {
	ctx := t.Context()
	r, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.ConfigureUserDataPrivacy(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err = r.UserDataConsent(ctx, ActorSubject(true, "issuer", "person"), &yes); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatal("enabled without a key")
	}
	if err = r.ConfigureUserDataPrivacy(ctx, bytes.Repeat([]byte{5}, 32), nil); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = r.protectTree(ctx, dir, 8+recordOverhead, true); err == nil {
		t.Fatal("quota not checked")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "a"))
	if err != nil || string(raw) != "test" {
		t.Fatal("partial migration on known quota failure")
	}
	if err = r.protectTree(ctx, dir, 8+2*recordOverhead, true); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "a"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = r.protectTree(ctx, dir, 1024, false); err == nil {
		t.Fatal("plaintext accepted after migration")
	}
}

func TestPrivateDataDeleteAllowsFreshStorageAfterKeyLoss(t *testing.T) {
	ctx := t.Context()
	oldKey, newKey := bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{9}, 32)
	for _, lost := range []bool{false, true} {
		host, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
		root := host.root
		writeOwned(t, host.Registry, "users/previous.json", "previous")
		if err := host.ConfigureUserDataPrivacy(ctx, oldKey, nil); err != nil {
			t.Fatal(err)
		}
		previous := bytes.Clone(host.privacy.seed)
		items, err := host.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		installed := items[0]
		r := host.Registry
		if lost {
			_ = r.Close()
			r, err = NewRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			if err = r.ConfigureUserDataPrivacy(ctx, newKey, nil); err == nil {
				t.Fatal("wrong key unlocked data")
			}
		}
		if err = r.Uninstall(ctx, UserDataPluginID, true); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(r.seedPath()); !os.IsNotExist(err) {
			t.Fatal("seed survived explicit deletion", err)
		}
		if lost {
			_ = r.Close()
			r, err = NewRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			if err = r.ConfigureUserDataPrivacy(ctx, newKey, nil); err != nil {
				t.Fatal("fresh start failed", err)
			}
		}
		if _, err = r.Install(ctx, testOrigin, installed.Manifest, buildExampleWASM(t, "home-rails-fake"), installed.Digest); err != nil {
			t.Fatal(err)
		}
		if _, err = r.Approve(WithStorageReview(ctx), UserDataPluginID, installed.Digest, installed.GrantedPermissions); err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(previous, r.privacy.seed) || !r.privacy.persisted {
			t.Fatal("did not provision a new seed")
		}
		if _, err = os.Stat(r.seedPath()); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
	}
}

func TestPrivateStorageRevokeRequiresNewConsent(t *testing.T) {
	ctx := t.Context()
	host, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
	defer host.Close()
	if err := host.ConfigureUserDataPrivacy(ctx, bytes.Repeat([]byte{9}, 32), nil); err != nil {
		t.Fatal(err)
	}
	items, err := host.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	review := func(grants []Permission) {
		t.Helper()
		if _, err := host.Approve(WithStorageReview(ctx), UserDataPluginID, items[0].Digest, grants); err != nil {
			t.Fatal(err)
		}
	}
	review(items[0].GrantedPermissions)
	subject := ActorSubject(true, "https://issuer.invalid", "account")
	yes := true
	if _, err := host.UserDataConsent(ctx, subject, &yes); err != nil {
		t.Fatal(err)
	}
	review(nil)
	review(items[0].GrantedPermissions)
	if enabled, err := host.UserDataConsent(ctx, subject, nil); err != nil || enabled {
		t.Fatal("regrant restored stale consent", err)
	}
}

func TestPrivateLegacyRestoreRetryAfterPublication(t *testing.T) {
	ctx := t.Context()
	source := restorableUserDataProvider(t)
	defer source.Close()
	const name = "home-rails/actor.json"
	writeOwned(t, source.Registry, name, "legacy")
	var pack, owned, identity bytes.Buffer
	if err := source.ExportBackupPackage(ctx, UserDataPluginID, &pack); err != nil {
		t.Fatal(err)
	}
	if err := source.Export(ctx, UserDataPluginID, &owned); err != nil {
		t.Fatal(err)
	}
	if err := source.ExportIdentity(ctx, &identity); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(owned.Bytes())
	root := t.TempDir()
	key := bytes.Repeat([]byte{4}, 32)
	start := func() *Registry {
		r, err := NewRegistry(root)
		if err != nil {
			t.Fatal(err)
		}
		if err = r.ConfigureBackupPrivacy(key); err != nil {
			t.Fatal(err)
		}
		if err = r.RestoreIdentity(ctx, bytes.NewReader(identity.Bytes())); err != nil {
			t.Fatal(err)
		}
		return r
	}
	restore := func(r *Registry) error {
		return r.RestoreBackupBundle(ctx, bytes.NewReader(pack.Bytes()), bytes.NewReader(owned.Bytes()), hex.EncodeToString(sum[:]))
	}
	r := start()
	if err := restore(r); err != nil {
		t.Fatal(err)
	}
	ciphertext := readOwned(r, name)
	if !strings.HasPrefix(ciphertext, recordPrefix) {
		t.Fatal("legacy document left readable")
	}
	marker, err := os.ReadFile(r.clearGenerationsMarker(UserDataPluginID))
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	r = start()
	defer r.Close()
	if err = restore(r); err != nil {
		t.Fatal("same archive did not resume", err)
	}
	after, err := os.ReadFile(r.clearGenerationsMarker(UserDataPluginID))
	if err != nil || !bytes.Equal(marker, after) || readOwned(r, name) != ciphertext {
		t.Fatal("retry changed published state", err)
	}
	modified, err := sealRecord(r.privacy.records, name, []byte("changed"))
	if err != nil {
		t.Fatal(err)
	}
	writeOwned(t, r, name, string(modified))
	if err = restore(r); !errors.Is(err, ErrConflict) {
		t.Fatal("ignored conflicting content", err)
	}
	modified[len(modified)-1] ^= 1
	writeOwned(t, r, name, string(modified))
	if err = restore(r); !errors.Is(err, ErrInvalid) {
		t.Fatal("ignored unauthenticated content", err)
	}
}

func TestPrivateStartupDiscardsOnlyAbandonedWorkspaces(t *testing.T) {
	host, _ := enabledUserDataProvider(t, []Permission{PermissionUserData})
	defer host.Close()
	ctx := t.Context()
	key := bytes.Repeat([]byte{4}, 32)
	const name = "home-rails/actor.json"
	writeOwned(t, host.Registry, name, "published")
	if err := host.ConfigureUserDataPrivacy(ctx, key, nil); err != nil {
		t.Fatal(err)
	}
	published := readOwned(host.Registry, name)
	root := host.extensionRoot(UserDataPluginID)
	runtime := filepath.Join(root, "runtime")
	if err := os.Rename(filepath.Join(root, "data"), filepath.Join(runtime, "previous-data")); err != nil {
		t.Fatal(err)
	}
	workspaces := filepath.Join(runtime, "workspaces")
	scratch := filepath.Join(workspaces, "invoke-aborted")
	other := filepath.Join(workspaces, "other")
	for _, dir := range []string{scratch, other} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "partial"), []byte(recordPrefix), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewRegistry(host.root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.ConfigureUserDataPrivacy(ctx, key, nil); err != nil {
		t.Fatal("abandoned copy prevented recovery", err)
	}
	if _, err = os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("abandoned workspace survived")
	}
	if _, err = os.Stat(filepath.Join(other, "partial")); err != nil {
		t.Fatal("unrelated workspace removed", err)
	}
	if readOwned(r, name) != published {
		t.Fatal("lost last published document")
	}
	writeOwned(t, r, name, recordPrefix)
	if err = r.ConfigureUserDataPrivacy(ctx, key, nil); err == nil || r.PrivateStorageReady() {
		t.Fatal("corrupt authoritative data accepted")
	}
}

func TestPrivateRestoreConflictLeavesNoSeed(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		ctx := t.Context()
		source := restorableUserDataProvider(t)
		defer source.Close()
		key := bytes.Repeat([]byte{31}, 32)
		writeOwned(t, source.Registry, "home-rails/actor.json", "legacy")
		if encrypted {
			if err := source.ConfigureUserDataPrivacy(ctx, key, nil); err != nil {
				t.Fatal(err)
			}
		}
		var pack, owned, identity bytes.Buffer
		if err := source.ExportBackupPackage(ctx, UserDataPluginID, &pack); err != nil {
			t.Fatal(err)
		}
		if err := source.Export(ctx, UserDataPluginID, &owned); err != nil {
			t.Fatal(err)
		}
		if err := source.ExportIdentity(ctx, &identity); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(owned.Bytes())
		target, err := NewRegistry(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		if err = target.ConfigureBackupPrivacy(key); err != nil {
			t.Fatal(err)
		}
		if err = target.RestoreIdentity(ctx, &identity); err != nil {
			t.Fatal(err)
		}
		if err = os.MkdirAll(target.extensionRoot(UserDataPluginID), 0700); err != nil {
			t.Fatal(err)
		}
		err = target.RestoreBackupBundle(ctx, &pack, &owned, hex.EncodeToString(sum[:]))
		if !errors.Is(err, ErrConflict) {
			t.Fatal("expected namespace conflict", err)
		}
		if _, err = os.Stat(target.seedPath()); !errors.Is(err, os.ErrNotExist) || target.privacy.persisted {
			t.Fatal("seed persisted despite conflict", err)
		}
	}
}
