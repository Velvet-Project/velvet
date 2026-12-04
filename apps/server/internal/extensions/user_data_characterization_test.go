package extensions

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

// These tests characterize the user-data forwarding contract that Core speaks
// to the app.velvetproject.user-data plugin through the real WASI runner. Their
// expectations live in ../userdata/testdata and were recorded from the
// implementation before the operation catalog moved out of this package
// (commit e8b412c); the same files drive the catalog's in-memory tests,
// including response decoding, so a change to any byte fails both.

var updateUserDataGoldens = flag.Bool("update-user-data", false, "rewrite the user-data characterization fixtures")

const userDataFixtureRoot = "../userdata/testdata"

// userDataDeclarations are the home-rails declarations a provider can make.
// "undeclared" omits the resource from resourceContracts.
var userDataDeclarations = map[string][]string{
	"undeclared": nil,
	"v1":         {"home-rails.v1"},
	"v2":         {"home-rails.v2"},
	"v3":         {"home-rails.v3"},
	"v4":         {"home-rails.v4"},
	"v5":         {"home-rails.v5"},
	"v6":         {"home-rails.v6"},
	"v1-v2":      {"home-rails.v1", "home-rails.v2"},
	"v1-v3":      {"home-rails.v1", "home-rails.v2", "home-rails.v3"},
	"v1-v5":      {"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5"},
	"v1-v6":      {"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5", "home-rails.v6"},
	"v7":         {"home-rails.v7"},
	"v1-v7": {"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5", "home-rails.v6",
		"home-rails.v7"},
	"v8": {"home-rails.v8"},
	"v1-v8": {"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5", "home-rails.v6",
		"home-rails.v7", "home-rails.v8"},
	"v9": {"home-rails.v9"},
	"v1-v9": {"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5", "home-rails.v6",
		"home-rails.v7", "home-rails.v8", "home-rails.v9"},
	"v10": {"home-rails.v10"},
	"v1-v10": {"home-rails.v1", "home-rails.v2", "home-rails.v3", "home-rails.v4", "home-rails.v5", "home-rails.v6",
		"home-rails.v7", "home-rails.v8", "home-rails.v9", "home-rails.v10"},
}

// wireDeclarations record the full request bytes; the rest record only the
// contract each operation is sent under.
var wireDeclarations = []string{"undeclared", "v1-v6", "v1-v7", "v1-v8", "v1-v9", "v1-v10"}

