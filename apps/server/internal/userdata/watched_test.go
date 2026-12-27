package userdata

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func watchedAnswer(contract string, marks any) func(context.Context, Call) (Reply, error) {
	return func(context.Context, Call) (Reply, error) {
		payload, _ := json.Marshal(map[string]any{"contract": contract, "watched": marks, "clearGenerations": zeroGenerationsFor(contract)})
		return Reply{OK: true, Payload: payload}, nil
	}
}

func TestListWatchedReadsPackedMarks(t *testing.T) {
	catalog, host, _ := newMemoryCatalog(homeRailsProvider(ContractV12, ContractV13))
	packed := slices.Concat([]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0x4c, 0xde, 0x8f, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd}, slices.Repeat([]byte{0xff}, 16))
	host.reply = watchedAnswer(ContractV13, base64.StdEncoding.EncodeToString(packed))
	result, err := catalog.Invoke(t.Context(), subject, "user", Request{Operation: OpListWatched})
	if err != nil || !slices.Equal(result.Watched, []string{"01234567-89ab-4cde-8f01-23456789abcd", "ffffffff-ffff-ffff-ffff-ffffffffffff"}) || len(result.ClearGenerations) != 13 {
		t.Fatalf("%#v %v", result, err)
	}
	if sent := host.sent(); len(sent) != 1 || sent[0].Method != http.MethodGet || string(sent[0].Payload) != `{"contract":"home-rails.v13","operation":"list_watched"}` {
		t.Fatalf("%#v", sent)
	}
	// The most an account can hold fits the answer limit.
	host.reply = watchedAnswer(ContractV13, base64.StdEncoding.EncodeToString(make([]byte, 16*MaximumWatched)))
	if result, err = catalog.Invoke(t.Context(), subject, "user", Request{Operation: OpListWatched}); err != nil || len(result.Watched) != MaximumWatched {
		t.Fatal(len(result.Watched), err)
	}
	host.reply = watchedAnswer(ContractV13, "")
	if result, err = catalog.Invoke(t.Context(), subject, "user", Request{Operation: OpListWatched}); err != nil || result.Watched == nil || len(result.Watched) != 0 {
		t.Fatal(result.Watched, err)
	}
	for name, marks := range map[string]any{"missing": nil, "not text": 1, "not base64": "?", "half a mark": base64.StdEncoding.EncodeToString(make([]byte, 24)),
		"too many": base64.StdEncoding.EncodeToString(make([]byte, 16*MaximumWatched+16))} {
		host.reply = watchedAnswer(ContractV13, marks)
		if _, err := catalog.Invoke(t.Context(), subject, "user", Request{Operation: OpListWatched}); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRemoveHistoryNamesEveryID(t *testing.T) {
	catalog, host, _ := newMemoryCatalog(homeRailsProvider(ContractV13))
	generation := int64(2)
	request := Request{Operation: OpRemoveHistory, SceneIDs: []string{"scene-a", "scene-b"}, ClearGeneration: &generation}
	if _, err := catalog.Invoke(t.Context(), subject, "user", request); err != nil {
		t.Fatal(err)
	}
	const wire = `{"contract":"home-rails.v13","operation":"remove_history","sceneIds":["scene-a","scene-b"],"clearGeneration":2}`
	if sent := host.sent(); len(sent) != 1 || sent[0].Method != http.MethodDelete || string(sent[0].Payload) != wire {
		t.Fatalf("%#v", sent)
	}
	for name, ids := range map[string][]string{"none": nil, "malformed": {"../x"}, "too many": slices.Repeat([]string{"a"}, MaximumSceneIDs+1)} {
		request.SceneIDs = ids
		if Valid(request) {
			t.Error("accepted", name)
		}
	}
	generations := zeroGenerationsFor(ContractV13)
	generations[CategoryHistory] = 3
	host.reply = func(context.Context, Call) (Reply, error) {
		payload, _ := json.Marshal(map[string]any{"contract": ContractV13, "status": "erased", "category": CategoryHistory, "clearGenerations": generations})
		return Reply{OK: true, Payload: payload}, nil
	}
	request.SceneIDs = []string{"scene-a"}
	var cleared *ErrCleared
	if _, err := catalog.Invoke(t.Context(), subject, "user", request); !errors.As(err, &cleared) || cleared.Category != CategoryHistory {
		t.Fatalf("a removal from before a clear: %v", err)
	}
}

// An older plugin is asked for neither, and everything else still works.
func TestWatchedNeedsV13(t *testing.T) {
	zero := int64(0)
	catalog, host, _ := newMemoryCatalog(homeRailsProvider(ContractV6, ContractV12))
	for _, request := range []Request{{Operation: OpListWatched}, {Operation: OpRemoveHistory, SceneIDs: []string{"a"}, ClearGeneration: &zero}} {
		if _, err := catalog.Invoke(t.Context(), subject, "user", request); !errors.Is(err, ErrUpgradeRequired) {
			t.Errorf("%s: %v", request.Operation, err)
		}
	}
	if len(host.sent()) != 0 || catalog.Capabilities(t.Context()).Watched {
		t.Fatal("an older plugin was asked for marks, or offers them")
	}
	// Under v13 every earlier operation still reads its answer.
	catalog, host, _ = newMemoryCatalog(homeRailsProvider(ContractV12, ContractV13))
	if _, err := catalog.Invoke(t.Context(), subject, "user", Request{Operation: OpDeleteResume, LibraryID: "l", SceneID: "s", ClearGeneration: &zero}); err != nil {
		t.Fatal(err)
	}
	if sent := host.sent(); len(sent) != 1 || !strings.Contains(string(sent[0].Payload), ContractV13) || !catalog.Capabilities(t.Context()).Watched {
		t.Fatalf("%#v", sent)
	}
}
