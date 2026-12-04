package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type muxProbeRequest struct {
	LibraryID string `json:"libraryId"`
}

// malformedBrokerPayloads are payloads every broker operation must deny before
// its handler runs, given the operation's payload limit.
func malformedBrokerPayloads(limit int) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"empty":         nil,
		"invalid json":  json.RawMessage(`{"libraryId":`),
		"unknown field": json.RawMessage(`{"unexpectedBrokerField":true}`),
		"trailing data": json.RawMessage(`{} {}`),
		"wrong type":    json.RawMessage(`[]`),
		"oversized":     json.RawMessage(`{"pad":"` + strings.Repeat("a", limit) + `"}`),
	}
}

func TestCapabilityMuxDeniesMalformedPayloadsBeforeEveryCapabilityRuns(t *testing.T) {
	t.Parallel()
	for capability := range knownBrokerCapabilities {
		for _, limit := range []int{MaximumBrokerPayloadBytes, 64 << 10} {
			calls := 0
			mux := NewCapabilityMux()
			if err := mux.Register(capability, Operation("probe",
				func(_ context.Context, _ BrokerCall, request muxProbeRequest) (any, error) {
					calls++
					return request, nil
				}).WithPayloadLimit(limit)); err != nil {
				t.Fatalf("register %s: %v", capability, err)
			}
			for name, payload := range malformedBrokerPayloads(limit) {
				if _, err := mux.Do(context.Background(), "app.velvetproject.example", "request-1", capability, "probe",
					payload); !errors.Is(err, ErrBrokerDenied) {
					t.Errorf("%s %s (limit %d) was not denied: %v", capability, name, limit, err)
				}
			}
			if calls != 0 {
				t.Fatalf("%s handler ran %d times for malformed payloads", capability, calls)
			}
			result, err := mux.Do(context.Background(), "app.velvetproject.example", "request-1", capability, "probe",
				json.RawMessage(`{"libraryId":"library-1"}`))
			if err != nil || string(result) != `{"libraryId":"library-1"}` || calls != 1 {
				t.Fatalf("%s well-formed payload: result=%s calls=%d err=%v", capability, result, calls, err)
			}
		}
	}
}

func TestCapabilityMuxRoutesOnlyRegisteredCapabilitiesAndOperations(t *testing.T) {
	t.Parallel()
	mux := NewCapabilityMux()
	var seen BrokerCall
	handler := func(_ context.Context, call BrokerCall, _ struct{}) (any, error) {
		seen = call
		return json.RawMessage(`{"ok":true}`), nil
	}
	if err := mux.Register(BrokerJobSubmit, Operation("submit-task", handler), Operation("submit-batch", handler)); err != nil {
		t.Fatal(err)
	}
	result, err := mux.Do(context.Background(), "app.velvetproject.example", "request-1", BrokerJobSubmit, "submit-batch",
		json.RawMessage(`{}`))
	if err != nil || string(result) != `{"ok":true}` ||
		!reflect.DeepEqual(seen, BrokerCall{ExtensionID: "app.velvetproject.example", RequestID: "request-1", Trace: []string{"app.velvetproject.example"}}) {
		t.Fatalf("routed call: result=%s call=%#v err=%v", result, seen, err)
	}
	for _, route := range []struct {
		capability BrokerCapability
		operation  string
	}{{BrokerJobSubmit, "cancel"}, {BrokerVectorStoreOwn, "submit-task"}} {
		if _, err := mux.Do(context.Background(), "app.velvetproject.example", "request-2", route.capability, route.operation,
			json.RawMessage(`{}`)); !errors.Is(err, ErrBrokerDenied) {
			t.Fatalf("unregistered route %s/%s was not denied: %v", route.capability, route.operation, err)
		}
	}
	if !reflect.DeepEqual(mux.Operations(BrokerJobSubmit), []string{"submit-batch", "submit-task"}) {
		t.Fatalf("operations: %#v", mux.Operations(BrokerJobSubmit))
	}
}

