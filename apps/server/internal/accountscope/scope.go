// Package accountscope decides a person's Account Scope: the libraries the
// caller can currently list. Every person-scoped answer Core forwards from the
// user-data plugin (viewing history, entity favorites, recommendation
// feedback, release follows, playlist entries) is filtered to it after the
// plugin answers, by bulk scene or entity lookup, so the plugin request never
// changes. An item that names a scene or entity in no listable library,
// including one that no longer exists, is out of scope. A History client may
// request a redacted placeholder for a deleted scene to keep the viewing event.
//
// Out-of-scope playlist entries are not dropped: each stays in place as an
// Unavailable Entry, so a playlist keeps its real length and order.
// Saved clips are answered under the scene each now reads as, so
// a clip follows its scene through a scene identity merge, and then filtered
// like history.
// Settings documents are not person-scoped catalog data and are never
// filtered. Changes naming out-of-scope items are refused (change.go), and
// account sync is scoped by its target (sync.go).
package accountscope

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Libraries lists the libraries the caller can currently list.
type Libraries interface {
	ListLibraries(context.Context) ([]storage.Library, error)
}

// Lookups answer, in bulk, the library each scene or catalog entity belongs
// to. Ids that name nothing are absent from the answer. CanonicalSceneIDs
// answers the scene each id now reads as: a merged-away scene's canonical
// scene, and every other id itself.
type Lookups interface {
	SceneLibraries(context.Context, []string) (map[string]string, error)
	CatalogEntityLibraries(context.Context, []string) (map[string]string, error)
	CanonicalSceneIDs(context.Context, []string) (map[string]string, error)
}

// Scope is one request's Account Scope. Resolve it once per request.
type Scope struct {
	lookups       Lookups
	libraries     []string
	browseLibrary string
	listable      map[string]bool
}

// Resolve lists the caller's libraries once. A failed listing fails the
// scope; it never widens it.
func Resolve(ctx context.Context, libraries Libraries, lookups Lookups) (Scope, error) {
	listed, err := libraries.ListLibraries(ctx)
	if err != nil {
		return Scope{}, fmt.Errorf("resolve account scope: %w", err)
	}
	scope := Scope{lookups: lookups, libraries: make([]string, 0, len(listed)), listable: make(map[string]bool, len(listed))}
	for _, library := range listed {
		if scope.browseLibrary == "" && strings.EqualFold(strings.TrimSpace(library.Name), "Main Library") {
			scope.browseLibrary = library.ID
		}
		scope.libraries = append(scope.libraries, library.ID)
		scope.listable[library.ID] = true
	}
	return scope, nil
}

// LibraryIDs are the listable libraries in listing order.
func (scope Scope) LibraryIDs() []string { return slices.Clone(scope.libraries) }

// BrowseLibrary matches the web library picker when no library was specified.
func (scope Scope) BrowseLibrary() string {
	if scope.browseLibrary == "" && len(scope.libraries) > 0 {
		return scope.libraries[0]
	}
	return scope.browseLibrary
}

// Contains reports whether the caller can list libraryID.
func (scope Scope) Contains(libraryID string) bool { return scope.listable[libraryID] }

// answerRules are the user-data operations whose answers carry person-scoped
// catalog references. Home Rails pages are scoped by the libraries they are
// requested for and by hydration, so they are not listed here.
var answerRules = map[string]func(Scope, context.Context, userdata.Result) (userdata.Result, error){
	userdata.OpListHistory:               Scope.history,
	userdata.OpListEntityFavorites:       Scope.entityFavorites,
	userdata.OpGetRecommendationFeedback: Scope.feedback,
	// A feedback change answers with the whole feedback list.
	userdata.OpPutRecommendationFeedback: Scope.feedback,
	userdata.OpGetPlaylist:               Scope.playlist,
	// A playlist write answers with the stored playlist.
	userdata.OpPutPlaylist:   Scope.playlist,
	userdata.OpListPlaylists: Scope.playlistSummaries,
	userdata.OpListClips:     Scope.clips,
	// A clip write answers with the stored clip.
	userdata.OpPutClip: Scope.clips,
}

