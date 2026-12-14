package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/pluginid"
)

// ReservedIDPrefixes are the first-party plugin namespaces. Only official or
// bundled packages may install or upgrade an ID under one of them.
var ReservedIDPrefixes = []string{pluginid.LegacyPrefix, pluginid.Prefix}

// ReservedID reports whether id is in a first-party namespace.
func ReservedID(id string) bool {
	for _, prefix := range ReservedIDPrefixes {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

var (
	// ErrReservedID is a third-party package that claims a first-party ID.
	ErrReservedID = errors.New("extension ID is reserved for official plugins")
	// ErrOriginMismatch is a package whose origin class differs from the
	// installed one's: official and bundled never replace third-party, and
	// third-party never replaces either.
	ErrOriginMismatch = errors.New("extension package comes from a different origin than the installation")
)

// OriginKind is where a package came from.
type OriginKind string

const (
	OriginOfficial   OriginKind = "official"
	OriginBundled    OriginKind = "bundled"
	OriginThirdParty OriginKind = "third-party"
)

// UploadSourceID is the source ID of packages an administrator uploads.
const UploadSourceID = "upload"

// Only the server-configured private feed may own this namespace.
const PrivateSourceID = "private-github"
const PrivatePrefix = "private.velvetproject."

// Origin is where an installation's package came from. Official and bundled
// packages are first party; everything else is third party.
type Origin struct {
	SourceID string     `json:"sourceId"`
	Kind     OriginKind `json:"kind"`
	// Signer is the verified Sigstore identity of an official package.
	Signer string `json:"signer,omitempty"`
	// Inferred marks an origin Core inferred for an installation from before
	// origins were recorded (inferredOrigin).
	Inferred bool `json:"inferred,omitempty"`
}

// OfficialOrigin is a package from the official source with a verified bundle.
func OfficialOrigin(sourceID, signer string) Origin {
	return Origin{SourceID: sourceID, Kind: OriginOfficial, Signer: signer}
}

// BundledOrigin is a package the server ships in its bundled directory.
func BundledOrigin() Origin { return Origin{SourceID: "bundled", Kind: OriginBundled} }

// ThirdPartyOrigin is a package from a third-party source or an upload.
func ThirdPartyOrigin(sourceID string) Origin {
	return Origin{SourceID: sourceID, Kind: OriginThirdParty}
}

// FirstParty reports whether the origin is official or bundled.
func (origin Origin) FirstParty() bool {
	return origin.Kind == OriginOfficial || origin.Kind == OriginBundled
}

// SameClass reports whether two origins are both first party or both third party.
func (origin Origin) SameClass(other Origin) bool { return origin.FirstParty() == other.FirstParty() }

func (origin Origin) valid() bool {
	if origin.SourceID == "" || len(origin.SourceID) > 64 || len(origin.Signer) > 512 {
		return false
	}
	switch origin.Kind {
	case OriginOfficial:
		return origin.Signer != "" || origin.Inferred
	case OriginBundled, OriginThirdParty:
		return true
	}
	return false
}

// inferredOrigin is the origin of an installation, or of retained data, from
// before origins were recorded. A reserved ID could then come only from an
// explicit admin choice of another source, so it is taken as first party and
// keeps receiving official updates; every other ID is third party.
func inferredOrigin(id string) Origin {
	if ReservedID(id) {
		return Origin{SourceID: "official", Kind: OriginOfficial, Inferred: true}
	}
	return Origin{SourceID: "unknown", Kind: OriginThirdParty, Inferred: true}
}

const originFile = "origin.json"

// checkOrigin refuses an origin that is invalid, or a third-party package for
// a reserved ID or an ID the official index lists.
func (registry *Registry) checkOrigin(id string, origin Origin) error {
	if !origin.valid() {
		return ErrInvalid
	}
	if strings.HasPrefix(id, PrivatePrefix) != (origin.SourceID == PrivateSourceID && origin.Kind == OriginThirdParty) {
		return ErrReservedID
	}
	if origin.FirstParty() {
		return nil
	}
	if ReservedID(id) {
		return ErrReservedID
	}
	official, err := registry.officialIDs()
	if err != nil {
		return err
	}
	if official[id] {
		return ErrReservedID
	}
	return nil
}

// writeOrigin records origin beside the extension's data, where it survives
// an uninstall that keeps the data.
func (registry *Registry) writeOrigin(id string, origin Origin) error {
	root := registry.extensionRoot(id)
	if err := os.MkdirAll(root, 0o750); err != nil {
		return fmt.Errorf("create extension directory: %w", err)
	}
	payload, err := json.Marshal(origin)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(root, originFile), payload)
}

// retainedOrigin is the origin of data an uninstall kept for id, or false
// when nothing was kept.
func (registry *Registry) retainedOrigin(id string) (Origin, bool, error) {
	root := registry.extensionRoot(id)
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return Origin{}, false, nil
	} else if err != nil {
		return Origin{}, false, err
	}
	payload, err := os.ReadFile(filepath.Join(root, originFile))
	if errors.Is(err, fs.ErrNotExist) {
		return inferredOrigin(id), true, nil
	}
	if err != nil {
		return Origin{}, false, fmt.Errorf("read extension origin: %w", err)
	}
	var origin Origin
	if json.Unmarshal(payload, &origin) != nil || !origin.valid() {
		// An unreadable record proves nothing, so the data is not reused.
		return Origin{Kind: "unknown"}, true, nil
	}
	return origin, true, nil
}

