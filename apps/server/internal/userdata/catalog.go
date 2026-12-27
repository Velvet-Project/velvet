package userdata

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

// Provider is the enabled user-data installation as the catalog sees it.
type Provider struct {
	// ID is the installation's extension ID, recorded in audit events.
	ID string
	// Resources are the manifest's resourceContracts: the contracts it
	// declares per resource. A resource missing from the map is undeclared;
	// what that means is the resource's own default.
	Resources map[string][]string
	// Tasks are the tasks the manifest declares.
	Tasks []string
	// Timeout is the provider's own invocation limit.
	Timeout time.Duration
}

// Call is one encoded operation for the transport. Kind and Name are the
// provider surface it targets (a resource or a task); Payload is the exact
// JSON the plugin receives; Subject is the caller's identity string, which
// the host pseudonymizes before it crosses the boundary.
type Call struct {
	Operation string // Host scheduling hint, separate from the encoded plugin contract.
	RequestID string
	Kind      string
	Name      string
	Subject   string
	Role      string
	Method    string
	Payload   json.RawMessage
}

// Reply is the plugin's answer to a Call.
type Reply struct {
	OK      bool
	Error   string
	Payload json.RawMessage
}

// Host is the narrow port to the extension host. It owns installation state,
// the storage grant, pseudonymous identity, credentials, back-pressure, and
// the WASI runner; it moves bytes and never interprets them.
type Host interface {
	// Activated reports whether the user-data plugin is enabled, including
	// browser-only activation without the storage grant.
	Activated(context.Context) bool
	// Provider returns the enabled provider that holds the storage grant, or
	// an error wrapping ErrUnavailable.
	Provider(context.Context) (Provider, error)
	// Invoke delivers one call to the provider surface it names.
	Invoke(context.Context, Provider, Call) (Reply, error)
	// Persist makes everything the provider has acknowledged durable. Core
	// may discard its own copy of imported rows once it returns nil.
	Persist(context.Context, Provider) error
}

// contracts lists the home-rails contracts oldest first; each is a superset
// of the one before.
var contracts = []string{ContractV1, ContractV2, ContractV3, ContractV4, ContractV5, ContractV6, ContractV7, ContractV8, ContractV9,
	ContractV10, ContractV11, ContractV12, ContractV13}

// resource is one provider resource the catalog forwards to. Gating is per
// resource: undeclared is the contract a provider that omits the resource
// from resourceContracts is taken to serve, or "" when the resource must be
// declared to be used at all.
type resource struct {
	name       string
	undeclared string
}

var (
	// homeRails predates resourceContracts: undeclared means home-rails.v1.
	homeRails = resource{name: Resource, undeclared: ContractV1}
	// releaseFollowing has no default; it must be declared.
	releaseFollowing = resource{name: ReleaseResource}
)

// declares reports whether the provider serves contract on resource.
func (provider Provider) declares(resource resource, contract string) bool {
	declared, ok := provider.Resources[resource.name]
	if !ok {
		return resource.undeclared != "" && contract == resource.undeclared
	}
	return containsString(declared, contract)
}

// Indexes into contracts.
const (
	sinceV1 = iota
	sinceV2
	sinceV3
	sinceV4
	sinceV5
	sinceV6
	sinceV7
	sinceV8
	sinceV9
	sinceV10
	sinceV11
	sinceV12
	sinceV13
)

// operation is everything the catalog knows about one operation: the method
// it is sent with, the oldest contract that carries it, its request bounds,
// and its answer decoder (nil for an operation that answers only the
// contract). Every operation shares the catalog's timeout and audit.
type operation struct {
	method   string
	since    int
	validate func(Request) bool
	decode   func(Request, json.RawMessage, envelope, *Result) error
}