// Filters reports whether Answer filters operation's answer, so a caller
// resolves the scope only when it is needed.
func Filters(operation string) bool {
	_, ok := answerRules[operation]
	return ok
}

// Answer filters one user-data answer to the scope. Answers of operations
// that carry no person-scoped catalog references are returned unchanged.
// Any lookup failure fails the answer rather than returning unfiltered items.
func (scope Scope) Answer(ctx context.Context, operation string, result userdata.Result) (userdata.Result, error) {
	rule, ok := answerRules[operation]
	if !ok {
		return result, nil
	}
	return rule(scope, ctx, result)
}

func (scope Scope) history(ctx context.Context, result userdata.Result) (userdata.Result, error) {
	return scope.historyAnswer(ctx, result, false)
}

// HistoryWithUnavailable also returns redacted placeholders for histories without a catalog scene.
func (scope Scope) HistoryWithUnavailable(ctx context.Context, result userdata.Result) (userdata.Result, error) {
	return scope.historyAnswer(ctx, result, true)
}

func (scope Scope) historyAnswer(ctx context.Context, result userdata.Result, includeUnavailable bool) (userdata.Result, error) {
	if len(result.History) == 0 {
		return result, nil
	}
	ids := make([]string, 0, len(result.History))
	for _, entry := range result.History {
		ids = append(ids, entry.SceneID)
	}
	current, err := scope.lookups.CanonicalSceneIDs(ctx, ids)
	if err != nil {
		return userdata.Result{}, err
	}
	for i, id := range ids {
		if owner := current[id]; owner != "" {
			ids[i] = owner
		}
	}
	owners, err := scope.libraryOf(ctx, ids, scope.lookups.SceneLibraries)
	if err != nil {
		return userdata.Result{}, err
	}
	history := make([]userdata.HistoryEntry, 0, len(result.History))
	for _, entry := range result.History {
		if id := current[entry.SceneID]; id != "" {
			entry.SceneID = id
		}
		if library, found := owners[entry.SceneID]; scope.Contains(library) {
			history = append(history, entry)
		} else if includeUnavailable && !found {
			history = append(history, userdata.HistoryEntry{
				SceneID: entry.SceneID, ViewedAt: entry.ViewedAt, PlayCount: entry.PlayCount,
				WatchedSeconds: entry.WatchedSeconds, Unavailable: true,
			})
		}
	}
	result.History = history
	return result, nil
}

// clips answers every clip under its canonical scene, then keeps those whose
// scene is in a listable library. A merged-away scene still belongs to its
// library, and its canonical scene is in the same one; a clip on a scene that
// no longer exists is out of scope. The plugin stores the id it was given, so
// a client that sends a clip back (a rename) re-keys it to the canonical
// scene.
func (scope Scope) clips(ctx context.Context, result userdata.Result) (userdata.Result, error) {
	if len(result.Clips) == 0 && result.Clip == nil {
		return result, nil
	}
	ids := make([]string, 0, len(result.Clips)+1)
	for _, clip := range result.Clips {
		ids = append(ids, clip.SceneID)
	}
	if result.Clip != nil {
		ids = append(ids, result.Clip.SceneID)
	}
	canonical, err := scope.lookups.CanonicalSceneIDs(ctx, ids)
	if err != nil {
		return userdata.Result{}, fmt.Errorf("account scope lookup: %w", err)
	}
	current := func(clip userdata.Clip) userdata.Clip {
		if id, ok := canonical[clip.SceneID]; ok {
			clip.SceneID = id
		}
		return clip
	}
	resolved := make([]userdata.Clip, 0, len(result.Clips))
	answered := make([]string, 0, len(result.Clips)+1)
	for _, clip := range result.Clips {
		clip = current(clip)
		resolved = append(resolved, clip)
		answered = append(answered, clip.SceneID)
	}
	var stored *userdata.Clip
	if result.Clip != nil {
		clip := current(*result.Clip)
		stored = &clip
		answered = append(answered, clip.SceneID)
	}
	inScope, err := scope.scenes(ctx, answered)
	if err != nil {
		return userdata.Result{}, err
	}
	if result.Clips != nil {
		result.Clips = keep(resolved, func(clip userdata.Clip) bool { return inScope(clip.SceneID) })
	}
	if stored != nil && !inScope(stored.SceneID) {
		stored = nil
	}
	result.Clip = stored
	return result, nil
}

