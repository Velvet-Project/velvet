package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

var (
	ErrBrokerDenied   = errors.New("extension capability broker request denied")
	ErrBrokerTooLarge = errors.New("extension capability broker response exceeds limit")
)

// CapabilityDataEraser removes broker-owned state which lives outside the
// extension workspace. Implementations must be idempotent and package-scoped.
type CapabilityDataEraser interface {
	DeleteExtensionData(context.Context, string) error
}

type CapabilityDataExporter interface {
	ExportExtensionData(context.Context, string, io.Writer) error
}

type CapabilityDataImporter interface {
	ImportExtensionData(context.Context, string, io.Reader) error
}

// SetCapabilityMux installs the broker capabilities extensions may call. The
// mux is the only seam for privileged host operations other than allowlisted
// HTTP: extensions receive neither database handles nor filesystem paths, and
// every request is scoped to the immutable package ID. The mux's registered
// capabilities are what the host advertises to extensions.
func (registry *Registry) SetCapabilityMux(mux *CapabilityMux) {
	registry.hostMu.Lock()
	registry.capabilities = mux
	registry.hostMu.Unlock()
}

// capabilityMux returns the installed mux, or nil when none is installed.
func (registry *Registry) capabilityMux() *CapabilityMux {
	registry.hostMu.RLock()
	defer registry.hostMu.RUnlock()
	return registry.capabilities
}

func (registry *Registry) SetCapabilityAuditRecorder(audit extensionbroker.AuditRecorder) {
	registry.hostMu.Lock()
	registry.capabilityAudit = audit
	registry.hostMu.Unlock()
}

func (registry *Registry) runCapabilityBroker(ctx context.Context, item Installation,
	request *BrokerRequest) (json.RawMessage, error) {
	if request == nil || request.RequestID == "" || request.Capability == "" ||
		!identifierPattern.MatchString(request.Operation) || len(request.Payload) > 1<<20 ||
		(len(request.Payload) != 0 && !json.Valid(request.Payload)) ||
		!containsBroker(item.Manifest.RequiredBrokers, request.Capability) {
		return nil, ErrBrokerDenied
	}
	registry.hostMu.RLock()
	broker := registry.capabilities
	audit := registry.capabilityAudit
	registry.hostMu.RUnlock()
	if broker == nil || audit == nil {
		return nil, ErrBrokerDenied
	}
	items, err := registry.List(ctx)
	if err != nil {
		return nil, err
	}
	index := findInstallation(items, item.Manifest.ID)
	if index < 0 || items[index].State != StateEnabled || items[index].Digest != item.Digest ||
		!items[index].UpdatedAt.Equal(item.UpdatedAt) ||
		!containsBroker(items[index].Manifest.RequiredBrokers, request.Capability) ||
		!brokerCallerAllowed(items[index], request.Capability) {
		return nil, ErrBrokerDenied
	}
	auditEvent := extensionbroker.AuditEvent{ContractVersion: extensionbroker.ContractVersion,
		ExtensionID: item.Manifest.ID, RequestID: request.RequestID, Method: request.Operation,
		Host: string(request.Capability), Outcome: "attempted", OccurredAt: time.Now().UTC()}
	if err := audit.RecordExtensionBrokerAudit(ctx, auditEvent); err != nil {
		return nil, fmt.Errorf("%w: record capability attempt", extensionbroker.ErrAuditUnavailable)
	}
	payload, err := broker.Do(ctx, item.Manifest.ID, request.RequestID, request.Capability, request.Operation, request.Payload)
	if err != nil {
		auditEvent.Outcome = brokerErrorCode(err)
		auditEvent.OccurredAt = time.Now().UTC()
		if auditErr := audit.RecordExtensionBrokerAudit(context.WithoutCancel(ctx), auditEvent); auditErr != nil {
			return nil, errors.Join(err, extensionbroker.ErrAuditUnavailable)
		}
		return nil, err
	}
	if int64(len(payload)) > item.Manifest.Limits.MaxResponseBytes || len(payload) > 8<<20 ||
		(len(payload) != 0 && !json.Valid(payload)) {
		resultErr := ErrBrokerTooLarge
		auditEvent.Outcome = "response_too_large"
		if len(payload) <= 8<<20 && int64(len(payload)) <= item.Manifest.Limits.MaxResponseBytes {
			resultErr = ErrBrokerDenied
			auditEvent.Outcome = "failed"
		}
		auditEvent.OccurredAt = time.Now().UTC()
		if auditErr := audit.RecordExtensionBrokerAudit(context.WithoutCancel(ctx), auditEvent); auditErr != nil {
			return nil, errors.Join(resultErr, extensionbroker.ErrAuditUnavailable)
		}
		return nil, resultErr
	}
	auditEvent.Outcome = "completed"
	auditEvent.OccurredAt = time.Now().UTC()
	if err := audit.RecordExtensionBrokerAudit(ctx, auditEvent); err != nil {
		return nil, fmt.Errorf("%w: record capability completion", extensionbroker.ErrAuditUnavailable)
	}
	return payload, nil
}

// firstPartyBrokers are capabilities only one first-party plugin may call,
// whatever another manifest declares.
var firstPartyBrokers = map[BrokerCapability]string{
	BrokerFaceInferenceRun: peopleIdentificationExtensionID,
	BrokerMediaSampleRead:  peopleIdentificationExtensionID,
}

// brokerCallerAllowed reports whether item may call capability: a first-party
// broker only from its plugin ID with an official or bundled origin.
func brokerCallerAllowed(item Installation, capability BrokerCapability) bool {
	owner, restricted := firstPartyBrokers[capability]
	return !restricted || (item.Manifest.ID == owner && item.Origin.FirstParty())
}

func containsBroker(values []BrokerCapability, target BrokerCapability) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func brokerErrorCode(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, ErrBrokerDenied):
		return "denied"
	case errors.Is(err, ErrBrokerTooLarge):
		return "response_too_large"
	default:
		return "failed"
	}
}
