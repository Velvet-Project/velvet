package extensions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"sync"
)

// MaximumBrokerPayloadBytes bounds every broker request payload. Operations
// may lower the bound with WithPayloadLimit but never raise it.
const MaximumBrokerPayloadBytes = 1 << 20

// BrokerCall identifies the admitted caller of one broker operation. The
// extension ID is the immutable package ID the registry already verified.
type BrokerCall struct {
	ExtensionID string
	RequestID   string
	// Trace is host-owned causal ancestry, never decoded from the guest payload.
	Trace []string
}

// BrokerOperation is one named operation of a broker capability. The mux
// strictly decodes the payload into the operation's request type before the
// operation runs, so an operation only ever sees a well-formed request.
type BrokerOperation struct {
	name         string
	payloadLimit int
	invoke       func(context.Context, BrokerCall, json.RawMessage) (any, error)
}

// Operation declares a broker operation whose payload decodes into Request.
// The handler's result is encoded as the JSON response; a json.RawMessage
// result is returned as is.
func Operation[Request any](name string, handle func(context.Context, BrokerCall, Request) (any, error)) BrokerOperation {
	operation := BrokerOperation{name: name, payloadLimit: MaximumBrokerPayloadBytes}
	if handle != nil {
		operation.invoke = func(ctx context.Context, call BrokerCall, payload json.RawMessage) (any, error) {
			var request Request
			if err := decodeBrokerPayload(payload, &request); err != nil {
				return nil, err
			}
			return handle(ctx, call, request)
		}
	}
	return operation
}

// WithPayloadLimit lowers the payload bound for this operation.
func (operation BrokerOperation) WithPayloadLimit(limit int) BrokerOperation {
	if limit > 0 && limit < operation.payloadLimit {
		operation.payloadLimit = limit
	}
	return operation
}

// CapabilityMux is the only registration point for extension broker
// capabilities. A registered capability is routed, strictly decoded, and
// advertised to extensions through the registry's host capabilities.
type CapabilityMux struct {
	mu           sync.RWMutex
	capabilities map[BrokerCapability]map[string]BrokerOperation
	dataOwners   []CapabilityDataEraser
}

func NewCapabilityMux() *CapabilityMux {
	return &CapabilityMux{capabilities: map[BrokerCapability]map[string]BrokerOperation{}}
}

// Register makes a capability available to extensions that declare it. It
// fails for unknown or duplicate capabilities and for invalid operations.
func (mux *CapabilityMux) Register(capability BrokerCapability, operations ...BrokerOperation) error {
	if mux == nil || len(operations) == 0 {
		return ErrBrokerDenied
	}
	if _, known := knownBrokerCapabilities[capability]; !known {
		return ErrBrokerDenied
	}
	byName := make(map[string]BrokerOperation, len(operations))
	for _, operation := range operations {
		if operation.invoke == nil || !identifierPattern.MatchString(operation.name) {
			return ErrBrokerDenied
		}
		if _, duplicate := byName[operation.name]; duplicate {
			return ErrConflict
		}
		byName[operation.name] = operation
	}
	mux.mu.Lock()
	defer mux.mu.Unlock()
	if _, duplicate := mux.capabilities[capability]; duplicate {
		return ErrConflict
	}
	mux.capabilities[capability] = byName
	return nil
}

// RegisterDataOwner adds broker-owned state which lives outside extension
// workspaces. Every owner is erased on permanent uninstall; an owner which
// also exports and imports takes part in protected backup and restore.
func (mux *CapabilityMux) RegisterDataOwner(owner CapabilityDataEraser) error {
	if mux == nil || owner == nil {
		return ErrBrokerDenied
	}
	mux.mu.Lock()
	defer mux.mu.Unlock()
	mux.dataOwners = append(mux.dataOwners, owner)
	return nil
}

// Capabilities lists the registered capabilities in stable order.
func (mux *CapabilityMux) Capabilities() []BrokerCapability {
	if mux == nil {
		return nil
	}
	mux.mu.RLock()
	defer mux.mu.RUnlock()
	capabilities := make([]BrokerCapability, 0, len(mux.capabilities))
	for capability := range mux.capabilities {
		capabilities = append(capabilities, capability)
	}
	sort.Slice(capabilities, func(left, right int) bool { return capabilities[left] < capabilities[right] })
	return capabilities
}

