package metadata

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The run is a fixed pipeline of named steps: resolve the
// entity, build the request, eligibility, fetch, the Match Review gate,
// publish claims, then images and galleries. A provider-specific step runs
// when the provider's storage.MetadataProviderCapabilities says so, and is
// named after that capability. There is no step interface: each step has
// one implementation, and tests go through Service.Run.

// supersededProviderIDs is a repository that knows which of an entity's provider IDs the provider
// merged into another ID the entity holds (storage does, from the claims' redirect evidence).
type supersededProviderIDs interface {
	SupersededProviderIDs(ctx context.Context, entityID, namespace string) (map[string]bool, error)
}

// runTarget is the run's entity as the provider is asked about it.
type runTarget struct {
	contentType string
	entity      providerEntity
	libraryID   string
	// aliases are a catalog entity's aliases; a scene has none here.
	aliases    []storage.CatalogEntityAlias
	superseded map[string]bool
	// Older imports may have attached several live person IDs to one performer.
	tmdbPeople []string
}

// resolveRunEntity reads the catalog entity or, failing that, the scene the
// run is for, and the identities the provider already knows it by.
func (service *Service) resolveRunEntity(ctx context.Context, provider storage.MetadataProvider, entityID string) (runTarget, error) {
	entityGraph, entityErr := service.repository.GetCatalogEntityGraph(ctx, entityID)
	if entityErr == nil {
		entity := providerEntity{ID: entityGraph.Entity.ID, Kind: string(entityGraph.Entity.Kind), Name: entityGraph.Entity.Name}
		// An ID the provider said it merged into another the entity also holds is not asked for:
		// the refresh asks for the surviving ID.
		namespace := provider.IdentityNamespace(entity.Kind)
		superseded := map[string]bool{}
		if reader, ok := service.repository.(supersededProviderIDs); ok {
			if superseded, entityErr = reader.SupersededProviderIDs(ctx, entityGraph.Entity.ID, namespace); entityErr != nil {
				return runTarget{}, entityErr
			}
		}
		var people []string
		for _, alias := range entityGraph.Aliases {
			if alias.Namespace == namespace && alias.RetiredInto == "" && !superseded[alias.ExternalID] {
				if provider.IsTMDBPerson(entity.Kind) {
					people = append(people, alias.ExternalID)
				} else if entity.ProviderID == "" {
					entity.ProviderID = alias.ExternalID
				}
			}
			if !provider.IsTMDBPerson(entity.Kind) {
				entity.StashIDs = appendStashBoxSceneID(entity.StashIDs, alias.Namespace, alias.ExternalID)
			}
		}
		if len(people) == 1 {
			entity.ProviderID = people[0]
		}
		if entity.ProviderID == "" && entity.Kind == string(storage.CatalogEntityStudio) &&
			provider.ClaimAdapter() == storage.MetadataProviderAdapterStashBox {
			// A studio a Stash import linked on the provider's endpoint is
			// linked for the provider too, as a performer's
			// gallery pull already treats it.
			entity.ProviderID = endpointAliasID(provider, entityGraph.Aliases, "studio", superseded)
		}
		return runTarget{entity: entity, libraryID: entityGraph.Entity.LibraryID, aliases: entityGraph.Aliases, superseded: superseded, tmdbPeople: people}, nil
	}
	if !errors.Is(entityErr, storage.ErrCatalogEntityNotFound) {
		return runTarget{}, entityErr
	}
	scene, err := service.repository.GetCanonicalSceneGraph(ctx, entityID)
	if err != nil {
		return runTarget{}, err
	}
	return runTarget{entity: sceneRunEntity(scene, provider.Key), libraryID: scene.Scene.LibraryID, contentType: scene.Scene.ContentType}, nil
}

// A shared credit is not evidence that two IDs are interchangeable. Only
// a single available approval can select the person for a refresh.
func (service *Service) reviewedTMDBPerson(ctx context.Context, providerID, entityID string, ids []string) (string, error) {
	var preferred string
	for _, id := range ids {
		decision, err := service.repository.GetMetadataMatchDecision(ctx, providerID, entityID, id)
		if err != nil {
			return "", err
		}
		if decision == storage.MetadataMatchMatched {
			if preferred != "" {
				return "", nil
			}
			preferred = id
		}
	}
	return preferred, nil
}

// endpointAliasID is the stash-box id a Stash import recorded for an entity
// of kind on the provider's endpoint host, or "".
func endpointAliasID(provider storage.MetadataProvider, aliases []storage.CatalogEntityAlias, kind string, superseded map[string]bool) string {
	namespace := storage.StashBoxEndpointNamespace(provider.Endpoint, kind)
	if namespace == "" {
		return ""
	}
	for _, alias := range aliases {
		if alias.Namespace == namespace && alias.RetiredInto == "" && !superseded[alias.ExternalID] {
			return alias.ExternalID
		}
	}
	return ""
}