var operations = map[string]operation{
	OpPutResume:      {http.MethodPut, sinceV1, validRailWrite, nil},
	OpDeleteResume:   {http.MethodDelete, sinceV1, validRailTarget, nil},
	OpPutFavorite:    {http.MethodPut, sinceV1, validRailWrite, nil},
	OpDeleteFavorite: {http.MethodDelete, sinceV1, validRailTarget, nil},
	OpListContinue:   {http.MethodGet, sinceV1, validRailPage, decodeContinue},
	OpListFavorites:  {http.MethodGet, sinceV1, validRailPage, decodeFavorites},
	OpImport:         {http.MethodPut, sinceV1, validImport, nil},

	OpGetResume: {http.MethodGet, sinceV2, validRailTarget, decodeResume},

	OpListEntityFavorites:  {http.MethodGet, sinceV3, validEntityFavoriteKind, decodeCollectionsAnswer},
	OpPutEntityFavorite:    {http.MethodPut, sinceV3, validEntityFavoritePut, decodeCollectionsAnswer},
	OpDeleteEntityFavorite: {http.MethodDelete, sinceV3, validEntityFavoriteDelete, decodeCollectionsAnswer},
	OpClearEntityFavorites: {http.MethodDelete, sinceV3, validEntityFavoriteKind, decodeCollectionsAnswer},
	OpGetSetting:           {http.MethodGet, sinceV3, validSettingDocument, decodeCollectionsAnswer},
	OpPutSetting:           {http.MethodPut, sinceV3, validSettingPut, decodeCollectionsAnswer},
	OpDeleteSetting:        {http.MethodDelete, sinceV3, validSettingDocument, decodeCollectionsAnswer},
	OpListPlaylists:        {http.MethodGet, sinceV3, always, decodeCollectionsAnswer},
	OpGetPlaylist:          {http.MethodGet, sinceV3, validPlaylistID, decodeCollectionsAnswer},
	OpPutPlaylist:          {http.MethodPut, sinceV3, validPlaylistPut, decodeCollectionsAnswer},
	OpDeletePlaylist:       {http.MethodDelete, sinceV3, validPlaylistID, decodeCollectionsAnswer},
	OpListHistory:          {http.MethodGet, sinceV3, always, decodeCollectionsAnswer},
	OpPutHistory:           {http.MethodPut, sinceV3, validHistoryPut, decodeCollectionsAnswer},
	OpClearHistory:         {http.MethodDelete, sinceV3, always, decodeCollectionsAnswer},
	OpEraseAll:             {http.MethodDelete, sinceV3, always, decodeCollectionsAnswer},

	OpSyncGet:   {http.MethodGet, sinceV4, validSyncGet, decodeSyncAnswer},
	OpSyncApply: {http.MethodPut, sinceV4, validSyncApply, decodeSyncAnswer},

	OpGetRecommendationFeedback: {http.MethodGet, sinceV5, always, decodeFeedbackAnswer},
	OpPutRecommendationFeedback: {http.MethodPut, sinceV5, validFeedbackPut, decodeFeedbackAnswer},

	OpClearCategories:     {http.MethodDelete, sinceV6, always, nil},
	OpGetClearGenerations: {http.MethodGet, sinceV6, always, nil},

	OpListSavedSearches: {http.MethodGet, sinceV7, always, decodeCollectionsAnswer},
	OpPutSavedSearch:    {http.MethodPut, sinceV7, validSavedSearchPut, decodeCollectionsAnswer},
	OpDeleteSavedSearch: {http.MethodDelete, sinceV7, validSavedSearchID, decodeCollectionsAnswer},

	OpListClips:  {http.MethodGet, sinceV8, always, decodeCollectionsAnswer},
	OpPutClip:    {http.MethodPut, sinceV8, validClipPut, decodeCollectionsAnswer},
	OpDeleteClip: {http.MethodDelete, sinceV8, validClipID, decodeCollectionsAnswer},

	OpGetTimedActionChoices:   {http.MethodGet, sinceV9, validTimedActionScene, decodeCollectionsAnswer},
	OpPutTimedActionChoice:    {http.MethodPut, sinceV9, validTimedActionChoicePut, decodeCollectionsAnswer},
	OpDeleteTimedActionChoice: {http.MethodDelete, sinceV9, validTimedActionChoiceTarget, decodeCollectionsAnswer},

	OpGetRating:    {http.MethodGet, sinceV10, validRailTarget, decodeRating},
	OpPutRating:    {http.MethodPut, sinceV10, validRatingPut, decodeRating},
	OpDeleteRating: {http.MethodDelete, sinceV10, validRailTarget, nil},
	OpListRatings:  {http.MethodGet, sinceV10, validRailPage, decodeRatings},

	OpHideContinue: {http.MethodDelete, sinceV11, validRailTarget, nil},

	OpListWatched:   {http.MethodGet, sinceV13, always, decodeWatched},
	OpRemoveHistory: {http.MethodDelete, sinceV13, validHistoryRemoval, nil},
}

