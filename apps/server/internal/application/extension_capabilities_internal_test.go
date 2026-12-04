package application

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensionevidence"
	"github.com/Velvet-Project/velvet-server/internal/extensionjobs"
	"github.com/Velvet-Project/velvet-server/internal/extensionrelationships"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/extensionvector"
	"github.com/Velvet-Project/velvet-server/internal/faceinference"
)

// TestEveryExtensionCapabilityDeniesMalformedPayloads drives every operation
// of every capability the host registers with malformed payloads. That the
// mux denies them before the operation runs is proven in package extensions;
// this covers the host's real registrations, operation by operation.
func TestEveryExtensionCapabilityDeniesMalformedPayloads(t *testing.T) {
	mux, err := newExtensionCapabilityMux(extensionCapabilityBrokers{
		jobs: &extensionjobs.Broker{}, relationships: &extensionrelationships.Broker{},
		evidence: &extensionevidence.Broker{}, vector: &extensionvector.Broker{}, face: &faceinference.Service{},
	})
	if err != nil {
		t.Fatalf("register capabilities: %v", err)
	}
	want := []extensions.BrokerCapability{extensions.BrokerFaceInferenceRun, extensions.BrokerJobSubmit,
		extensions.BrokerMediaSampleRead, extensions.BrokerMetadataEvidenceRead, extensions.BrokerRelationshipProposalWrite,
		extensions.BrokerVectorStoreOwn}
	if got := mux.Capabilities(); !reflect.DeepEqual(got, want) {
		t.Fatalf("registered capabilities = %v, want %v", got, want)
	}
	payloads := map[string]json.RawMessage{
		"empty":         nil,
		"invalid json":  json.RawMessage(`{"libraryId":`),
		"unknown field": json.RawMessage(`{"unexpectedBrokerField":true}`),
		"trailing data": json.RawMessage(`{} {}`),
		"wrong type":    json.RawMessage(`[]`),
		"oversized": json.RawMessage(`{"pad":"` +
			strings.Repeat("a", extensions.MaximumBrokerPayloadBytes) + `"}`),
	}
	for _, capability := range mux.Capabilities() {
		operations := mux.Operations(capability)
		if len(operations) == 0 {
			t.Fatalf("%s has no operations", capability)
		}
		for _, operation := range operations {
			for name, payload := range payloads {
				result, err := mux.Do(context.Background(), "app.velvetproject.example", "request-1", capability, operation, payload)
				if !errors.Is(err, extensions.ErrBrokerDenied) || result != nil {
					t.Errorf("%s/%s accepted %s payload: result=%s err=%v", capability, operation, name, result, err)
				}
			}
		}
	}
}

func TestOptionalExtensionCapabilitiesAreNotAdvertisedWhenAbsent(t *testing.T) {
	mux, err := newExtensionCapabilityMux(extensionCapabilityBrokers{
		jobs: &extensionjobs.Broker{}, relationships: &extensionrelationships.Broker{},
		evidence: &extensionevidence.Broker{},
	})
	if err != nil {
		t.Fatalf("register capabilities: %v", err)
	}
	want := []extensions.BrokerCapability{extensions.BrokerJobSubmit, extensions.BrokerMetadataEvidenceRead,
		extensions.BrokerRelationshipProposalWrite}
	if got := mux.Capabilities(); !reflect.DeepEqual(got, want) {
		t.Fatalf("registered capabilities = %v, want %v", got, want)
	}
}