func readUserDataFixture(t *testing.T, name string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(userDataFixtureRoot, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func writeUserDataFixture(t *testing.T, name string, value any) {
	t.Helper()
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDataFixtureRoot, name), buffer.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func userDataFixtureRequests(t *testing.T) map[string]userdata.Request {
	t.Helper()
	var requests map[string]userdata.Request
	readUserDataFixture(t, "requests.json", &requests)
	return requests
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

var (
	homeRailsFakeOnce sync.Once
	homeRailsFakeWASM []byte
)

func homeRailsFake(t *testing.T) []byte {
	t.Helper()
	homeRailsFakeOnce.Do(func() { homeRailsFakeWASM = buildExampleWASM(t, "home-rails-fake") })
	if homeRailsFakeWASM == nil {
		t.Fatal("home-rails fake did not build")
	}
	return homeRailsFakeWASM
}

func declaredUserDataProvider(t *testing.T, contracts []string) *userDataTestHost {
	t.Helper()
	base, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := userDataCatalogFor(base)
	manifest := userDataProviderManifest(UserDataPluginID)
	if contracts != nil {
		manifest.ResourceContracts = map[string][]string{UserDataResource: contracts}
	}
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, homeRailsFake(t), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	registry.SetUserDataTimeout(successDeadline(userdata.DefaultTimeout))
	return registry
}

const echoRejectionPrefix = "user data provider unavailable: user data provider rejected the operation: "

var (
	echoRequestID = regexp.MustCompile(`"requestId":"user-data-[0-9a-f]{24}"`)
	echoActorID   = regexp.MustCompile(`"actor":\{"id":"[0-9a-f]{64}"`)
)

// echoUserDataRequest sends request as an admin, which the fake answers by
// refusing with the exact bytes it read on stdin. It returns those bytes with
// the random request ID and per-installation pseudonym normalized, or the
// stable error code when Core does not invoke the provider.
func echoUserDataRequest(t *testing.T, invoke func(userdata.Request) error, request userdata.Request) string {
	t.Helper()
	err := invoke(request)
	switch {
	case err == nil:
		t.Fatalf("%s: the echo fake must refuse", request.Operation)
	case errors.Is(err, userdata.ErrUpgradeRequired):
		return "upgrade_required"
	case errors.Is(err, userdata.ErrInvalid):
		return "invalid"
	case !errors.Is(err, userdata.ErrRejected) || !errors.Is(err, userdata.ErrUnavailable):
		t.Fatalf("%s: unexpected error %v", request.Operation, err)
	}
	message := err.Error()
	if !strings.HasPrefix(message, echoRejectionPrefix) {
		t.Fatalf("%s: rejection detail format changed: %q", request.Operation, message)
	}
	wire := strings.TrimPrefix(message, echoRejectionPrefix)
	if !echoRequestID.MatchString(wire) || !echoActorID.MatchString(wire) {
		t.Fatalf("%s: request ID or pseudonym missing from %s", request.Operation, wire)
	}
	wire = echoRequestID.ReplaceAllString(wire, `"requestId":"user-data-REQUEST"`)
	return echoActorID.ReplaceAllString(wire, `"actor":{"id":"PSEUDONYM"`)
}

func contractOnWire(t *testing.T, wire string) string {
	t.Helper()
	if wire == "upgrade_required" || wire == "invalid" {
		return wire
	}
	var envelope struct {
		Payload struct {
			Contract string `json:"contract"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(wire), &envelope); err != nil || envelope.Payload.Contract == "" {
		t.Fatalf("wire request has no contract: %s %v", wire, err)
	}
	return envelope.Payload.Contract
}

// TestUserDataWireRequestsAreCharacterized pins the contract Core chooses for
// every operation under every declaration, and the full request bytes the
// WASM provider reads for the declarations in wireDeclarations.
func TestUserDataWireRequestsAreCharacterized(t *testing.T) {
	requests := userDataFixtureRequests(t)
	gating := map[string]map[string]string{}
	wires := map[string]map[string]string{}
	for _, declaration := range sortedKeys(userDataDeclarations) {
		registry := declaredUserDataProvider(t, userDataDeclarations[declaration])
		subject := ActorSubject(true, "https://issuer.example", "private-subject")
		invoke := func(request userdata.Request) error {
			_, err := registry.InvokeUserData(context.Background(), subject, "admin", request)
			return err
		}
		gating[declaration] = map[string]string{}
		for _, name := range sortedKeys(requests) {
			wire := echoUserDataRequest(t, invoke, requests[name])
			gating[declaration][name] = contractOnWire(t, wire)
			for _, recorded := range wireDeclarations {
				if recorded == declaration {
					if wires[declaration] == nil {
						wires[declaration] = map[string]string{}
					}
					wires[declaration][name] = wire
				}
			}
		}
	}
	if *updateUserDataGoldens {
		writeUserDataFixture(t, "gating.json", gating)
		writeUserDataFixture(t, "wire.json", wires)
		return
	}
	var wantGating map[string]map[string]string
	readUserDataFixture(t, "gating.json", &wantGating)
	var wantWires map[string]map[string]string
	readUserDataFixture(t, "wire.json", &wantWires)
	for declaration, operations := range wantGating {
		for name, want := range operations {
			if got := gating[declaration][name]; got != want {
				t.Errorf("%s/%s: contract %q, want %q", declaration, name, got, want)
			}
		}
	}
	for declaration, operations := range wantWires {
		for name, want := range operations {
			if got := wires[declaration][name]; got != want {
				t.Errorf("%s/%s wire bytes changed:\n got %s\nwant %s", declaration, name, got, want)
			}
		}
	}
	if len(wantGating) != len(userDataDeclarations) || len(wantGating["v1-v6"]) != len(requests) {
		t.Fatalf("gating fixture is incomplete: %d declarations", len(wantGating))
	}
}