// sceneRunEntity is a scene as a provider keyed providerKey is asked about
// it: its title, the identity the provider already knows it by, its
// stash-box identities and its longest rendition's duration.
func sceneRunEntity(scene storage.CanonicalSceneGraph, providerKey string) providerEntity {
	entity := providerEntity{ID: scene.Scene.ID, Kind: "scene", Name: scene.Scene.Title}
	for _, alias := range scene.Aliases {
		if providerKey != "" && alias.Namespace == providerKey && entity.ProviderID == "" {
			entity.ProviderID = alias.ExternalID
		}
		entity.StashIDs = appendStashBoxSceneID(entity.StashIDs, alias.Namespace, alias.ExternalID)
	}
	for _, edition := range scene.Editions {
		for _, presentation := range edition.Presentations {
			for _, rendition := range presentation.Renditions {
				if rendition.Rendition.DurationMS > entity.DurationMS {
					entity.DurationMS = rendition.Rendition.DurationMS
				}
			}
		}
	}
	return entity
}

// sceneOnlyAdmits is the eligibility step for capability SceneOnly: such a
// provider fetches only for scenes.
func sceneOnlyAdmits(capabilities storage.MetadataProviderCapabilities, entity providerEntity) bool {
	return !capabilities.SceneOnly || entity.Kind == "scene"
}

// galleryImportPull is the request step of an explicit gallery pull, which
// only a provider with capability GalleryImport takes. A performer the
// provider key names no alias for is identified by its stash-box performer
// alias on the provider's endpoint host. The one-off pull does not change
// the saved automatic policy.
func (service *Service) galleryImportPull(ctx context.Context, provider storage.MetadataProvider,
	capabilities storage.MetadataProviderCapabilities, target runTarget, entity *providerEntity) (context.Context, storage.MetadataProvider, error) {
	if !capabilities.GalleryImport {
		return ctx, provider, storage.ErrMetadataProviderInvalid
	}
	if entity.ProviderID == "" {
		entity.ProviderID = endpointAliasID(provider, target.aliases, "performer", target.superseded)
	}
	if entity.Kind != "performer" || entity.ProviderID == "" || !service.imageImportsEnabled ||
		!slices.Contains(provider.AllowedFields, "performer_image_set") {
		return ctx, provider, storage.ErrMetadataProviderInvalid
	}
	provider.AutoGalleryPull = true
	return context.WithValue(ctx, manualGalleryPullContextKey{}, &manualGalleryPullState{visited: map[string]bool{}}), provider, nil
}

// sceneHintReads is what the scene match hint step reads: the scene's
// source-relative paths and its linked studios.
type sceneHintReads interface {
	ListSceneMetadataMatchPaths(context.Context, string, int) ([]string, error)
	ListSceneCatalogEntities(context.Context, string, storage.CatalogEntityKind) ([]storage.CatalogEntity, error)
}

// sceneMatchPathLimit bounds the source-relative paths a scene's hints read.
const sceneMatchPathLimit = 16

// addSceneMatchHints is the request step for capability SceneMatchHints: an
// unidentified scene is searched with filename and folder hints, linked
// studios first, and is looked up by a path's single StashDB ID. A search
// query replaces the title hints and path ID, not the studio hints. Match
// evidence runs this same step, so it shows what a run sends.
func addSceneMatchHints(ctx context.Context, reads sceneHintReads, entity *providerEntity, searching, film bool) error {
	paths, err := reads.ListSceneMetadataMatchPaths(ctx, entity.ID, sceneMatchPathLimit)
	if err != nil {
		return err
	}
	titleHints, studioHints := sceneMatchHints(paths, entity.DurationMS)
	if !searching {
		entity.TitleHints = titleHints
		if ids := DeriveScenePathStashDBIDs(paths); len(ids) == 1 {
			entity.ProviderID = ids[0]
		}
	}
	studios, err := reads.ListSceneCatalogEntities(ctx, entity.ID, storage.CatalogEntityStudio)
	if err != nil {
		return err
	}
	for _, studio := range studios {
		if len(entity.StudioHints) == 16 {
			break
		}
		if name := strings.TrimSpace(studio.Name); name != "" && !slices.Contains(entity.StudioHints, name) {
			entity.StudioHints = append(entity.StudioHints, name)
		}
	}
	// Film folders generally identify the movie, not its production company.
	if !film && len(entity.StudioHints) == 0 {
		entity.StudioHints = studioHints
	}
	return nil
}

// fetchTimeout bounds the provider lookup. A plugin gets its own bound
// because it may page and follow references inside one invocation.
func fetchTimeout(provider storage.MetadataProvider) time.Duration {
	if provider.Adapter == storage.MetadataProviderAdapterPlugin {
		return pluginRunTimeout
	}
	return provider.Timeout
}