// Valid reports whether request is a known operation within its bounds,
// exactly as Invoke checks it, so a caller can tell malformed input apart from
// input that names something missing.
func Valid(request Request) bool {
	spec, known := operations[request.Operation]
	return known && spec.validate(request) && validClearFields(request)
}

// ReadsOnly reports whether an operation leaves the account's data as it is.
func ReadsOnly(operation string) bool { return operations[operation].method == http.MethodGet }

// minimumContract is the index of the oldest contract Core sends request
// under. Every user operation needs home-rails.v6: the clear-generation
// guarantee holds only when the plugin checks every write, and its answers
// carry the generations every user-data answer reports, reads included. Saved
// searches, and a clear that names their category, need home-rails.v7,
// clips, and a clear that names theirs, home-rails.v8, ratings home-rails.v10,
// and a saved search of the search page home-rails.v12. Only
// Core's own handoff import keeps the oldest contract that carries it; it runs
// while HTTP is gated, so no clear can come before it.
func minimumContract(spec operation, request Request) int {
	if request.Operation == OpImport {
		return spec.since
	}
	if request.Operation == OpPutSavedSearch && request.SavedSearch != nil &&
		request.SavedSearch.Page == SavedSearchPageSearch {
		return sinceV12
	}
	if request.Operation == OpClearCategories && containsString(request.Categories, CategoryRatings) {
		return sinceV10
	}
	if request.Operation == OpClearCategories && containsString(request.Categories, CategoryClips) {
		return sinceV8
	}
	if request.Operation == OpClearCategories && containsString(request.Categories, CategorySavedSearches) {
		return sinceV7
	}
	return max(spec.since, sinceV6)
}

// contractFor is the contract Core sends a request under for this provider.
// Core's handoff import (oldest) goes out under the oldest declared contract
// that carries it, so it keeps the shape it has always had. Every other
// operation goes out under the newest declared contract, so all of an
// account's answers carry the same generation map. It reports false
// when no declared contract carries the request.
func (provider Provider) contractFor(minimum int, oldest bool) (string, bool) {
	chosen := ""
	for _, contract := range contracts[minimum:] {
		if provider.declares(homeRails, contract) {
			if oldest {
				return contract, true
			}
			chosen = contract
		}
	}
	return chosen, chosen != ""
}

func (provider Provider) serves(operationName string, request Request) bool {
	_, served := provider.contractFor(minimumContract(operations[operationName], request), false)
	return served
}

// Capabilities are the user-data features a client may offer. Enabled
// includes browser-only activation; it grants no server persistence authority.
type Capabilities struct {
	Enabled                bool
	Available              bool
	Sync                   bool
	MeasuredHistory        bool
	RecommendationFeedback bool
	SavedSearches          bool
	SearchSavedSearches    bool
	Clips                  bool
	TimedActionChoices     bool
	Ratings                bool
	ContinueHide           bool
	Watched                bool
}

// Catalog forwards user-data operations to the provider through its Host.
type Catalog struct {
	host Host

	mu      sync.RWMutex
	timeout time.Duration
	audit   extensionbroker.AuditRecorder
	// capped remembers the provider, resource and limit combinations whose
	// manifest limit has already been reported as shortening the budget.
	capped sync.Map
}

func New(host Host) *Catalog { return &Catalog{host: host} }