func TestCapabilityMuxRejectsInvalidRegistrations(t *testing.T) {
	t.Parallel()
	handler := Operation("noop", func(context.Context, BrokerCall, struct{}) (any, error) { return nil, nil })
	mux := NewCapabilityMux()
	if err := mux.Register(BrokerJobSubmit, handler); err != nil {
		t.Fatal(err)
	}
	for name, register := range map[string]func() error{
		"duplicate capability": func() error { return mux.Register(BrokerJobSubmit, handler) },
		"unknown capability":   func() error { return mux.Register("http-fetch:allowlist", handler) },
		"no operations":        func() error { return mux.Register(BrokerVectorStoreOwn) },
		"duplicate operation":  func() error { return mux.Register(BrokerVectorStoreOwn, handler, handler) },
		"invalid name": func() error {
			return mux.Register(BrokerVectorStoreOwn, Operation("../escape",
				func(context.Context, BrokerCall, struct{}) (any, error) { return nil, nil }))
		},
		"nil handler": func() error {
			return mux.Register(BrokerVectorStoreOwn, Operation[struct{}]("noop", nil))
		},
	} {
		if err := register(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if !reflect.DeepEqual(mux.Capabilities(), []BrokerCapability{BrokerJobSubmit}) {
		t.Fatalf("rejected registrations changed the mux: %#v", mux.Capabilities())
	}
}

func TestRegistryAdvertisesExactlyTheMuxCapabilities(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if brokers := registry.hostCapabilitiesSnapshot().Brokers; len(brokers) != 0 {
		t.Fatalf("host without a mux advertised brokers: %#v", brokers)
	}
	mux := advertisingMux(t, BrokerVectorStoreOwn, BrokerJobSubmit)
	registry.SetCapabilityMux(mux)
	if brokers := registry.hostCapabilitiesSnapshot().Brokers; !reflect.DeepEqual(brokers,
		[]BrokerCapability{BrokerJobSubmit, BrokerVectorStoreOwn}) {
		t.Fatalf("advertised brokers: %#v", brokers)
	}
}

// A full ancestry may still perform reads or continue an already recorded
// participant's task, but must reject a new mutator before it can commit work.
func TestCapabilityMuxRejectsAncestryOverflowBeforeMutation(t *testing.T) {
	t.Parallel()
	trace := make([]string, MaximumEventTrace)
	for index := range trace {
		trace[index] = fmt.Sprintf("app.velvetproject.origin-%d", index)
	}
	ctx, err := WithEventTrace(context.Background(), trace)
	if err != nil {
		t.Fatal(err)
	}
	mux := NewCapabilityMux()
	mutations, reads := 0, 0
	for _, capability := range []BrokerCapability{BrokerRelationshipProposalWrite, BrokerJobSubmit} {
		if err := mux.Register(capability, Operation("mutate", func(ctx context.Context, call BrokerCall, _ struct{}) (any, error) {
			mutations++
			if len(call.Trace) != MaximumEventTrace || !reflect.DeepEqual(EventTrace(ctx), call.Trace) {
				t.Fatalf("ancestry changed: %+v", call)
			}
			return map[string]bool{"ok": true}, nil
		})); err != nil {
			t.Fatal(err)
		}
		if _, err := mux.Do(ctx, "app.velvetproject.newcomer", "request", capability, "mutate", json.RawMessage(`{}`)); !errors.Is(err, ErrBrokerDenied) {
			t.Fatalf("overflow mutation admitted: %v", err)
		}
	}
	if mutations != 0 {
		t.Fatal("overflow reached a mutating broker")
	}
	if err := mux.Register(BrokerMetadataEvidenceRead, Operation("read", func(context.Context, BrokerCall, struct{}) (any, error) { reads++; return struct{}{}, nil })); err != nil {
		t.Fatal(err)
	}
	if _, err := mux.Do(ctx, "app.velvetproject.newcomer", "read", BrokerMetadataEvidenceRead, "read", json.RawMessage(`{}`)); err != nil || reads != 1 {
		t.Fatalf("bounded read was denied: %v", err)
	}
	if _, err := mux.Do(ctx, trace[0], "continue", BrokerRelationshipProposalWrite, "mutate", json.RawMessage(`{}`)); err != nil || mutations != 1 {
		t.Fatalf("same-participant task grew trace: %v", err)
	}
}