// buildRequest builds what the provider is sent: drafts, fingerprint groups
// and the marker cursor, as the provider's policy and adapter allow. Every
// returned error has already been recorded as a failed run.
func (service *Service) buildRequest(ctx, runContext context.Context, provider storage.MetadataProvider, entity providerEntity,
	entityID, actor string) (providerRequest, error) {
	requestBody := providerRequest{Entity: entity, AllowedFields: append([]string(nil), provider.AllowedFields...)}
	if provider.IncludeDrafts {
		value := true
		requestBody.Drafts = &value
	}
	if provider.IncludeFingerprints {
		value := true
		requestBody.Fingerprints = &value
		if entity.Kind == "scene" {
			stored, err := service.repository.ListSceneMediaFingerprints(runContext, entity.ID, 64)
			if err != nil {
				return providerRequest{}, service.failRun(ctx, provider, entityID, actor, "fingerprints_unavailable", err)
			}
			groups := groupProviderFingerprints(stored)
			if len(groups) > 0 {
				// A built-in adapter request carries one bounded page; a
				// plugin pages fingerprints itself, so it receives every
				// group up to the contract's bound.
				requestBody.MediaFingerprints = groups[:min(len(groups), providerFingerprintPageSize)]
				requestBody.Entity.Fingerprints = requestBody.MediaFingerprints
				if provider.Adapter == storage.MetadataProviderAdapterPlugin {
					requestBody.Entity.Fingerprints = groups[:min(len(groups), maximumPluginFingerprintGroups)]
				}
			}
		}
	}
	if provider.Adapter == storage.MetadataProviderAdapterMarkerFeed ||
		provider.Adapter == storage.MetadataProviderAdapterPlugin {
		cursor, err := service.repository.GetMetadataProviderSyncCursor(runContext, provider.ID, entityID, "markers")
		if err != nil {
			return providerRequest{}, service.failRun(ctx, provider, entityID, actor, "cursor_unavailable", err)
		}
		requestBody.Cursor, requestBody.Entity.Cursor = cursor, cursor
	}
	return requestBody, nil
}

// checkInvocable is the eligibility step before a plugin is invoked: the
// plugin runtime must be present, and a provider with capability
// GeneralContentOnly needs the general content profile and accepted terms.
// The plugin is told neither, so Core enforces the rule the retired built-in
// TMDB adapter enforced. A built-in adapter rejects an unsupported
// definition itself. Every returned error has already been recorded as a
// failed run.
func (service *Service) checkInvocable(ctx context.Context, provider storage.MetadataProvider,
	capabilities storage.MetadataProviderCapabilities, entityID, actor string) error {
	if provider.Adapter != storage.MetadataProviderAdapterPlugin {
		return nil
	}
	if service.plugins == nil {
		return service.failRun(ctx, provider, entityID, actor, "plugin_unavailable", ErrPluginUnavailable)
	}
	if capabilities.GeneralContentOnly &&
		(provider.ContentProfile != storage.MetadataContentProfileGeneral || provider.TermsAcceptedAt == nil) {
		return service.failRun(ctx, provider, entityID, actor, "unsupported_definition", ErrContentIneligible)
	}
	return nil
}

// fetch performs the provider lookup through the provider's plugin or
// built-in adapter. Every returned error has already been recorded as a
// failed run.
func (service *Service) fetch(ctx, runContext context.Context, provider storage.MetadataProvider,
	entityID, actor string, requestBody providerRequest, secret string) ([]storage.ProviderMetadataClaim, int, error) {
	if provider.Adapter == storage.MetadataProviderAdapterPlugin {
		return service.fetchFromPlugin(ctx, runContext, provider, entityID, actor, requestBody, secret)
	}
	return service.fetchWithAdapter(ctx, runContext, provider, entityID, actor, requestBody, secret)
}

// websiteGalleryPass is what an explicit pull's website gallery walk did.
type websiteGalleryPass struct {
	walk         refWalk
	walkFailed   bool
	importFailed bool
	imported     int
	requests     int
}

// continueWebsiteGalleries is the explicit pull's part of the website
// gallery walk (capability WebsiteGalleries). A profile can list more sets
// than one bounded plugin pass can fetch, so each pass is imported before
// the next missing sets are looked up.
func (service *Service) continueWebsiteGalleries(ctx context.Context, provider storage.MetadataProvider, requestBody providerRequest,
	refClaims []storage.ProviderMetadataClaim, entityID, actor, secret string, walk refWalk) websiteGalleryPass {
	pass := websiteGalleryPass{walk: walk, walkFailed: walk.failed}
	for round := 0; round < 25 && pass.walk.remaining && pass.walk.retryAt.IsZero() && ctx.Err() == nil; round++ {
		var extra []storage.ProviderMetadataClaim
		extra, pass.walk = service.followImageSetRefs(ctx, provider, requestBody, refClaims, secret)
		pass.walkFailed = pass.walkFailed || pass.walk.failed
		pass.requests += pass.walk.requests
		if len(extra) == 0 {
			break
		}
		count, err := service.importEntityGallery(ctx, provider, requestBody.Entity.Kind, entityID, extra, actor)
		pass.imported += count
		if err != nil {
			pass.importFailed = true
			break
		}
	}
	return pass
}