// RecommendationSeeds checks all favorite kinds in one bulk lookup. Apply
// the per-kind cap only after filtering, preserving the provider's ordering.
func (scope Scope) RecommendationSeeds(ctx context.Context, groups [][]userdata.EntityFavorite) ([]string, error) {
	var ids []string
	for _, group := range groups {
		for _, favorite := range group {
			ids = append(ids, favorite.ID)
		}
	}
	inScope, err := scope.entities(ctx, ids)
	if err != nil {
		return nil, err
	}
	var seeds []string
	for _, group := range groups {
		count := 0
		for _, favorite := range group {
			if inScope(favorite.ID) {
				seeds = append(seeds, favorite.ID)
				count++
				if count == 8 {
					break
				}
			}
		}
	}
	return seeds, nil
}

func (scope Scope) entityFavorites(ctx context.Context, result userdata.Result) (userdata.Result, error) {
	if len(result.EntityFavorites) == 0 {
		return result, nil
	}
	ids := make([]string, 0, len(result.EntityFavorites))
	for _, favorite := range result.EntityFavorites {
		ids = append(ids, favorite.ID)
	}
	inScope, err := scope.entities(ctx, ids)
	if err != nil {
		return userdata.Result{}, err
	}
	result.EntityFavorites = keep(result.EntityFavorites, func(favorite userdata.EntityFavorite) bool { return inScope(favorite.ID) })
	return result, nil
}

// feedback keeps an item when its library is listable and the scene or entity
// it names really belongs to that library.
func (scope Scope) feedback(ctx context.Context, result userdata.Result) (userdata.Result, error) {
	if len(result.Feedback) == 0 {
		return result, nil
	}
	var sceneIDs, entityIDs []string
	for _, item := range result.Feedback {
		if item.Kind == "scene" {
			sceneIDs = append(sceneIDs, item.ID)
		} else {
			entityIDs = append(entityIDs, item.ID)
		}
	}
	scenes, err := scope.libraryOf(ctx, sceneIDs, scope.lookups.SceneLibraries)
	if err != nil {
		return userdata.Result{}, err
	}
	entities, err := scope.libraryOf(ctx, entityIDs, scope.lookups.CatalogEntityLibraries)
	if err != nil {
		return userdata.Result{}, err
	}
	result.Feedback = keep(result.Feedback, func(item userdata.Feedback) bool {
		owner := entities[item.ID]
		if item.Kind == "scene" {
			owner = scenes[item.ID]
		}
		return scope.Contains(item.LibraryID) && owner == item.LibraryID
	})
	return result, nil
}

// playlist answers each out-of-scope entry as an Unavailable Entry, in its
// place: its own id and added time, and nothing from the catalog.
func (scope Scope) playlist(ctx context.Context, result userdata.Result) (userdata.Result, error) {
	if result.Playlist == nil || len(result.Playlist.Items) == 0 {
		return result, nil
	}
	ids := make([]string, 0, len(result.Playlist.Items))
	for _, item := range result.Playlist.Items {
		ids = append(ids, item.SceneID)
	}
	current, err := scope.lookups.CanonicalSceneIDs(ctx, ids)
	if err != nil {
		return userdata.Result{}, err
	}
	for i, id := range ids {
		if owner := current[id]; owner != "" {
			ids[i] = owner
		}
	}
	inScope, err := scope.scenes(ctx, ids)
	if err != nil {
		return userdata.Result{}, err
	}
	playlist := *result.Playlist
	playlist.Items = make([]userdata.PlaylistItem, 0, len(result.Playlist.Items))
	for _, item := range result.Playlist.Items {
		if id := current[item.SceneID]; id != "" {
			item.SceneID = id
		}
		if !inScope(item.SceneID) {
			item = userdata.PlaylistItem{ID: item.ID, AddedAt: item.AddedAt, Unavailable: true}
		}
		playlist.Items = append(playlist.Items, item)
	}
	result.Playlist = &playlist
	return result, nil
}

