package extensions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// The clear-generation guarantee rests on this runner
// property: the user-data plugin checks a write's generation and writes in one
// invocation, and a clear deletes and bumps in one invocation, so neither may
// interleave with another invocation of the same installation, and an
// invocation that does not answer ok must leave nothing behind. The plugin has
// no lock of its own (WASI has no flock); the runner's per-installation
// workspace lock and publish-on-ok provide both. This test pins them for a
// user-data:store installation that admits several invocations at once.
func TestUserDataStoreInvocationsAreSerialAndAllOrNothing(t *testing.T) {
	base, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.Executable = "counter-guest.wasm"
	manifest.ResourceContracts = map[string][]string{UserDataResource: {userdata.ContractV6}}
	// Several invocations are admitted at once; only the workspace lock may
	// keep them apart.
	manifest.Limits.MaxConcurrentTasks = 8
	digest := hex.EncodeToString(make([]byte, 32))
	ctx := context.Background()
	if _, err := base.Install(ctx, testOrigin, manifest, buildTestGuest(t, "counter-guest"), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := base.Activate(ctx, manifest.ID, digest, []Permission{PermissionUserData}); err != nil {
		t.Fatal(err)
	}
	if _, err := base.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	host := base.UserDataHost()
	provider, err := host.Provider(ctx)
	if err != nil {
		t.Fatal(err)
	}
	subject := ActorSubject(true, "https://issuer.example", "subject")
	invoke := func(operation string) (userdata.Reply, error) {
		payload, _ := json.Marshal(map[string]string{"operation": operation})
		call, cancel := context.WithTimeout(ctx, time.Minute*raceSlowdown)
		defer cancel()
		return host.Invoke(call, provider, userdata.Call{RequestID: userdata.NewRequestID(), Kind: "resource",
			Name: UserDataResource, Subject: subject, Role: "user", Method: "PUT", Payload: payload})
	}
	counterOf := func(reply userdata.Reply) int {
		var answer struct{ Counter int }
		if err := json.Unmarshal(reply.Payload, &answer); err != nil {
			t.Fatalf("answer %s: %v", reply.Payload, err)
		}
		return answer.Counter
	}

	const invocations = 12
	seen := make([]int, invocations)
	var group sync.WaitGroup
	for index := range invocations {
		group.Add(1)
		go func() {
			defer group.Done()
			reply, err := invoke("bump")
			if err != nil || !reply.OK {
				t.Errorf("bump %d: %#v %v", index, reply, err)
				return
			}
			seen[index] = counterOf(reply)
		}()
	}
	group.Wait()
	slices.Sort(seen)
	for index, value := range seen {
		// Each invocation read what the one before it published: no two saw
		// the same value, and none was lost.
		if value != index+1 {
			t.Fatalf("invocations overlapped: counters %v", seen)
		}
	}

	for _, operation := range []string{"fail", "trap"} {
		reply, err := invoke(operation)
		if err == nil && reply.OK {
			t.Fatalf("%s must not be acknowledged: %#v", operation, reply)
		}
		if operation == "trap" && err == nil {
			t.Fatalf("an invocation that exits without answering fails: %#v", reply)
		}
		read, err := invoke("read")
		if err != nil || !read.OK || counterOf(read) != invocations {
			t.Fatalf("after %s, the store changed: %#v %v", operation, read, err)
		}
		if _, err := os.Stat(filepath.Join(base.extensionRoot(UserDataPluginID), "data", "partial")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("after %s, a write of an unacknowledged invocation was published: %v", operation, err)
		}
	}
	stored, err := os.ReadFile(filepath.Join(base.extensionRoot(UserDataPluginID), "data", "counter"))
	if err != nil || string(stored) != strconv.Itoa(invocations) {
		t.Fatalf("published store %q %v", stored, err)
	}
}

// The user-data plugin's home-rails and release-following resources are
// reserved for Core's typed catalog. Through the generic
// resource path a caller could choose an older, unchecked contract or send
// Core's handoff import, bypassing the clear-generation guarantee, so every
// such call is refused before the plugin is reached: every method, every
// contract, every operation. The legacy state resource is refused too (its
// erase could land in the middle of the handoff), and Core's own typed path is
// unaffected.
func TestUserDataResourcesAreReservedForCoresTypedPath(t *testing.T) {
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.Resources = []string{UserDataResource, userdata.ReleaseResource, "state"}
	contracts := []string{userdata.ContractV1, userdata.ContractV2, userdata.ContractV3, userdata.ContractV4,
		userdata.ContractV5, userdata.ContractV6}
	manifest.ResourceContracts = map[string][]string{UserDataResource: contracts,
		userdata.ReleaseResource: {releases.Contract, userdata.ReleaseContractV2}}
	registry, _ := enabledUserDataProviderWith(t, manifest, []Permission{PermissionUserData})
	ctx := context.Background()
	invocation := func(method string, payload json.RawMessage) Invocation {
		return Invocation{Method: method, Subject: "alice", AccountSubject: ActorSubject(true, "https://issuer.example", "alice"),
			Role: "admin", Payload: payload}
	}
	requests := userDataFixtureRequests(t)
	refused := 0
	for _, contract := range append(contracts, releases.Contract, userdata.ReleaseContractV2, "") {
		for _, name := range sortedKeys(requests) {
			payload, _ := json.Marshal(struct {
				Contract string `json:"contract,omitempty"`
				userdata.Request
			}{contract, requests[name]})
			for _, resource := range []string{UserDataResource, userdata.ReleaseResource} {
				for _, method := range []string{"GET", "PUT", "DELETE", "POST"} {
					response, err := registry.InvokeCapability(ctx, UserDataPluginID, "resource", resource, invocation(method, payload))
					if !errors.Is(err, ErrInvalid) || response.OK || response.Payload != nil {
						t.Fatalf("%s %s %s under %q reached the plugin: %#v %v", method, resource, name, contract, response, err)
					}
					refused++
				}
			}
		}
	}
	if refused < 8*len(requests) {
		t.Fatalf("only %d calls checked", refused)
	}
	for _, method := range []string{"GET", "PUT"} {
		for _, payload := range []string{`{}`, `{"operation":"erase","expectedRevision":1}`, `{"operation":"migration_import"}`,
			`{"operation":"clear_generations"}`, `{"operation":"export"}`} {
			response, err := registry.InvokeCapability(ctx, UserDataPluginID, "resource", "state", invocation(method, json.RawMessage(payload)))
			if !errors.Is(err, ErrInvalid) || response.OK {
				t.Fatalf("%s state %s reached the plugin: %#v %v", method, payload, response, err)
			}
		}
	}
	// Core's typed path to the same resource keeps working.
	generation := int64(0)
	if _, err := registry.InvokeUserData(ctx, ActorSubject(true, "https://issuer.example", "alice"), "user", userdata.Request{
		Operation: userdata.OpPutFavorite, At: time.Now(), LibraryID: "library-a", SceneID: "scene-a", ClearGeneration: &generation}); err != nil {
		t.Fatalf("Core's typed path: %v", err)
	}
}