// Operations lists a registered capability's operation names in stable order.
func (mux *CapabilityMux) Operations(capability BrokerCapability) []string {
	if mux == nil {
		return nil
	}
	mux.mu.RLock()
	defer mux.mu.RUnlock()
	names := make([]string, 0, len(mux.capabilities[capability]))
	for name := range mux.capabilities[capability] {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Do routes one broker request. Unknown capabilities or operations and any
// payload which is empty, oversized, malformed, carries unknown fields, or
// has trailing data are denied before the operation runs.
func (mux *CapabilityMux) Do(ctx context.Context, extensionID, requestID string, capability BrokerCapability,
	operationName string, payload json.RawMessage) (json.RawMessage, error) {
	if mux == nil {
		return nil, ErrBrokerDenied
	}
	mux.mu.RLock()
	operation, exists := mux.capabilities[capability][operationName]
	mux.mu.RUnlock()
	if !exists || len(payload) > operation.payloadLimit {
		return nil, ErrBrokerDenied
	}
	trace := EventTrace(ctx)
	// These are the only catalog-producing capabilities: one writes immediately,
	// the other persists a task which may write later. Read/private-index brokers
	// remain usable at the trace limit.
	if capability == BrokerRelationshipProposalWrite || capability == BrokerJobSubmit {
		if !identifierPattern.MatchString(extensionID) {
			return nil, ErrBrokerDenied
		}
		if !containsString(trace, extensionID) {
			trace = append(trace, extensionID)
		}
	}
	brokerContext, err := WithEventTrace(ctx, trace)
	if err != nil {
		return nil, errors.Join(ErrBrokerDenied, err)
	}
	result, err := operation.invoke(brokerContext, BrokerCall{ExtensionID: extensionID, RequestID: requestID, Trace: append([]string(nil), trace...)}, payload)
	if err != nil {
		return nil, err
	}
	if raw, ok := result.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(result)
}

func decodeBrokerPayload(payload json.RawMessage, target any) error {
	if len(payload) == 0 || len(payload) > MaximumBrokerPayloadBytes || !json.Valid(payload) {
		return ErrBrokerDenied
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.Join(ErrBrokerDenied, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return ErrBrokerDenied
	}
	return nil
}

func (mux *CapabilityMux) ExportExtensionData(ctx context.Context, extensionID string, destination io.Writer) error {
	owner, err := mux.dataTransferOwner(extensionID, true)
	if err != nil {
		return err
	}
	if owner == nil {
		return nil
	}
	return owner.(CapabilityDataExporter).ExportExtensionData(ctx, extensionID, destination)
}

func (mux *CapabilityMux) ImportExtensionData(ctx context.Context, extensionID string, source io.Reader) error {
	owner, err := mux.dataTransferOwner(extensionID, false)
	if err != nil {
		return err
	}
	if owner == nil {
		return nil
	}
	return owner.(CapabilityDataImporter).ImportExtensionData(ctx, extensionID, source)
}

func (mux *CapabilityMux) dataTransferOwner(extensionID string, export bool) (CapabilityDataEraser, error) {
	if mux == nil || !identifierPattern.MatchString(extensionID) {
		return nil, ErrBrokerDenied
	}
	mux.mu.RLock()
	defer mux.mu.RUnlock()
	var selected CapabilityDataEraser
	for _, owner := range mux.dataOwners {
		eligible := false
		if export {
			_, eligible = owner.(CapabilityDataExporter)
		} else {
			_, eligible = owner.(CapabilityDataImporter)
		}
		if !eligible {
			continue
		}
		if selected != nil && selected != owner {
			return nil, ErrConflict
		}
		selected = owner
	}
	return selected, nil
}

func (mux *CapabilityMux) DeleteExtensionData(ctx context.Context, extensionID string) error {
	if mux == nil || !identifierPattern.MatchString(extensionID) {
		return ErrBrokerDenied
	}
	mux.mu.RLock()
	owners := append([]CapabilityDataEraser(nil), mux.dataOwners...)
	mux.mu.RUnlock()
	for _, owner := range owners {
		if err := owner.DeleteExtensionData(ctx, extensionID); err != nil {
			return err
		}
	}
	return nil
}

// RenameExtensionData moves the data every broker that can keeps for from to
// to. Brokers that keep nothing per plugin ID are skipped.
func (mux *CapabilityMux) RenameExtensionData(ctx context.Context, from, to string) error {
	if mux == nil || !identifierPattern.MatchString(from) || !identifierPattern.MatchString(to) {
		return ErrBrokerDenied
	}
	mux.mu.RLock()
	owners := append([]CapabilityDataEraser(nil), mux.dataOwners...)
	mux.mu.RUnlock()
	for _, owner := range owners {
		renamer, ok := owner.(CapabilityDataRenamer)
		if !ok {
			continue
		}
		if err := renamer.RenameExtensionData(ctx, from, to); err != nil {
			return err
		}
	}
	return nil
}