// playlistSummaries keeps every summary's item count, so it is the playlist's
// real length with Unavailable Entries included, and clears a first scene
// outside the scope.
func (scope Scope) playlistSummaries(ctx context.Context, result userdata.Result) (userdata.Result, error) {
	var ids []string
	for _, summary := range result.Playlists {
		if summary.FirstSceneID != nil {
			ids = append(ids, *summary.FirstSceneID)
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	current, err := scope.lookups.CanonicalSceneIDs(ctx, ids)
	if err != nil {
		return userdata.Result{}, err
	}
	for i, id := range ids {
		if owner := current[id]; owner != "" {
			ids[i] = owner
		}
	}
	inScope, err := scope.scenes(ctx, ids)
	if err != nil {
		return userdata.Result{}, err
	}
	summaries := make([]userdata.PlaylistSummary, 0, len(result.Playlists))
	for _, summary := range result.Playlists {
		if summary.FirstSceneID != nil {
			if id := current[*summary.FirstSceneID]; id != "" {
				summary.FirstSceneID = &id
			}
		}
		if summary.FirstSceneID != nil && !inScope(*summary.FirstSceneID) {
			summary.FirstSceneID = nil
		}
		summaries = append(summaries, summary)
	}
	result.Playlists = summaries
	return result, nil
}

// ReleaseFollowing filters a release-following snapshot. A follow is in scope
// when its library is listable and its performer belongs to that library. An
// item keeps only its in-scope follow ids and is dropped when none remain; a
// matched scene outside the scope is cleared. Choices name external releases,
// not catalog items, and are kept.
func (scope Scope) ReleaseFollowing(ctx context.Context, snapshot releases.Snapshot) (releases.Snapshot, error) {
	performers := make([]string, 0, len(snapshot.Follows))
	for _, follow := range snapshot.Follows {
		performers = append(performers, follow.PerformerID)
	}
	owners, err := scope.libraryOf(ctx, performers, scope.lookups.CatalogEntityLibraries)
	if err != nil {
		return releases.Snapshot{}, err
	}
	kept := map[string]bool{}
	follows := keep(snapshot.Follows, func(follow releases.Follow) bool {
		inScope := scope.Contains(follow.LibraryID) && owners[follow.PerformerID] == follow.LibraryID
		kept[follow.ID] = kept[follow.ID] || inScope
		return inScope
	})
	items := make([]releases.Item, 0, len(snapshot.Items))
	var sceneIDs []string
	for _, item := range snapshot.Items {
		item.FollowIDs = keep(item.FollowIDs, func(id string) bool { return kept[id] })
		if len(item.FollowIDs) == 0 {
			continue
		}
		if item.SceneID != "" {
			sceneIDs = append(sceneIDs, item.SceneID)
		}
		items = append(items, item)
	}
	inScope, err := scope.scenes(ctx, sceneIDs)
	if err != nil {
		return releases.Snapshot{}, err
	}
	for index := range items {
		if items[index].SceneID != "" && !inScope(items[index].SceneID) {
			items[index].SceneID = ""
		}
	}
	snapshot.Follows, snapshot.Items = follows, items
	return snapshot, nil
}

func (scope Scope) scenes(ctx context.Context, ids []string) (func(string) bool, error) {
	owners, err := scope.libraryOf(ctx, ids, scope.lookups.SceneLibraries)
	return func(id string) bool { return scope.Contains(owners[id]) }, err
}

func (scope Scope) entities(ctx context.Context, ids []string) (func(string) bool, error) {
	owners, err := scope.libraryOf(ctx, ids, scope.lookups.CatalogEntityLibraries)
	return func(id string) bool { return scope.Contains(owners[id]) }, err
}

// libraryOf runs one bulk lookup, skipping it when there is nothing to look up.
func (scope Scope) libraryOf(ctx context.Context, ids []string,
	lookup func(context.Context, []string) (map[string]string, error)) (map[string]string, error) {
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	owners, err := lookup(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("account scope lookup: %w", err)
	}
	return owners, nil
}

// keep returns the items that pass, in order, in a new slice so the
// provider's answer is never mutated.
func keep[T any](items []T, pass func(T) bool) []T {
	kept := make([]T, 0, len(items))
	for _, item := range items {
		if pass(item) {
			kept = append(kept, item)
		}
	}
	return kept
}
