package application_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/application"
	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/extensionvector"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

const (
	legacyUserData     = "app.velvet.user-data"
	legacyPeople       = "app.velvet.people-identification"
	legacyTMDB         = "app.velvet.metadata.tmdb"
	migrationIssuer    = "https://issuer.example"
	migrationLibraryID = "library-a"
)

// TestLegacyOfficialPluginsMoveToTheirCurrentIDsOnStartup starts the server
// on an installation a server from before the ID move left: official plugins
// under app.velvet.* with user data for two people, face vectors and a
// metadata provider with a stored API key. Everything must come up under the
// app.velvetproject.* IDs with the same pseudonyms and readable data.
func TestLegacyOfficialPluginsMoveToTheirCurrentIDsOnStartup(t *testing.T) {
	ctx := context.Background()
	dsn := storagetest.DSN(t)
	extensionRoot := filepath.Join(t.TempDir(), "extensions")
	official := extensions.OfficialOrigin("official", "release-signer")

	registry, err := extensions.NewRegistry(extensionRoot)
	if err != nil {
		t.Fatal(err)
	}
	userDataManifest := extensions.Manifest{ID: legacyUserData, Name: "User data", Version: "1.0.0",
		ContractRange: extensions.ContractVersion, Executable: "home-rails-fake.wasm",
		Permissions:       []extensions.Permission{extensions.PermissionUserData},
		Resources:         []string{extensions.UserDataResource},
		ResourceContracts: map[string][]string{extensions.UserDataResource: {userdata.ContractV6}},
		Limits: extensions.Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20,
			MaxResponseBytes: 1 << 20}}
	userDataDigest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(ctx, official, userDataManifest, buildHomeRailsGuest(t), userDataDigest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, legacyUserData, userDataDigest,
		[]extensions.Permission{extensions.PermissionUserData}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, legacyUserData); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{legacyPeople, legacyTMDB} {
		manifest := extensions.Manifest{ID: id, Name: id, Version: "1.0.0", ContractRange: extensions.ContractVersion,
			Executable: "plugin.wasm", Permissions: []extensions.Permission{},
			Limits: extensions.Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20,
				MaxResponseBytes: 1 << 20}}
		if _, err := registry.Install(ctx, official, manifest, []byte("\x00asm"), hex.EncodeToString(make([]byte, 32))); err != nil {
			t.Fatal(err)
		}
	}

	// The user-data plugin's data for two people, keyed as the plugin keys
	// it: by the pseudonym the legacy ID derived.
	key, err := os.ReadFile(filepath.Join(extensionRoot, ".identity-key"))
	if err != nil {
		t.Fatal(err)
	}
	people := map[string]int64{
		extensions.ActorSubject(true, migrationIssuer, "alice"): 3,
		extensions.ActorSubject(true, migrationIssuer, "bob"):   5,
	}
	data := filepath.Join(extensionRoot, "installed", legacyUserData, "data")
	if err := os.MkdirAll(filepath.Join(data, "clear-generations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "stored-generations"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for subject, history := range people {
		payload := []byte(`{"generations":{"history":` + strconv.FormatInt(history, 10) + `}}`)
		if err := os.WriteFile(filepath.Join(data, "clear-generations", legacyPseudonym(key, subject)+".json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A metadata provider bound to the legacy TMDB ID, with its API key.
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Migration"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "tmdb", Name: "TMDB", Version: "1", Adapter: storage.MetadataProviderAdapterMarkerFeed,
		Endpoint: "https://api.themoviedb.org", AllowedFields: []string{"marker_set"}}, "nonce", "sealed-api-key", "operator", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(ctx, `UPDATE metadata_providers SET adapter_kind='plugin', plugin_id=$1 WHERE id=$2`,
		legacyTMDB, provider.ID); err != nil {
		t.Fatal(err)
	}

	// Face vectors, where the database can hold them, as a deployment's
	// init script enables them.
	_, _ = raw.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`)
	vectors, err := extensionvector.NewPostgresStore(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vectors.Close() })
	withVectors := vectors.Probe(ctx) == nil
	if withVectors {
		if err := vectors.Prepare(ctx, legacyPeople); err != nil {
			t.Fatal(err)
		}
		// The namespace's model and operation records, as the broker writes them.
		for _, statement := range []string{
			`INSERT INTO velvet_extension_vectors.models (extension_id,model_key,name,version,recipe,dimension)
				VALUES ($1,'face:v1:aligned:3','face','v1','aligned',3)`,
			`INSERT INTO velvet_extension_vectors.operations (extension_id,request_id,removed,remaining)
				VALUES ($1,'compact-1',2,false)`,
		} {
			if _, err := raw.ExecContext(ctx, statement, legacyPeople); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		t.Log("the test database has no pgvector; face vectors are not exercised")
	}

	app, err := application.NewWithOptions(ctx, config.Config{
		HTTPAddress: ":8080", ShutdownTimeout: time.Second, DatabaseDriver: "postgres", DatabaseDSN: dsn,
		ExtensionRoot: extensionRoot, LogLevel: "info",
	}, buildinfo.Info{Version: "test"}, application.Options{IdentityResolver: adminIdentityResolver{}})
	if err != nil {
		t.Fatalf("start on a legacy installation: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	moved, err := extensions.NewRegistry(extensionRoot)
	if err != nil {
		t.Fatal(err)
	}
	items, err := moved.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"app.velvetproject.metadata.tmdb", "app.velvetproject.people-identification", "app.velvetproject.user-data"}
	if len(items) != len(want) {
		t.Fatalf("installations after the move: %#v", items)
	}
	for index, item := range items {
		if item.Manifest.ID != want[index] || item.Origin.Kind != extensions.OriginOfficial {
			t.Fatalf("installation %d after the move: %#v", index, item)
		}
	}
	if items[2].State != extensions.StateEnabled || items[2].Digest != userDataDigest {
		t.Fatalf("user data did not keep its state: %#v", items[2])
	}
	for _, legacy := range []string{legacyUserData, legacyPeople, legacyTMDB} {
		if _, err := os.Stat(filepath.Join(extensionRoot, "installed", legacy)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s files stayed under the legacy ID: %v", legacy, err)
		}
	}

	catalog := userdata.New(moved.UserDataHost())
	for subject, history := range people {
		result, err := catalog.Invoke(ctx, subject, "user", userdata.Request{Operation: userdata.OpListContinue,
			LibraryIDs: []string{migrationLibraryID}, Limit: 1})
		if err != nil || len(result.Resume) != 1 {
			t.Fatalf("read user data after the move: %#v %v", result, err)
		}
		if result.Resume[0].SceneID != legacyPseudonym(key, subject) {
			t.Fatalf("the pseudonym changed: %s, want %s", result.Resume[0].SceneID, legacyPseudonym(key, subject))
		}
		if result.ClearGenerations[userdata.CategoryHistory] != history {
			t.Fatalf("the person's data is not readable: %#v", result.ClearGenerations)
		}
	}

	database, err = storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	stored, err := database.GetMetadataProvider(ctx, provider.ID)
	if err != nil || stored.PluginID != "app.velvetproject.metadata.tmdb" {
		t.Fatalf("metadata provider after the move: %#v %v", stored, err)
	}
	nonce, ciphertext, _, err := database.GetMetadataProviderCredential(ctx, stored.SecretReference)
	if err != nil || nonce != "nonce" || ciphertext != "sealed-api-key" {
		t.Fatalf("stored API key after the move: %q %q %v", nonce, ciphertext, err)
	}

	if withVectors {
		for _, table := range []string{"models", "operations"} {
			var owner string
			if err := raw.QueryRowContext(ctx, `SELECT extension_id FROM velvet_extension_vectors.`+table).Scan(&owner); err != nil ||
				owner != "app.velvetproject.people-identification" {
				t.Fatalf("face vector %s after the move: %q %v", table, owner, err)
			}
		}
	}
}

func legacyPseudonym(key []byte, subject string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(legacyUserData))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(subject))
	return hex.EncodeToString(mac.Sum(nil))
}

func buildHomeRailsGuest(t *testing.T) []byte {
	t.Helper()
	output := filepath.Join(t.TempDir(), "home-rails-fake.wasm")
	command := exec.Command("go", "build", "-o", output, "../../examples/extensions/home-rails-fake")
	command.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if result, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build user-data fixture: %v: %s", err, result)
	}
	payload, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}
