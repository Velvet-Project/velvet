package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// The protocol brokers (Jellyfin plan, "Brokers"). Every call runs as the
// protocol request's principal and goes through the Core route that serves
// the same read or write for any client, so central authorization, the
// user's effective client policy, Account Scope and the user-data plugin
// apply exactly as they do there; a plugin cannot broaden any of them. User
// data stays in the user-data plugin: these calls only forward to the routes
// that already forward to it. A call answers Core's status and JSON body (or
// text, for an HLS master), and the validators the plugin needs.

// protocolBrokerPrincipal is what the protocol host attaches for brokers.
type protocolBrokerPrincipal struct {
	principal   Principal
	extensionID string
	remoteAddr  string
}

// protocolBrokerAnswer is every protocol broker call's answer.
type protocolBrokerAnswer struct {
	Status       int             `json:"status"`
	Body         json.RawMessage `json:"body,omitempty"`
	BodyText     *string         `json:"bodyText,omitempty"`
	ETag         string          `json:"etag,omitempty"`
	LastModified string          `json:"lastModified,omitempty"`
	CacheControl string          `json:"cacheControl,omitempty"`
	ContentType  string          `json:"contentType,omitempty"`
	// ClearGenerations is the account's user-data clear generations, as
	// the Velvet-Clear-Generations header reports them; every user-data
	// write names its category's generation (clearGeneration).
	ClearGenerations string `json:"clearGenerations,omitempty"`
	// SessionToken is a playback plan's Core-signed session token, which
	// the HLS fast paths and serve-resource accept.
	SessionToken string `json:"sessionToken,omitempty"`
	// Kind and ID answer catalog:query resolve.
	Kind      string `json:"kind,omitempty"`
	ID        string `json:"id,omitempty"`
	LibraryID string `json:"libraryId,omitempty"`
}