// SetTimeout overrides DefaultTimeout (tests and operators).
func (catalog *Catalog) SetTimeout(timeout time.Duration) {
	catalog.mu.Lock()
	catalog.timeout = timeout
	catalog.mu.Unlock()
}

// SetAuditRecorder sets where invocation outcomes are recorded. Without one,
// invocations are not audited.
func (catalog *Catalog) SetAuditRecorder(audit extensionbroker.AuditRecorder) {
	catalog.mu.Lock()
	catalog.audit = audit
	catalog.mu.Unlock()
}

// Available reports whether a provider that holds the storage grant is
// enabled; the error wraps ErrUnavailable.
func (catalog *Catalog) Available(ctx context.Context) error {
	_, err := catalog.host.Provider(ctx)
	return err
}

// Capabilities derives the feature flags from the operations the provider's
// declared contracts carry.
func (catalog *Catalog) Capabilities(ctx context.Context) Capabilities {
	capabilities := Capabilities{Enabled: catalog.host.Activated(ctx)}
	provider, err := catalog.host.Provider(ctx)
	if err != nil {
		return capabilities
	}
	measured := 0.0
	capabilities.Available = true
	capabilities.Sync = provider.serves(OpSyncGet, Request{})
	capabilities.MeasuredHistory = provider.serves(OpPutHistory, Request{History: &HistoryInput{ActiveWatchSeconds: &measured}})
	capabilities.RecommendationFeedback = provider.serves(OpGetRecommendationFeedback, Request{})
	capabilities.SavedSearches = provider.serves(OpListSavedSearches, Request{})
	capabilities.SearchSavedSearches = provider.serves(OpPutSavedSearch,
		Request{Operation: OpPutSavedSearch, SavedSearch: &SavedSearchInput{Page: SavedSearchPageSearch}})
	capabilities.Clips = provider.serves(OpListClips, Request{})
	capabilities.TimedActionChoices = provider.serves(OpGetTimedActionChoices, Request{})
	capabilities.Ratings = provider.serves(OpGetRating, Request{})
	capabilities.ContinueHide = provider.serves(OpHideContinue, Request{})
	capabilities.Watched = provider.serves(OpListWatched, Request{})
	return capabilities
}

// Invoke forwards one operation for subject (an extension actor subject) to
// the active provider. The call is bounded in time and size and audited by
// outcome; every failure is reported as ErrUnavailable, and an operation the
// provider's declared contracts do not cover as ErrUpgradeRequired without
// invoking it.
func (catalog *Catalog) Invoke(ctx context.Context, subject, role string, request Request) (Result, error) {
	spec, known := operations[request.Operation]
	if !known || subject == "" || !spec.validate(request) || !validClearFields(request) {
		return Result{}, ErrInvalid
	}
	provider, err := catalog.host.Provider(ctx)
	if err != nil {
		return Result{}, err
	}
	contract, served := provider.contractFor(minimumContract(spec, request), request.Operation == OpImport)
	if !served {
		return Result{}, ErrUpgradeRequired
	}
	if slices.Index(contracts, contract) < sinceV13 {
		request.SceneSeconds = 0 // Older providers get what they always got.
	}
	ctx, cancel := context.WithTimeout(ctx, catalog.timeoutFor(provider, homeRails))
	defer cancel()
	requestID := NewRequestID()
	if role != "admin" {
		role = "user"
	}
	reply, err := catalog.send(ctx, provider, Call{Operation: request.Operation, RequestID: requestID, Kind: "resource", Name: Resource,
		Subject: subject, Role: role, Method: spec.method}, contract, request)
	catalog.record(ctx, provider.ID, auditHomeRails, request.Operation, requestID, classify(ctx, reply, err))
	if err != nil {
		return Result{}, ErrUnavailable
	}
	if !reply.OK {
		detail := reply.Error
		if detail == "" {
			detail = "request rejected"
		}
		return Result{}, fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrRejected, detail)
	}
	result, err := decodeResult(spec, request, contract, reply.Payload)
	var cleared *ErrCleared
	if errors.As(err, &cleared) {
		return Result{}, cleared
	}
	var limit *ErrLimitReached
	if errors.As(err, &limit) {
		return Result{}, limit
	}
	if err != nil {
		return Result{}, ErrUnavailable
	}
	if request.Operation == OpImport {
		if err := catalog.host.Persist(ctx, provider); err != nil {
			return Result{}, ErrUnavailable
		}
	}
	return result, nil
}