// resetForeignData erases what an earlier installation of id kept when the
// new package comes from another origin class: extension-owned files,
// broker-owned data, provider credentials and invocation evidence.
func (registry *Registry) resetForeignData(ctx context.Context, id string, origin Origin) error {
	retained, found, err := registry.retainedOrigin(id)
	if err != nil || !found {
		return err
	}
	if retained.Kind != "unknown" && retained.SameClass(origin) {
		return nil
	}
	if eraser := registry.capabilityMux(); eraser != nil {
		if err := eraser.DeleteExtensionData(ctx, id); err != nil {
			return fmt.Errorf("delete broker-owned extension data: %w", err)
		}
	}
	if eraser := registry.providerCredentialEraser(); eraser != nil {
		if err := eraser.DeleteExtensionData(ctx, id); err != nil {
			return fmt.Errorf("delete extension provider credentials: %w", err)
		}
	}
	if err := os.RemoveAll(registry.extensionRoot(id)); err != nil {
		return fmt.Errorf("delete extension-owned data: %w", err)
	}
	return registry.purgeInvocationEvidence(ctx, id)
}

// SetProviderCredentialEraser sets what removes the provider credentials Core
// holds for a plugin ID. It runs when the ID is reinstalled from another
// origin class, so a replacement never receives them.
func (registry *Registry) SetProviderCredentialEraser(eraser CapabilityDataEraser) {
	registry.hostMu.Lock()
	registry.credentialEraser = eraser
	registry.hostMu.Unlock()
}

func (registry *Registry) providerCredentialEraser() CapabilityDataEraser {
	registry.hostMu.RLock()
	defer registry.hostMu.RUnlock()
	return registry.credentialEraser
}

// RecordOfficialIDs adds the IDs a verified official index lists to the IDs
// only first-party packages may use. The set never shrinks.
func (registry *Registry) RecordOfficialIDs(ctx context.Context, ids []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	known, err := registry.officialIDs()
	if err != nil {
		return err
	}
	changed := false
	for _, id := range ids {
		if id != "" && len(id) <= 160 && !known[id] {
			known[id], changed = true, true
		}
	}
	if !changed {
		return nil
	}
	list := make([]string, 0, len(known))
	for id := range known {
		list = append(list, id)
	}
	sort.Strings(list)
	payload, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(registry.root, "official-ids.json"), payload)
}

func (registry *Registry) officialIDs() (map[string]bool, error) {
	payload, err := os.ReadFile(filepath.Join(registry.root, "official-ids.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read official plugin IDs: %w", err)
	}
	var list []string
	if err := json.Unmarshal(payload, &list); err != nil {
		return nil, fmt.Errorf("decode official plugin IDs: %w", err)
	}
	known := make(map[string]bool, len(list))
	for _, id := range list {
		known[id] = true
	}
	return known, nil
}

// writeFileAtomic replaces path with payload by rename.
func writeFileAtomic(path string, payload []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err = temporary.Write(payload); err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}
