package extensions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle"
)

var (
	ErrClientPluginOrigin         = errors.New("client plugins install only from the official signed source")
	ErrClientPluginSlugTaken      = errors.New("another enabled client plugin uses this slug")
	ErrClientPluginAPIUnsupported = errors.New("client plugin needs an unsupported API version")
)

// clientOriginAllowed refuses a client or protocol plugin that is not an official release with a verified signer.
func clientOriginAllowed(manifest Manifest, origin Origin) error {
	if (manifest.Distribution == DistributionClientPlugin || manifest.Protocol != nil) &&
		(origin.Kind != OriginOfficial || origin.Signer == "" || origin.Inferred) {
		return ErrClientPluginOrigin
	}
	return nil
}

// clientBundleEntry is a cached parse: a bundle, or the failure that every later call repeats.
type clientBundleEntry struct {
	bundle *clientbundle.Bundle
	err    error
}

// clientBundle parses an installation's bundle once per digest; a failed parse is remembered and logged once.
// A read error is returned without caching, so a transient failure heals.
func (registry *Registry) clientBundle(item Installation) (*clientbundle.Bundle, error) {
	registry.clientMu.Lock()
	defer registry.clientMu.Unlock()
	if entry, ok := registry.clientBundles[item.Digest]; ok {
		return entry.bundle, entry.err
	}
	data, err := registry.readPackage(item.Manifest, item.Digest)
	if err != nil {
		return nil, err
	}
	entry := clientBundleEntry{}
	if entry.bundle, err = clientbundle.Parse(data); err != nil {
		entry.err = fmt.Errorf("client plugin %s: %w", item.Manifest.ID, err)
		slog.Error("parse client plugin bundle", "extension_id", item.Manifest.ID, "error", entry.err)
	}
	if registry.clientBundles == nil {
		registry.clientBundles = map[string]clientBundleEntry{}
	}
	registry.clientBundles[item.Digest] = entry
	return entry.bundle, entry.err
}

// pruneClientBundles drops cached bundles whose digest is not in live.
func (registry *Registry) pruneClientBundles(live map[string]struct{}) {
	registry.clientMu.Lock()
	defer registry.clientMu.Unlock()
	for digest := range registry.clientBundles {
		if _, ok := live[digest]; !ok {
			delete(registry.clientBundles, digest)
		}
	}
}

// checkClientEnable runs, under registry.mu, before candidate becomes enabled; items may hold an older candidate.
func (registry *Registry) checkClientEnable(items []Installation, candidate Installation) error {
	if candidate.Manifest.Distribution != DistributionClientPlugin {
		return nil
	}
	if err := clientOriginAllowed(candidate.Manifest, candidate.Origin); err != nil {
		return err
	}
	bundle, err := registry.clientBundle(candidate)
	if err != nil {
		return err
	}
	return registry.checkClientManifest(items, candidate.Manifest.ID, bundle.Manifest())
}

// checkClientUpdate refuses, before anything is replaced, a client plugin update that could not be enabled.
// A plugin the update leaves disabled may share a slug, so it is not checked.
func (registry *Registry) checkClientUpdate(ctx context.Context, manifest Manifest, executable []byte) error {
	if manifest.Distribution != DistributionClientPlugin {
		return nil
	}
	items, err := registry.List(ctx)
	if err != nil {
		return err
	}
	index := findInstallation(items, manifest.ID)
	if index < 0 {
		return ErrNotFound
	}
	if retryTarget(items[index]) != StateEnabled {
		return nil
	}
	bundle, err := clientbundle.Parse(executable)
	if err != nil {
		return fmt.Errorf("client plugin %s: %w", manifest.ID, err)
	}
	return registry.checkClientManifest(items, manifest.ID, bundle.Manifest())
}