var (
	protocolQueryKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,39}$`)
	protocolKindPattern     = regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)
)

// protocolQuery is a bounded query: at most 24 keys of up to 8 values.
type protocolQuery map[string][]string

func (query protocolQuery) values() (url.Values, bool) {
	if len(query) > 24 {
		return nil, false
	}
	values := url.Values{}
	for key, items := range query {
		if !protocolQueryKeyPattern.MatchString(key) || len(items) > 8 {
			return nil, false
		}
		for _, item := range items {
			if len(item) > 512 {
				return nil, false
			}
		}
		values[key] = append([]string(nil), items...)
	}
	return values, true
}

func protocolCaller(ctx context.Context) (protocolBrokerPrincipal, bool) {
	value, ok := extensions.BrokerPrincipal(ctx)
	if !ok {
		return protocolBrokerPrincipal{}, false
	}
	caller, ok := value.(protocolBrokerPrincipal)
	return caller, ok && caller.principal.Kind == PrincipalUserDevice && caller.principal.CredentialID != ""
}

// protocolForward runs one Core route as the caller and answers its result. No call may leave out watched
// scenes: a list with and without them shows what a person watched, which is user data, to a plugin
// that may only read the catalog.
func (handler *Handler) protocolForward(ctx context.Context, call extensions.BrokerCall, method, path string,
	query url.Values, body json.RawMessage) (protocolBrokerAnswer, error) {
	caller, ok := protocolCaller(ctx)
	if !ok || caller.extensionID != call.ExtensionID || query.Has("watched") {
		return protocolBrokerAnswer{}, extensions.ErrBrokerDenied
	}
	var payload any
	if len(body) > 0 {
		payload = body
	}
	result, err := handler.internalJSON(ctx, caller.remoteAddr, caller.principal, method, path, query, payload)
	if err != nil {
		return protocolBrokerAnswer{}, extensions.ErrBrokerTooLarge
	}
	answer := protocolBrokerAnswer{Status: result.Status, ETag: result.Header.Get("ETag"),
		LastModified: result.Header.Get("Last-Modified"), CacheControl: result.Header.Get("Cache-Control"),
		ContentType: result.Header.Get("Content-Type"), ClearGenerations: result.Header.Get("Velvet-Clear-Generations")}
	if len(result.Body) > 0 {
		if json.Valid(result.Body) {
			answer.Body = append(json.RawMessage(nil), result.Body...)
		} else {
			text := string(result.Body)
			answer.BodyText = &text
		}
	}
	return answer, nil
}

func pathID(value string) (string, bool) {
	return canonicalVelvetID(value)
}

func pathSegment(value string) bool {
	return value != "" && len(value) <= 160 && !strings.ContainsAny(value, "/?#%\\") && value != "." && value != ".."
}

type protocolIDInput struct {
	ID string `json:"id"`
}

type protocolLibraryQueryInput struct {
	LibraryID string        `json:"libraryId"`
	Query     protocolQuery `json:"query,omitempty"`
}

type protocolQueryInput struct {
	Query protocolQuery `json:"query,omitempty"`
}

type protocolEntityInput struct {
	LibraryID string `json:"libraryId,omitempty"`
	ID        string `json:"id"`
}

type protocolSceneKindInput struct {
	SceneID string        `json:"sceneId"`
	Kind    string        `json:"kind,omitempty"`
	Query   protocolQuery `json:"query,omitempty"`
}

type protocolResumeInput struct {
	LibraryID       string `json:"libraryId"`
	SceneID         string `json:"sceneId"`
	PositionMS      *int64 `json:"positionMs,omitempty"`
	DurationMS      *int64 `json:"durationMs,omitempty"`
	ClearGeneration *int64 `json:"clearGeneration,omitempty"`
}

type protocolHistoryInput struct {
	SceneID         string          `json:"sceneId"`
	Body            json.RawMessage `json:"body"`
	ClearGeneration *int64          `json:"clearGeneration,omitempty"`
}

type protocolFavoriteInput struct {
	Kind            string        `json:"kind"`
	EntityID        string        `json:"entityId,omitempty"`
	Query           protocolQuery `json:"query,omitempty"`
	ClearGeneration *int64        `json:"clearGeneration,omitempty"`
}

// generationQuery is a write's clearGeneration parameter; a missing one
// leaves Core to refuse the write (428), as for any client.
func generationQuery(generation *int64) url.Values {
	if generation == nil {
		return nil
	}
	return url.Values{clearGenerationParameter: {strconv.FormatInt(*generation, 10)}}
}

type protocolPlanInput struct {
	SceneID string          `json:"sceneId"`
	Request json.RawMessage `json:"request"`
}

type protocolSessionInput struct {
	Session string          `json:"session"`
	Body    json.RawMessage `json:"body,omitempty"`
}

// CatalogQueryOperations are catalog:query's calls.
func (handler *Handler) CatalogQueryOperations() []extensions.BrokerOperation {
	denied := protocolBrokerAnswer{}
	return []extensions.BrokerOperation{
		extensions.Operation("resolve", func(ctx context.Context, call extensions.BrokerCall, input protocolIDInput) (any, error) {
			return handler.protocolResolve(ctx, call, input.ID)
		}),
		extensions.Operation("libraries", func(ctx context.Context, call extensions.BrokerCall, input protocolQueryInput) (any, error) {
			query, ok := input.Query.values()
			if !ok {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/libraries", query, nil)
		}),
		extensions.Operation("scenes", func(ctx context.Context, call extensions.BrokerCall, input protocolLibraryQueryInput) (any, error) {
			library, valid := pathID(input.LibraryID)
			query, ok := input.Query.values()
			if !valid || !ok {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/libraries/"+library+"/scenes", query, nil)
		}),
		extensions.Operation("scene", func(ctx context.Context, call extensions.BrokerCall, input protocolIDInput) (any, error) {
			scene, valid := pathID(input.ID)
			if !valid {
				return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/scenes/"+scene, nil, nil)
		}),
		extensions.Operation("alias", func(ctx context.Context, call extensions.BrokerCall, input protocolQueryInput) (any, error) {
			query, ok := input.Query.values()
			if !ok {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/scenes/resolve", query, nil)
		}),
		extensions.Operation("entities", func(ctx context.Context, call extensions.BrokerCall, input protocolLibraryQueryInput) (any, error) {
			library, valid := pathID(input.LibraryID)
			query, ok := input.Query.values()
			if !valid || !ok {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/libraries/"+library+"/entity-directory/summary", query, nil)
		}),
		extensions.Operation("entity", func(ctx context.Context, call extensions.BrokerCall, input protocolEntityInput) (any, error) {
			entity, valid := pathID(input.ID)
			if !valid {
				return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
			}
			if input.LibraryID == "" {
				return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/entities/"+entity, nil, nil)
			}
			library, valid := pathID(input.LibraryID)
			if !valid {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/libraries/"+library+"/entities/"+entity, nil, nil)
		}),
		extensions.Operation("relationships", func(ctx context.Context, call extensions.BrokerCall, input protocolSceneKindInput) (any, error) {
			scene, valid := pathID(input.SceneID)
			if !valid || !protocolKindPattern.MatchString(input.Kind) {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/scenes/"+scene+"/relationships/"+input.Kind, nil, nil)
		}),
		extensions.Operation("markers", func(ctx context.Context, call extensions.BrokerCall, input protocolSceneKindInput) (any, error) {
			scene, valid := pathID(input.SceneID)
			query, ok := input.Query.values()
			if !valid || !ok || input.Kind != "" {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/scenes/"+scene+"/markers", query, nil)
		}),
	}
}

// protocolResolve answers the kind of a Velvet ID the caller can see:
// scene, library, performer/studio/tag (an entity's kind) or playlist; an
// empty kind when it is none of them.
func (handler *Handler) protocolResolve(ctx context.Context, call extensions.BrokerCall, value string) (protocolBrokerAnswer, error) {
	id, valid := pathID(value)
	if !valid {
		return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
	}
	scene, err := handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/scenes/"+id, nil, nil)
	if err != nil {
		return scene, err
	}
	if scene.Status == http.StatusOK {
		var parsed struct {
			Library struct {
				ID string `json:"id"`
			} `json:"library"`
		}
		_ = json.Unmarshal(scene.Body, &parsed)
		return protocolBrokerAnswer{Status: http.StatusOK, Kind: "scene", ID: id, LibraryID: parsed.Library.ID}, nil
	}
	entity, err := handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/entities/"+id, nil, nil)
	if err != nil {
		return entity, err
	}
	if entity.Status == http.StatusOK {
		var parsed struct {
			Kind      string `json:"kind"`
			LibraryID string `json:"libraryId"`
		}
		_ = json.Unmarshal(entity.Body, &parsed)
		return protocolBrokerAnswer{Status: http.StatusOK, Kind: parsed.Kind, ID: id, LibraryID: parsed.LibraryID}, nil
	}
	libraries, err := handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/libraries", nil, nil)
	if err != nil {
		return libraries, err
	}
	var listed struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if libraries.Status == http.StatusOK && json.Unmarshal(libraries.Body, &listed) == nil {
		for _, library := range listed.Items {
			if library.ID == id {
				return protocolBrokerAnswer{Status: http.StatusOK, Kind: "library", ID: id, LibraryID: id}, nil
			}
		}
	}
	playlist, err := handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/playlists/"+id, nil, nil)
	if err != nil {
		return playlist, err
	}
	if playlist.Status == http.StatusOK {
		return protocolBrokerAnswer{Status: http.StatusOK, Kind: "playlist", ID: id}, nil
	}
	return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
}

// UserDataAccessOperations are user-data:access's calls.
func (handler *Handler) UserDataAccessOperations() []extensions.BrokerOperation {
	denied := protocolBrokerAnswer{}
	resumePath := func(input protocolResumeInput) (string, bool) {
		library, validLibrary := pathID(input.LibraryID)
		scene, validScene := pathID(input.SceneID)
		return "/api/v1/libraries/" + library + "/scenes/" + scene + "/resume", validLibrary && validScene
	}
	queryOperation := func(name, path string) extensions.BrokerOperation {
		return extensions.Operation(name, func(ctx context.Context, call extensions.BrokerCall, input protocolQueryInput) (any, error) {
			query, ok := input.Query.values()
			if !ok {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, path, query, nil)
		})
	}
	return []extensions.BrokerOperation{
		queryOperation("continue", "/api/v1/continue"),
		queryOperation("history", "/api/v1/history"),
		queryOperation("favorites", "/api/v1/favorites"),
		queryOperation("playlists", "/api/v1/playlists"),
		extensions.Operation("resume-get", func(ctx context.Context, call extensions.BrokerCall, input protocolResumeInput) (any, error) {
			path, ok := resumePath(input)
			if !ok || input.PositionMS != nil || input.DurationMS != nil {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, path, nil, nil)
		}),
		extensions.Operation("resume-set", func(ctx context.Context, call extensions.BrokerCall, input protocolResumeInput) (any, error) {
			path, ok := resumePath(input)
			if !ok || input.PositionMS == nil || input.DurationMS == nil {
				return denied, extensions.ErrBrokerDenied
			}
			body, _ := json.Marshal(map[string]int64{"positionMs": *input.PositionMS, "durationMs": *input.DurationMS})
			return handler.protocolForward(ctx, call, http.MethodPut, path, generationQuery(input.ClearGeneration), body)
		}),
		extensions.Operation("resume-clear", func(ctx context.Context, call extensions.BrokerCall, input protocolResumeInput) (any, error) {
			path, ok := resumePath(input)
			if !ok || input.PositionMS != nil || input.DurationMS != nil {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodDelete, path, generationQuery(input.ClearGeneration), nil)
		}),
		extensions.Operation("played-set", func(ctx context.Context, call extensions.BrokerCall, input protocolHistoryInput) (any, error) {
			scene, valid := pathID(input.SceneID)
			if !valid || len(input.Body) == 0 {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodPut, "/api/v1/history/"+scene, generationQuery(input.ClearGeneration), input.Body)
		}),
		extensions.Operation("favorites-kind", func(ctx context.Context, call extensions.BrokerCall, input protocolFavoriteInput) (any, error) {
			query, ok := input.Query.values()
			if !ok || !protocolKindPattern.MatchString(input.Kind) || input.EntityID != "" {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/favorites/"+input.Kind, query, nil)
		}),
		extensions.Operation("favorite-set", func(ctx context.Context, call extensions.BrokerCall, input protocolFavoriteInput) (any, error) {
			entity, valid := pathID(input.EntityID)
			if !valid || !protocolKindPattern.MatchString(input.Kind) || len(input.Query) > 0 {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodPut, "/api/v1/favorites/"+input.Kind+"/"+entity,
				generationQuery(input.ClearGeneration), nil)
		}),
		extensions.Operation("favorite-clear", func(ctx context.Context, call extensions.BrokerCall, input protocolFavoriteInput) (any, error) {
			entity, valid := pathID(input.EntityID)
			if !valid || !protocolKindPattern.MatchString(input.Kind) || len(input.Query) > 0 {
				return denied, extensions.ErrBrokerDenied
			}
			return handler.protocolForward(ctx, call, http.MethodDelete, "/api/v1/favorites/"+input.Kind+"/"+entity,
				generationQuery(input.ClearGeneration), nil)
		}),
		extensions.Operation("playlist", func(ctx context.Context, call extensions.BrokerCall, input protocolIDInput) (any, error) {
			playlist, valid := pathID(input.ID)
			if !valid {
				return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/playlists/"+playlist, nil, nil)
		}),
	}
}

// PlaybackPlanOperations are playback:plan's calls.
func (handler *Handler) PlaybackPlanOperations() []extensions.BrokerOperation {
	denied := protocolBrokerAnswer{}
	session := func(ctx context.Context, call extensions.BrokerCall, token string) (string, bool) {
		caller, ok := protocolCaller(ctx)
		if !ok {
			return "", false
		}
		return handler.openProtocolSessionToken(token, call.ExtensionID, caller.principal.CredentialID)
	}
	return []extensions.BrokerOperation{
		extensions.Operation("plan", func(ctx context.Context, call extensions.BrokerCall, input protocolPlanInput) (any, error) {
			scene, valid := pathID(input.SceneID)
			if !valid || len(input.Request) == 0 {
				return denied, extensions.ErrBrokerDenied
			}
			answer, err := handler.protocolForward(ctx, call, http.MethodPost, "/api/v1/scenes/"+scene+"/playback-plans", nil, input.Request)
			if err != nil || answer.Status >= 300 {
				return answer, err
			}
			var plan struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(answer.Body, &plan) == nil && plan.SessionID != "" {
				if canonical, ok := canonicalVelvetID(plan.SessionID); ok && canonical == plan.SessionID {
					caller, _ := protocolCaller(ctx)
					answer.SessionToken = handler.protocolSessionToken(call.ExtensionID, caller.principal.CredentialID, plan.SessionID)
				}
			}
			return answer, nil
		}),
		extensions.Operation("master", func(ctx context.Context, call extensions.BrokerCall, input protocolSessionInput) (any, error) {
			id, ok := session(ctx, call, input.Session)
			if !ok || len(input.Body) > 0 {
				return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/playback-sessions/"+id+"/master.m3u8", nil, nil)
		}),
		extensions.Operation("session", func(ctx context.Context, call extensions.BrokerCall, input protocolSessionInput) (any, error) {
			id, ok := session(ctx, call, input.Session)
			if !ok || len(input.Body) > 0 {
				return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
			}
			return handler.protocolForward(ctx, call, http.MethodGet, "/api/v1/playback-sessions/"+id, nil, nil)
		}),
		extensions.Operation("activity", func(ctx context.Context, call extensions.BrokerCall, input protocolSessionInput) (any, error) {
			id, ok := session(ctx, call, input.Session)
			if !ok || len(input.Body) == 0 {
				return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
			}
			return handler.protocolForward(ctx, call, http.MethodPost, "/api/v1/playback-sessions/"+id+"/activity", nil, input.Body)
		}),
		extensions.Operation("stop", func(ctx context.Context, call extensions.BrokerCall, input protocolSessionInput) (any, error) {
			id, ok := session(ctx, call, input.Session)
			if !ok || len(input.Body) > 0 {
				return protocolBrokerAnswer{Status: http.StatusNotFound}, nil
			}
			return handler.protocolForward(ctx, call, http.MethodDelete, "/api/v1/playback-sessions/"+id, nil, nil)
		}),
	}
}

// ProtocolBrokerOperations lists each protocol broker with its calls.
func (handler *Handler) ProtocolBrokerOperations() map[extensions.BrokerCapability][]extensions.BrokerOperation {
	return map[extensions.BrokerCapability][]extensions.BrokerOperation{
		extensions.BrokerCatalogQuery:   handler.CatalogQueryOperations(),
		extensions.BrokerUserDataAccess: handler.UserDataAccessOperations(),
		extensions.BrokerPlaybackPlan:   handler.PlaybackPlanOperations(),
	}
}
