package metadata

import (
	"context"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// LibraryRefreshStore reads a library's live providers and queues the
// backfills of a library refresh. Storage stays the only writer of refresh
// enrollment and checks each requested provider again when it queues.
type LibraryRefreshStore interface {
	ListLiveMetadataProviders(context.Context, string) ([]storage.MetadataProvider, error)
	QueueLibraryMetadataRefresh(context.Context, storage.LibraryMetadataRefresh) (storage.MetadataRefreshQueueResult, error)
}

// LibraryRefreshRequest asks for a refresh of every entity in a library,
// either all metadata or only performer galleries.
type LibraryRefreshRequest struct {
	LibraryID, Actor string
	Scope            storage.MetadataRefreshScope
}

// LibraryRefreshResult names the refreshed scope and counts the providers
// it covered.
type LibraryRefreshResult struct {
	Scope         storage.MetadataRefreshScope
	ProviderCount int
}

// LibraryRefreshes owns library refreshes: which providers a refresh of
// each scope covers.
type LibraryRefreshes struct {
	store LibraryRefreshStore
}

// NewLibraryRefreshes builds library refreshes over store.
func NewLibraryRefreshes(store LibraryRefreshStore) *LibraryRefreshes {
	return &LibraryRefreshes{store: store}
}

// Queue chooses the providers a refresh of the request's scope covers and
// asks storage to queue their backfills. An invalid request is refused with
// storage.ErrMetadataProviderInvalid before anything is read.
func (refreshes *LibraryRefreshes) Queue(ctx context.Context, request LibraryRefreshRequest) (LibraryRefreshResult, error) {
	request.Actor = strings.TrimSpace(request.Actor)
	if request.LibraryID == "" || request.Actor == "" || !storage.ValidMetadataRefreshScope(request.Scope) {
		return LibraryRefreshResult{}, storage.ErrMetadataProviderInvalid
	}
	providers, err := refreshes.store.ListLiveMetadataProviders(ctx, request.LibraryID)
	if err != nil {
		return LibraryRefreshResult{}, err
	}
	queued, err := refreshes.store.QueueLibraryMetadataRefresh(ctx, storage.LibraryMetadataRefresh{
		LibraryID: request.LibraryID, Actor: request.Actor, Scope: request.Scope,
		ProviderIDs: libraryRefreshProviderIDs(request.Scope, providers),
	})
	if err != nil {
		return LibraryRefreshResult{}, err
	}
	return LibraryRefreshResult{Scope: queued.Scope, ProviderCount: queued.ProviderCount}, nil
}

// libraryRefreshProviderIDs keeps the enabled, outbound providers a refresh
// of scope covers, by their declared capabilities (storage.LibraryRefreshCovers):
// a metadata refresh covers providers that refresh performers and studios or
// discover scenes (stash-box, performer_gallery feeds, TMDB), and a
// performer gallery refresh covers providers that pull galleries and have a
// gallery backfill (stash-box, performer_gallery feeds, website plugins).
//
// Selection reads capabilities, not keys, so a provider is covered whatever
// its key.
func libraryRefreshProviderIDs(scope storage.MetadataRefreshScope, providers []storage.MetadataProvider) []string {
	ids := make([]string, 0, len(providers))
	for _, provider := range providers {
		if !provider.Enabled || !provider.OutboundEnabled ||
			(scope == storage.MetadataRefreshPerformerGalleries && !provider.AutoGalleryPull) {
			continue
		}
		if storage.LibraryRefreshCovers(scope, provider.Capabilities()) {
			ids = append(ids, provider.ID)
		}
	}
	return ids
}