// timeoutFor bounds one call to resource on provider, including waiting for
// the provider's concurrency slot. Every user-data resource, Home Rails and
// release following alike, has the catalog's interactive budget:
// DefaultTimeout unless SetTimeout overrides it. (Only the outbound
// performer-release source fetch, which is not a user-data operation, keeps
// 30 seconds, behind releases.Backend.)
//
// The provider's manifest timeoutSeconds is the plugin's own declared ceiling
// for one run; the runner enforces it whatever Core asks, and Core never
// extends a limit the administrator approved. So when the manifest limit is
// below the budget the call gets the manifest limit, and the catalog warns
// once per provider, resource and limit so the shortened budget is never
// silent. The first-party plugin declares 10 seconds, above the budget.
func (catalog *Catalog) timeoutFor(provider Provider, resource resource) time.Duration {
	catalog.mu.RLock()
	budget := catalog.timeout
	catalog.mu.RUnlock()
	if budget <= 0 {
		budget = DefaultTimeout
	}
	if provider.Timeout >= budget {
		return budget
	}
	key := provider.ID + "\x00" + resource.name + "\x00" + provider.Timeout.String()
	if _, reported := catalog.capped.LoadOrStore(key, struct{}{}); !reported {
		slog.Warn("user-data provider manifest timeout shortens the call budget", "extension", provider.ID,
			"resource", resource.name, "budget", budget, "limit", provider.Timeout)
	}
	return provider.Timeout
}

// send encodes request under contract and delivers it.
func (catalog *Catalog) send(ctx context.Context, provider Provider, call Call, contract string, request Request) (Reply, error) {
	payload, err := json.Marshal(struct {
		Contract string `json:"contract"`
		Request
	}{Contract: contract, Request: request})
	if err != nil {
		return Reply{}, err
	}
	call.Payload = payload
	return catalog.host.Invoke(ctx, provider, call)
}

// classify is the audited outcome of one transport call.
func classify(ctx context.Context, reply Reply, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (err != nil && ctx.Err() != nil):
		return "deadline_exceeded"
	case err != nil:
		return "failed"
	case !reply.OK:
		return "rejected"
	}
	return "completed"
}

// Audit surfaces, recorded as extension.capability.<surface>.<operation>.
// They keep the names used before release following joined the catalog so
// old and new audit rows line up.
const (
	auditHomeRails        = "user-data"
	auditReleaseFollowing = ReleaseResource
	auditReleaseSchedule  = ReleaseScheduleTask
)

// record is the catalog's single audit point: one bounded, redacted broker
// event per invocation, carrying the extension, surface, operation, outcome,
// and request ID only; never the subject, pseudonym, or library, scene,
// entity, follow, lease, or source identifiers. Home Rails records only
// invocations that reached a provider; release following also records
// failures that happen before the transport is reached.
func (catalog *Catalog) record(ctx context.Context, extensionID, surface, method, requestID, outcome string) {
	catalog.mu.RLock()
	audit := catalog.audit
	catalog.mu.RUnlock()
	if audit == nil {
		return
	}
	if err := audit.RecordExtensionBrokerAudit(context.WithoutCancel(ctx), extensionbroker.AuditEvent{
		ContractVersion: extensionbroker.ContractVersion, ExtensionID: extensionID, RequestID: requestID,
		Method: method, Host: surface, Outcome: outcome, OccurredAt: time.Now().UTC(),
	}); err != nil {
		slog.Warn("user-data audit failed", "request_id", requestID, "outcome", outcome, "error", err)
	}
}

// NewRequestID returns a fresh user-data invocation request ID.
func NewRequestID() string {
	var random [12]byte
	_, _ = rand.Read(random[:])
	return "user-data-" + hex.EncodeToString(random[:])
}
