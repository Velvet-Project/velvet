package extensions

import (
	"sort"
	"strings"
)

type BrokerCapability string

const (
	BrokerJobSubmit                 BrokerCapability = "job:submit"
	BrokerMediaSampleRead           BrokerCapability = "media-sample:read"
	BrokerRelationshipProposalWrite BrokerCapability = "relationship-proposal:write"
	BrokerVectorStoreOwn            BrokerCapability = "vector-store:own"
	BrokerFaceInferenceRun          BrokerCapability = "face-inference:run"
	BrokerMetadataEvidenceRead      BrokerCapability = "metadata-evidence:read"
	// The protocol brokers run as the protocol request's principal, under
	// that user's effective client policy (protocol.go).
	BrokerCatalogQuery   BrokerCapability = "catalog:query"
	BrokerUserDataAccess BrokerCapability = "user-data:access"
	BrokerPlaybackPlan   BrokerCapability = "playback:plan"
)

var knownBrokerCapabilities = map[BrokerCapability]struct{}{
	BrokerJobSubmit: {}, BrokerMediaSampleRead: {}, BrokerRelationshipProposalWrite: {}, BrokerVectorStoreOwn: {},
	BrokerFaceInferenceRun: {}, BrokerMetadataEvidenceRead: {},
	BrokerCatalogQuery: {}, BrokerUserDataAccess: {}, BrokerPlaybackPlan: {},
}

// protocolBrokers are the brokers only a protocol request may call: each
// acts as the request's principal, which no other invocation carries.
var protocolBrokers = map[BrokerCapability]struct{}{
	BrokerCatalogQuery: {}, BrokerUserDataAccess: {}, BrokerPlaybackPlan: {},
}

type DatabaseCapabilities struct {
	Driver   string   `json:"driver"`
	Features []string `json:"features"`
}

type HostCapabilities struct {
	Database DatabaseCapabilities `json:"database"`
	Brokers  []BrokerCapability   `json:"brokers"`
}

type DatabaseRequirement struct {
	Driver      string `json:"driver"`
	Feature     string `json:"feature,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// SetHostDatabase records the database driver and vector features the host
// offers extensions. Broker capabilities are advertised from the installed
// CapabilityMux and are not set here.
func (registry *Registry) SetHostDatabase(database DatabaseCapabilities) {
	database = normalizeHostCapabilities(HostCapabilities{Database: database}).Database
	registry.hostMu.Lock()
	registry.hostDatabase = database
	registry.hostMu.Unlock()
}

func (registry *Registry) hostCapabilitiesSnapshot() HostCapabilities {
	registry.hostMu.RLock()
	database := registry.hostDatabase
	mux := registry.capabilities
	registry.hostMu.RUnlock()
	database.Features = append([]string(nil), database.Features...)
	return normalizeHostCapabilities(HostCapabilities{Database: database, Brokers: mux.Capabilities()})
}

func normalizeHostCapabilities(capabilities HostCapabilities) HostCapabilities {
	capabilities.Database.Driver = strings.ToLower(strings.TrimSpace(capabilities.Database.Driver))
	features := make(map[string]struct{}, len(capabilities.Database.Features))
	for _, feature := range capabilities.Database.Features {
		feature = strings.ToLower(strings.TrimSpace(feature))
		if feature == "pgvector" || feature == "sqlite-vec" {
			features[feature] = struct{}{}
		}
	}
	capabilities.Database.Features = capabilities.Database.Features[:0]
	for feature := range features {
		capabilities.Database.Features = append(capabilities.Database.Features, feature)
	}
	sort.Strings(capabilities.Database.Features)
	brokers := make(map[BrokerCapability]struct{}, len(capabilities.Brokers))
	for _, broker := range capabilities.Brokers {
		if _, known := knownBrokerCapabilities[broker]; known {
			brokers[broker] = struct{}{}
		}
	}
	capabilities.Brokers = capabilities.Brokers[:0]
	for broker := range brokers {
		capabilities.Brokers = append(capabilities.Brokers, broker)
	}
	sort.Slice(capabilities.Brokers, func(left, right int) bool { return capabilities.Brokers[left] < capabilities.Brokers[right] })
	return capabilities
}

func manifestCompatibleWithHost(manifest Manifest, host HostCapabilities) bool {
	available := make(map[BrokerCapability]struct{}, len(host.Brokers))
	for _, broker := range host.Brokers {
		available[broker] = struct{}{}
	}
	for _, required := range manifest.RequiredBrokers {
		if _, exists := available[required]; !exists {
			return false
		}
	}
	if len(manifest.DatabaseRequirements) == 0 {
		return true
	}
	features := make(map[string]struct{}, len(host.Database.Features))
	for _, feature := range host.Database.Features {
		features[feature] = struct{}{}
	}
	for _, requirement := range manifest.DatabaseRequirements {
		if requirement.Driver != host.Database.Driver {
			continue
		}
		if requirement.Feature == "" {
			return true
		}
		if _, exists := features[requirement.Feature]; exists {
			return true
		}
	}
	return false
}

func validHostRequirements(manifest Manifest) bool {
	if len(manifest.RequiredBrokers) > len(knownBrokerCapabilities) || len(manifest.DatabaseRequirements) > 3 {
		return false
	}
	seenBrokers := map[BrokerCapability]struct{}{}
	for _, broker := range manifest.RequiredBrokers {
		if _, known := knownBrokerCapabilities[broker]; !known {
			return false
		}
		if _, duplicate := seenBrokers[broker]; duplicate {
			return false
		}
		seenBrokers[broker] = struct{}{}
	}
	seenDrivers := map[string]struct{}{}
	recommended := 0
	for _, requirement := range manifest.DatabaseRequirements {
		if requirement.Driver != "sqlite" && requirement.Driver != "postgres" {
			return false
		}
		if _, duplicate := seenDrivers[requirement.Driver]; duplicate {
			return false
		}
		seenDrivers[requirement.Driver] = struct{}{}
		if requirement.Feature != "" && requirement.Feature != "pgvector" && requirement.Feature != "sqlite-vec" {
			return false
		}
		if requirement.Driver == "postgres" && requirement.Feature == "sqlite-vec" ||
			requirement.Driver == "sqlite" && requirement.Feature == "pgvector" {
			return false
		}
		if requirement.Recommended {
			recommended++
		}
	}
	return recommended <= 1
}