// checkClientManifest checks the API version of id's bundle manifest and that no other enabled plugin holds its slug.
func (registry *Registry) checkClientManifest(items []Installation, id string, manifest clientbundle.Manifest) error {
	if !clientbundle.SupportedAPIVersion(manifest.APIVersion) {
		return ErrClientPluginAPIUnsupported
	}
	for _, other := range items {
		if other.Manifest.ID == id || other.State != StateEnabled ||
			other.Manifest.Distribution != DistributionClientPlugin {
			continue
		}
		otherBundle, err := registry.clientBundle(other)
		if errors.Is(err, clientbundle.ErrInvalid) {
			continue // its bundle never serves, so it holds no slug
		}
		if err != nil {
			return err
		}
		if otherBundle.Manifest().Slug == manifest.Slug {
			return ErrClientPluginSlugTaken
		}
	}
	return nil
}

// ClientPlugin is an enabled client plugin whose bundle verified.
type ClientPlugin struct {
	ID, Name, Version, Digest string
	Manifest                  clientbundle.Manifest
}

type liveClientPlugin struct {
	ClientPlugin
	bundle *clientbundle.Bundle
}

// liveClientPlugins reads registry state and returns enabled, official, verified plugins sorted by ID, one per slug.
// It prunes cached bundles of digests that are no longer installed, on every call.
func (registry *Registry) liveClientPlugins(ctx context.Context) ([]liveClientPlugin, error) {
	items, err := registry.List(ctx)
	if err != nil {
		return nil, err
	}
	live := map[string]struct{}{}
	var found []liveClientPlugin
	for _, item := range items {
		if item.Manifest.Distribution != DistributionClientPlugin {
			continue
		}
		live[item.Digest] = struct{}{}
		if item.State != StateEnabled || clientOriginAllowed(item.Manifest, item.Origin) != nil {
			continue
		}
		bundle, err := registry.clientBundle(item)
		if err != nil {
			if !errors.Is(err, clientbundle.ErrInvalid) { // a failed parse was logged once when cached
				slog.Error("read client plugin bundle", "extension_id", item.Manifest.ID, "error", err)
			}
			continue
		}
		if manifest := bundle.Manifest(); clientbundle.SupportedAPIVersion(manifest.APIVersion) {
			found = append(found, liveClientPlugin{ClientPlugin{ID: item.Manifest.ID, Name: item.Manifest.Name,
				Version: item.Manifest.Version, Digest: item.Digest, Manifest: manifest}, bundle})
		}
	}
	registry.pruneClientBundles(live)
	sort.Slice(found, func(i, j int) bool { return found[i].ID < found[j].ID })
	slugs := map[string]string{}
	plugins := found[:0]
	for _, plugin := range found {
		if owner, taken := slugs[plugin.Manifest.Slug]; taken {
			slog.Error("client plugins share a slug; not listing the later one", "extension_id", plugin.ID,
				"slug", plugin.Manifest.Slug, "kept", owner)
			continue
		}
		slugs[plugin.Manifest.Slug] = plugin.ID
		plugins = append(plugins, plugin)
	}
	return plugins, nil
}

// ClientPlugins lists enabled client plugins whose bundle verifies and whose API version is supported.
func (registry *Registry) ClientPlugins(ctx context.Context) ([]ClientPlugin, error) {
	live, err := registry.liveClientPlugins(ctx)
	if err != nil {
		return nil, err
	}
	plugins := make([]ClientPlugin, 0, len(live))
	for _, plugin := range live {
		plugins = append(plugins, plugin.ClientPlugin)
	}
	return plugins, nil
}

// ClientPluginFile returns one file of an enabled client plugin by its hash.
func (registry *Registry) ClientPluginFile(ctx context.Context, id, sum string) ([]byte, clientbundle.File, error) {
	live, err := registry.liveClientPlugins(ctx)
	if err != nil {
		return nil, clientbundle.File{}, err
	}
	for _, plugin := range live {
		if plugin.ID == id {
			if body, file, ok := plugin.bundle.FileByHash(sum); ok {
				return body, file, nil
			}
		}
	}
	return nil, clientbundle.File{}, ErrNotFound
}
