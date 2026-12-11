package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/problemreports"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Problem reports: a person sends one report, on purpose, to
// their own server; only administrators read it. Nothing here forwards a
// report anywhere.

// ProblemReportStore persists problem reports and reads the job queue for
// their snapshot.
type ProblemReportStore interface {
	ProblemReportSettings(context.Context) (storage.ProblemReportSettings, error)
	SetProblemReportSettings(context.Context, storage.ProblemReportSettings) error
	CreateProblemReport(context.Context, storage.CreateProblemReportParams) (storage.ProblemReport, error)
	AppendProblemReportPart(context.Context, string, string, string, int64, []byte, int, time.Time) (int64, error)
	ClaimProblemReport(context.Context, string, string, time.Time, time.Duration) (storage.ProblemReportClaim, error)
	ReleaseProblemReportClaim(context.Context, string, string, string) error
	ProblemReportSecret(context.Context, bool) ([]byte, error)
	OwnedPlaybackSessions(context.Context, string, []string) (map[string]storage.PlaybackSession, error)
	CompleteProblemReport(context.Context, storage.CompleteProblemReportParams) (storage.ProblemReport, error)
	FailProblemReport(context.Context, string, string, string, string, time.Time) error
	EnforceProblemReportQuotas(context.Context, string, storage.ProblemReportSettings, int64) (int64, error)
	ListOwnProblemReports(context.Context, string) ([]storage.ProblemReport, error)
	DeleteOwnProblemReport(context.Context, string, string) error
	ListProblemReports(context.Context, *storage.ProblemReportCursor, int) ([]storage.ProblemReport, error)
	GetProblemReport(context.Context, string) (storage.ProblemReport, error)
	ProblemReportPartContent(context.Context, string, string) (storage.StoredProblemReportPart, error)
	DeleteProblemReport(context.Context, string) error
	DeleteAllProblemReports(context.Context) (int64, error)
	ProblemReportUsage(context.Context) (storage.ProblemReportUsage, error)
	SnapshotJobQueue(context.Context, time.Time) (storage.JobQueueSnapshot, error)
}

var _ ProblemReportStore = (*storage.Database)(nil)

const (
	// Submit rate per account: 5 an hour and 20 a day.
	problemReportHourlyBurst = 5
	problemReportDailyBurst  = 20
	maxProblemReportAccounts = 10_000
	// A report must be finished within this window of being created.
	problemReportReceiveWindow = 30 * time.Minute
	problemReportInFlightAll   = 3
	// The unfinished uploads of the whole server hold at most this much.
	problemReportStagingBytes = 16 << 20
	// The server's errors for this account in the last 15 minutes go into
	// the snapshot.
	problemReportErrorWindow = 15 * time.Minute
	maxSnapshotSessions      = 10
)

type problemReportState struct {
	store  ProblemReportStore
	errors *problemreports.ErrorRing
	hourly *principalRateLimiter
	daily  *principalRateLimiter
	// now is the clock; tests replace it.
	now func() time.Time
}

func newProblemReportState(store ProblemReportStore, errors *problemreports.ErrorRing) problemReportState {
	return problemReportState{store: store, errors: errors,
		hourly: newPrincipalRateLimiter(problemReportHourlyBurst, time.Hour, maxProblemReportAccounts),
		daily:  newPrincipalRateLimiter(problemReportDailyBurst, 24*time.Hour, maxProblemReportAccounts),
		now:    time.Now}
}

// The installation's problem report key gives two keyed pseudonyms: the
// stored owner of a report (an HMAC of the sender's principal digest, so a
// report row joins no other table) and the account label administrators see
// (an HMAC of that owner, so the label cannot be computed from any digest Core
// stores elsewhere). It is read from the database on every use, never kept
// here: a key an administrator restores is used at once, and one that goes
// missing beside existing reports stops them (503) rather than being replaced.

func keyedPseudonym(key []byte, purpose, value string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(purpose + "\x00" + value))
	return hex.EncodeToString(mac.Sum(nil))
}

// problemReportSender is who sent a report: their principal, the keyed owner
// their reports are stored under, and their principal digest (for the
// in-memory error ring and their own playback sessions only).
type problemReportSender struct {
	principal Principal
	owner     string
	digest    string
	// key is the installation key owner was made from (nil when there is
	// none yet).
	key []byte
}

var problemReportIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// problemReportSenderAllowed reports whether principal may send and keep reports:
// a person's own session (OIDC user or admin), or the app's device token on
// a server without OIDC. A media player credential (Jellyfin, DeoVR) and
// the service tokens may not.
func (handler *Handler) problemReportSenderAllowed(principal Principal) bool {
	if strings.TrimSpace(principal.Subject) == "" {
		return false
	}
	switch principal.Kind {
	case PrincipalOIDCUser, PrincipalLocalAdmin:
		return containsValue(principal.Roles, string(RoleUser)) || containsValue(principal.Roles, string(RoleAdmin))
	case PrincipalDeviceToken:
		return handler.administrator == nil && !handler.authentication.OIDCConfigured && principal.Subject != ProtocolServiceSubject &&
			principal.Subject != "automation-service"
	default:
		return false
	}
}

// errNoProblemReportKey: the installation has made no key yet, so no report
// can exist (reads answer as for an empty list).
var errNoProblemReportKey = errors.New("no problem report key yet")

// problemReportKey reads the installation's key; only a write (create) makes
// one, and only while no report exists.
func (handler *Handler) problemReportKey(ctx context.Context, create bool) ([]byte, error) {
	key, err := handler.problemReports.store.ProblemReportSecret(ctx, create)
	if errors.Is(err, storage.ErrProblemReportKeyNotMade) {
		return nil, errNoProblemReportKey
	}
	return key, err
}

// requireProblemReportSender authorizes a sender. Every answer names the
// account it was made for (Velvet-Account), so a client never applies an
// answer made for another account. A send (create true) makes the key if
// the installation has none; any other route answers as if there were no
// report (key false and errNoProblemReportKey is not an error to the caller).
func (handler *Handler) requireProblemReportSender(response http.ResponseWriter, request *http.Request,
	create bool) (problemReportSender, bool) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return problemReportSender{}, false
	}
	setAccountHeader(response, principal)
	if !handler.problemReportSenderAllowed(principal) {
		writeAPIError(response, request, http.StatusForbidden, "problem_reports_forbidden",
			"This sign-in cannot send problem reports.")
		return problemReportSender{}, false
	}
	if handler.problemReports.store == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "problem_reports_unavailable",
			"Problem reports are unavailable on this server.")
		return problemReportSender{}, false
	}
	digest := PrincipalIdentityDigest(principal)
	key, err := handler.problemReportKey(request.Context(), create)
	switch {
	case errors.Is(err, errNoProblemReportKey):
		// No key, so no report: the sender owns nothing yet.
		return problemReportSender{principal: principal, digest: digest}, true
	case err != nil:
		slog.Error("load problem report key", "error", err)
		writeAPIError(response, request, http.StatusServiceUnavailable, "problem_reports_unavailable",
			"Problem reports are unavailable on this server.")
		return problemReportSender{}, false
	}
	return problemReportSender{principal: principal, owner: keyedPseudonym(key, "owner", digest), digest: digest,
		key: key}, true
}

// requireProblemReportAccount refuses a send made for another account than
// the authenticated one (expectedAccount, the pin the client captured when
// the draft was made), before anything is read or written: a session shared
// between tabs can switch account before every tab notices, and a draft
// belongs to the account that wrote it. Every send names its account.
func requireProblemReportAccount(response http.ResponseWriter, request *http.Request, principal Principal,
	given *string) bool {
	if given == nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
			"expectedAccount must name the account the report was written for.")
		return false
	}
	return requireExpectedAccount(response, request, principal, given)
}

// problemReportServerHosts are the user's own server's names, which a report
// never carries: the host the request reached, the one the gateway says the
// person used (Velvet-Public-Host), the external playback origin and the
// identity provider. Each is held to DNS limits before anything is compiled,
// and the matchers are compiled once for the whole report. A forged name can
// do no more than redact a word in the sender's own report.
func (handler *Handler) problemReportServerHosts(request *http.Request) *problemreports.ServerNames {
	hosts := []string{request.Host, request.Header.Get("Velvet-Public-Host")}
	handler.externalPlayback.mu.Lock()
	origin := handler.externalPlayback.origin
	handler.externalPlayback.mu.Unlock()
	for _, configured := range []string{origin, handler.authentication.OIDCIssuer} {
		if parsed, err := url.Parse(configured); err == nil && parsed.Host != "" {
			hosts = append(hosts, parsed.Host)
		}
	}
	return problemreports.NewServerNames(hosts)
}

// requireProblemReportStore is the administrators' entry: the answer names
// the account it was made for (Velvet-Account), and the store must exist.
func (handler *Handler) requireProblemReportStore(response http.ResponseWriter, request *http.Request) bool {
	if principal, ok := request.Context().Value(principalContextKey{}).(Principal); ok {
		setAccountHeader(response, principal)
	}
	if handler.problemReports.store != nil {
		return true
	}
	writeAPIError(response, request, http.StatusServiceUnavailable, "problem_reports_unavailable",
		"Problem reports are unavailable on this server.")
	return false
}

// problemReportLabelKey is the key administrators' account labels come from
// (nil when the installation has none yet, so there is no report to label).
func (handler *Handler) problemReportLabelKey(response http.ResponseWriter, request *http.Request) ([]byte, bool) {
	key, err := handler.problemReportKey(request.Context(), false)
	if errors.Is(err, errNoProblemReportKey) {
		return nil, true
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "problem_reports_unavailable",
			"Problem reports are unavailable on this server.")
		return nil, false
	}
	return key, true
}

type problemReportLimitsResponse struct {
	MaxDescriptionChars      int `json:"maxDescriptionChars"`
	MaxManifestBytes         int `json:"maxManifestBytes"`
	MaxTextBytes             int `json:"maxTextBytes"`
	MaxScreenshotBytes       int `json:"maxScreenshotBytes"`
	MaxScreenshotUploadBytes int `json:"maxScreenshotUploadBytes"`
	MaxReportBytes           int `json:"maxReportBytes"`
	ChunkBytes               int `json:"chunkBytes"`
	MaxLogEntries            int `json:"maxLogEntries"`
	MaxErrorEntries          int `json:"maxErrorEntries"`
	MaxScreenshotLongEdge    int `json:"maxScreenshotLongEdge"`
}

var problemReportLimits = problemReportLimitsResponse{
	MaxDescriptionChars: problemreports.MaxDescriptionRunes, MaxManifestBytes: problemreports.MaxManifestBytes,
	MaxTextBytes: problemreports.MaxTextBytes, MaxScreenshotBytes: problemreports.MaxScreenshotBytes,
	MaxScreenshotUploadBytes: problemreports.MaxScreenshotUploadBytes, MaxReportBytes: problemreports.MaxReportBytes,
	ChunkBytes: problemreports.ChunkBytes, MaxLogEntries: problemreports.MaxLogEntries,
	MaxErrorEntries: problemreports.MaxErrorEntries, MaxScreenshotLongEdge: problemreports.MaxScreenshotLongEdge,
}

// getProblemReportStatus tells a client whether it may offer "Report a
// problem" and with which limits.
func (handler *Handler) getProblemReportStatus(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return
	}
	setAccountHeader(response, principal)
	body := struct {
		Enabled       bool                        `json:"enabled"`
		Reason        string                      `json:"reason,omitempty"`
		RetentionDays int                         `json:"retentionDays"`
		Parts         []string                    `json:"parts"`
		Limits        problemReportLimitsResponse `json:"limits"`
	}{Parts: problemreports.Parts, Limits: problemReportLimits,
		RetentionDays: storage.DefaultProblemReportSettings().RetentionDays}
	switch {
	case handler.problemReports.store == nil:
		body.Reason = "unavailable"
	case !handler.problemReportSenderAllowed(principal):
		body.Reason = "not_permitted"
	default:
		settings, err := handler.problemReports.store.ProblemReportSettings(request.Context())
		if err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error",
				"Problem report status could not be read.")
			return
		}
		body.RetentionDays = settings.RetentionDays
		body.Enabled = settings.Enabled
		if !settings.Enabled {
			body.Reason = "turned_off"
		}
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, body)
}

type createProblemReportRequest struct {
	Description     string           `json:"description"`
	Platform        string           `json:"platform"`
	AppVersion      string           `json:"appVersion"`
	Parts           map[string]int64 `json:"parts"`
	ExpectedAccount json.RawMessage  `json:"expectedAccount"`
}

type problemReportPartResponse struct {
	Name             string `json:"name"`
	DeclaredBytes    int64  `json:"declaredBytes,omitempty"`
	ReceivedBytes    int64  `json:"receivedBytes,omitempty"`
	Bytes            int64  `json:"bytes,omitempty"`
	ContentType      string `json:"contentType,omitempty"`
	ServerRedactions int    `json:"serverRedactions,omitempty"`
}

// decodeStrictJSON decodes exactly one JSON document with no unknown fields.
func decodeStrictJSON(body io.Reader, value any) error {
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("trailing data")
	}
	return nil
}

func (handler *Handler) createProblemReport(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return
	}
	setAccountHeader(response, principal)
	var body createProblemReportRequest
	if err := decodeStrictJSON(http.MaxBytesReader(response, request.Body, problemreports.MaxManifestBytes), &body); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The problem report manifest is invalid.")
		return
	}
	// The draft's account first: a send for another account writes nothing,
	// not even the installation's key.
	expected, valid := bodyExpectedAccount(body.ExpectedAccount)
	if !valid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The expected account is not valid.")
		return
	}
	if !requireProblemReportAccount(response, request, principal, expected) {
		return
	}
	sender, ok := handler.requireProblemReportSender(response, request, true)
	if !ok {
		return
	}
	owner := sender.owner
	ctx := request.Context()
	settings, err := handler.problemReports.store.ProblemReportSettings(ctx)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Problem report settings could not be read.")
		return
	}
	if !settings.Enabled {
		writeAPIError(response, request, http.StatusForbidden, "problem_reports_disabled",
			"This server does not accept problem reports.")
		return
	}
	if _, known := journeyPlatforms[body.Platform]; !known || (body.AppVersion != "" && !validJourneyBuild(body.AppVersion)) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "platform or appVersion is invalid.")
		return
	}
	if message := validateProblemReportParts(body.Parts, strings.TrimSpace(body.Description) != ""); message != "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", message)
		return
	}
	names := handler.problemReportServerHosts(request)
	description, descriptionRedactions, err := problemreports.SanitizeDescription(body.Description, names)
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The description is longer than 2,000 characters.")
		return
	}
	key := PrincipalAdmissionKey(principal)
	now := handler.problemReports.now()
	if allowed, retryAfter := handler.problemReports.hourly.allow(key, now); !allowed {
		writeProblemReportRateLimited(response, request, retryAfter)
		return
	}
	if allowed, retryAfter := handler.problemReports.daily.allow(key, now); !allowed {
		handler.problemReports.hourly.refund(key)
		writeProblemReportRateLimited(response, request, retryAfter)
		return
	}
	var report storage.ProblemReport
	reportKey := sender.key
	for attempt := 0; attempt < 5; attempt++ {
		code, codeErr := problemreports.NewReferenceCode()
		if codeErr != nil {
			err = codeErr
			break
		}
		report, err = handler.problemReports.store.CreateProblemReport(ctx, storage.CreateProblemReportParams{
			ReferenceCode: code, OwnerDigest: owner, Key: reportKey, Description: description, Platform: body.Platform,
			AppVersion:            problemreports.SanitizeAppVersion(body.AppVersion, names),
			DescriptionRedactions: descriptionRedactions,
			Parts:                 body.Parts,
			TextParts:             problemReportTextParts, Now: now, ReceiveWindow: problemReportReceiveWindow,
			Limits: storage.ProblemReportLimits{MaxPartBytes: problemreports.MaxScreenshotUploadBytes,
				MaxTextBytes: problemreports.MaxTextBytes, MaxReportBytes: problemreports.MaxReportBytes,
				MaxInFlightAll: problemReportInFlightAll, MaxStagingBytes: problemReportStagingBytes}})
		if errors.Is(err, storage.ErrProblemReportKeyChanged) && attempt == 0 {
			// A restore adopted another key between reading it and storing:
			// the owner is made again from the installation's key now.
			fresh, keyErr := handler.problemReportKey(ctx, true)
			if keyErr != nil {
				err = keyErr
				break
			}
			reportKey, owner = fresh, keyedPseudonym(fresh, "owner", sender.digest)
			continue
		}
		if !storage.IsProblemReportCodeTaken(err) {
			break
		}
	}
	if err != nil {
		// A report that never started does not spend the account's budget.
		handler.problemReports.hourly.refund(key)
		handler.problemReports.daily.refund(key)
		switch {
		case errors.Is(err, storage.ErrProblemReportBusy):
			response.Header().Set("Retry-After", "10")
			writeAPIError(response, request, http.StatusTooManyRequests, "problem_report_in_flight",
				"Another problem report from this account is being finished.")
		case errors.Is(err, storage.ErrProblemReportServerBusy):
			response.Header().Set("Retry-After", "60")
			writeAPIError(response, request, http.StatusTooManyRequests, "problem_reports_busy",
				"The server is receiving other problem reports; try again shortly.")
		default:
			slog.Error("create problem report", "error", err)
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The problem report could not be started.")
		}
		return
	}
	parts := make([]problemReportPartResponse, 0, len(report.Parts))
	for _, part := range report.Parts {
		parts = append(parts, problemReportPartResponse{Name: part.Name, DeclaredBytes: part.DeclaredBytes})
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusCreated, struct {
		ID            string                      `json:"id"`
		ReferenceCode string                      `json:"referenceCode"`
		ChunkBytes    int                         `json:"chunkBytes"`
		ReceiveBy     string                      `json:"receiveBy"`
		Parts         []problemReportPartResponse `json:"parts"`
	}{ID: report.ID, ReferenceCode: report.ReferenceCode, ChunkBytes: problemreports.ChunkBytes,
		ReceiveBy: report.ReceiveBy.Format(time.RFC3339), Parts: parts})
}

// validateProblemReportParts checks the declared parts against the
// allowlist and the size limits; it returns why they are refused, or "".
// A report with a description may switch every part off.
func validateProblemReportParts(parts map[string]int64, described bool) string {
	if len(parts) == 0 && !described {
		return "A report needs a description or at least one part."
	}
	var text, total int64
	for name, size := range parts {
		if !problemreports.IsPart(name) {
			return "Unknown part " + strconv.Quote(name) + "."
		}
		if size < 1 {
			return "Every part needs at least one byte."
		}
		// Each size is bounded before any is added, so no sum can overflow.
		if problemreports.IsTextPart(name) {
			if size > problemreports.MaxTextBytes {
				return "Logs, errors, device and playback are larger than 1 MiB together."
			}
			text += size
		} else if size > problemreports.MaxScreenshotUploadBytes {
			return "The screenshot is too large."
		}
		total += size
	}
	if text > problemreports.MaxTextBytes {
		return "Logs, errors, device and playback are larger than 1 MiB together."
	}
	if total > problemreports.MaxReportBytes {
		return "The report is larger than 4 MiB."
	}
	return ""
}

// problemReportTextParts are the parts the 1 MiB text limit covers.
var problemReportTextParts = map[string]bool{problemreports.PartDevice: true, problemreports.PartLogs: true,
	problemreports.PartErrors: true, problemreports.PartPlayback: true}

func writeProblemReportRateLimited(response http.ResponseWriter, request *http.Request, retryAfter time.Duration) {
	response.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
	writeAPIError(response, request, http.StatusTooManyRequests, "problem_report_rate_limited",
		"Too many problem reports from this account; try again later.")
}

func (handler *Handler) uploadProblemReportPart(response http.ResponseWriter, request *http.Request) {
	sender, ok := handler.requireProblemReportSender(response, request, false)
	if !ok || !requireProblemReportAccount(response, request, sender.principal, queryExpectedAccount(request)) {
		return
	}
	owner := sender.owner
	if owner == "" {
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "The problem report does not exist.")
		return
	}
	reportID, part := request.PathValue("reportId"), request.PathValue("part")
	if !problemReportIDPattern.MatchString(reportID) || !problemreports.IsPart(part) {
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "The problem report does not exist.")
		return
	}
	mediaType, _, _ := strings.Cut(request.Header.Get("Content-Type"), ";")
	if strings.TrimSpace(strings.ToLower(mediaType)) != "application/octet-stream" ||
		request.Header.Get("Content-Encoding") != "" {
		writeAPIError(response, request, http.StatusUnsupportedMediaType, "invalid_request",
			"Send each chunk as application/octet-stream, uncompressed.")
		return
	}
	offset, err := strconv.ParseInt(request.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "offset must be the number of bytes already sent.")
		return
	}
	chunk, err := io.ReadAll(http.MaxBytesReader(response, request.Body, problemreports.ChunkBytes))
	if err != nil {
		writeAPIError(response, request, http.StatusRequestEntityTooLarge, "problem_report_chunk_too_large",
			"A chunk may be at most 768 KiB.")
		return
	}
	if len(chunk) == 0 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "A chunk needs at least one byte.")
		return
	}
	received, err := handler.problemReports.store.AppendProblemReportPart(request.Context(), reportID, owner, part, offset,
		chunk, problemreports.ChunkBytes, handler.problemReports.now())
	var offsetErr *storage.ProblemReportOffsetError
	switch {
	case err == nil:
	case errors.As(err, &offsetErr):
		body := newAPIErrorBody(request, "problem_report_offset_mismatch",
			"The chunk does not start where the part ends; resume at details.receivedBytes.")
		body.Details = &apiErrorDetails{ReceivedBytes: offsetErr.Received}
		writeJSON(response, http.StatusConflict, struct {
			Error apiErrorBody `json:"error"`
		}{Error: body})
		return
	case errors.Is(err, storage.ErrProblemReportNotFound):
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "The problem report does not exist.")
		return
	case errors.Is(err, storage.ErrProblemReportNotReceiving):
		writeAPIError(response, request, http.StatusConflict, "problem_report_not_receiving",
			"The problem report is already finished.")
		return
	case errors.Is(err, storage.ErrProblemReportFailed):
		writeProblemReportFailed(response, request)
		return
	case errors.Is(err, storage.ErrProblemReportChunkSize):
		writeAPIError(response, request, http.StatusBadRequest, "problem_report_chunk_size",
			"Every chunk but a part's last must be exactly chunkBytes, and none may pass the part's declared size.")
		return
	case errors.Is(err, storage.ErrProblemReportExpired):
		writeAPIError(response, request, http.StatusGone, "problem_report_expired",
			"The report was not finished in time and was discarded.")
		return
	default:
		slog.Error("append problem report part", "error", err)
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The chunk could not be stored.")
		return
	}
	writeJSON(response, http.StatusOK, struct {
		Part          string `json:"part"`
		ReceivedBytes int64  `json:"receivedBytes"`
	}{Part: part, ReceivedBytes: received})
}

// writeProblemReportFailed answers for an upload the server failed: its
// bytes are gone, and the person sends the report again as a new one.
func writeProblemReportFailed(response http.ResponseWriter, request *http.Request) {
	writeAPIError(response, request, http.StatusGone, "problem_report_failed",
		"The server could not accept this report and discarded it; send it again.")
}

type apiErrorBody struct {
	Code      string           `json:"code"`
	Message   string           `json:"message"`
	RequestID string           `json:"requestId"`
	Details   *apiErrorDetails `json:"details,omitempty"`
}

type apiErrorDetails struct {
	ReceivedBytes int64 `json:"receivedBytes"`
}

func newAPIErrorBody(request *http.Request, code, message string) apiErrorBody {
	requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
	recordAPIErrorCode(request, code)
	return apiErrorBody{Code: code, Message: message, RequestID: requestID}
}

// finishProblemReport checks every part, redacts it again, takes the
// server's snapshot and marks the report ready. A part that fails its checks
// is left out (and named in the snapshot) rather than losing the report.
func (handler *Handler) finishProblemReport(response http.ResponseWriter, request *http.Request) {
	sender, ok := handler.requireProblemReportSender(response, request, false)
	if !ok || !requireProblemReportAccount(response, request, sender.principal, queryExpectedAccount(request)) {
		return
	}
	owner := sender.owner
	reportID := request.PathValue("reportId")
	if owner == "" || !problemReportIDPattern.MatchString(reportID) {
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "The problem report does not exist.")
		return
	}
	ctx := request.Context()
	claim, err := handler.problemReports.store.ClaimProblemReport(ctx, reportID, owner, handler.problemReports.now(),
		storage.ProblemReportClaimLease)
	report, contents := claim.Report, claim.Contents
	switch {
	case err == nil:
	case errors.Is(err, storage.ErrProblemReportReady):
		// A retried finish (its answer was lost) gets the same receipt.
		response.Header().Set("Cache-Control", "no-store")
		writeJSON(response, http.StatusOK, ownProblemReportResponse(report, nil))
		return
	case errors.Is(err, storage.ErrProblemReportFailed):
		writeProblemReportFailed(response, request)
		return
	case errors.Is(err, storage.ErrProblemReportFinishing):
		response.Header().Set("Retry-After", "5")
		writeAPIError(response, request, http.StatusConflict, "problem_report_finishing",
			"The report is being finished; ask again shortly.")
		return
	case errors.Is(err, storage.ErrProblemReportExpired):
		writeAPIError(response, request, http.StatusGone, "problem_report_expired",
			"The report was not finished in time and was discarded.")
		return
	case errors.Is(err, storage.ErrProblemReportNotFound):
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "The problem report does not exist.")
		return
	case errors.Is(err, storage.ErrProblemReportIncomplete):
		writeAPIError(response, request, http.StatusConflict, "problem_report_incomplete", "Some parts are not fully sent yet.")
		return
	case errors.Is(err, storage.ErrProblemReportNotReceiving):
		writeAPIError(response, request, http.StatusConflict, "problem_report_not_receiving", "The problem report is already finished.")
		return
	default:
		slog.Error("read problem report for finishing", "error", err)
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The problem report could not be finished.")
		return
	}
	now := handler.problemReports.now()
	// Every later write names the claim, so a finish that lost it (it
	// stalled past its lease and another took over) writes nothing.
	fail := func(code string) {
		_ = handler.problemReports.store.FailProblemReport(context.WithoutCancel(ctx), reportID, owner, claim.Token, code, now)
	}
	names := handler.problemReportServerHosts(request)
	stored := map[string]storage.StoredProblemReportPart{}
	var dropped, requestIDs []string
	var owned []storage.PlaybackSession
	redactions, textBytes := 0, 0
	// A request id a part names is kept only when Core issued it to this
	// sender: its own diagnostic id for one of the sender's error answers.
	issued := handler.problemReports.errors.IssuedTo(sender.digest)
	for _, name := range problemreports.Parts {
		raw, present := contents[name]
		if !present {
			continue
		}
		if name == problemreports.PartScreenshot {
			shot, err := problemreports.ReencodeScreenshot(ctx, raw)
			if errors.Is(err, problemreports.ErrScreenshotBusy) {
				// Nothing is lost: the upload goes back to receiving and the
				// same finish can be sent again.
				_ = handler.problemReports.store.ReleaseProblemReportClaim(context.WithoutCancel(ctx), reportID, owner, claim.Token)
				response.Header().Set("Retry-After", "10")
				writeAPIError(response, request, http.StatusServiceUnavailable, "problem_reports_busy",
					"The server is busy; finish the report again shortly.")
				return
			}
			if err != nil {
				dropped = append(dropped, name)
				continue
			}
			stored[name] = storage.StoredProblemReportPart{Content: shot.Content, ContentType: shot.ContentType}
			continue
		}
		part, err := problemreports.SanitizeJSONPart(ctx, name, raw, problemreports.PartOptions{Names: names,
			KnownRequestID: func(id string) bool { return issued[id] }})
		if ctx.Err() != nil {
			// The request ended: nothing is judged, and the same upload can be
			// finished again.
			_ = handler.problemReports.store.ReleaseProblemReportClaim(context.WithoutCancel(ctx), reportID, owner, claim.Token)
			return
		}
		if err != nil || textBytes+len(part.Content) > problemreports.MaxTextBytes+problemreports.MaxTextBytes/8 {
			dropped = append(dropped, name)
			continue
		}
		if name == problemreports.PartPlayback {
			ids := part.SessionIDs
			if len(ids) > maxSnapshotSessions {
				ids = ids[:maxSnapshotSessions]
			}
			// Only the sender's own sessions are named, whoever the sender is:
			// any other session id, and the scene it names, is removed.
			sessions, err := handler.problemReports.store.OwnedPlaybackSessions(ctx, sender.digest, ids)
			if err != nil {
				slog.Error("read owned playback sessions", "error", err)
				sessions = nil
			}
			ownedIDs := map[string]problemreports.OwnedSession{}
			for id, session := range sessions {
				ownedIDs[id] = problemreports.OwnedSession{SceneID: session.SceneID, RenditionID: session.RenditionID,
					DurationMS: session.MediaDurationMS}
				owned = append(owned, session)
			}
			content, stripped, err := problemreports.KeepOwnedPlayback(part.Content, ownedIDs)
			if err != nil {
				dropped = append(dropped, name)
				continue
			}
			part.Content = content
			part.Redactions += stripped
		}
		textBytes += len(part.Content)
		redactions += part.Redactions
		stored[name] = storage.StoredProblemReportPart{Content: part.Content, ContentType: "application/json",
			Redactions: part.Redactions}
		requestIDs = append(requestIDs, part.RequestIDs...)
	}
	if len(stored) == 0 && report.Description == "" {
		fail("no_valid_parts")
		writeAPIError(response, request, http.StatusUnprocessableEntity, "problem_report_invalid",
			"None of the report's parts could be accepted.")
		return
	}
	// Removing a part's bytes from the stored parts is the delete; parts
	// left out keep no content.
	for _, name := range dropped {
		stored[name] = storage.StoredProblemReportPart{}
	}
	snapshot := handler.problemReportSnapshot(ctx, sender.digest, now, owned, requestIDs, names)
	snapshot.DroppedParts = dropped
	// Every string in the snapshot was typed as it was built: nothing in it
	// is free text, an address or one of the server's own names.
	snapshotJSON, err := json.Marshal(snapshot)
	if err != nil {
		snapshotJSON = []byte("{}")
	}
	settings, err := handler.problemReports.store.ProblemReportSettings(ctx)
	if err != nil {
		settings = storage.DefaultProblemReportSettings()
	}
	ready, err := handler.problemReports.store.CompleteProblemReport(ctx, storage.CompleteProblemReportParams{
		ID: reportID, OwnerDigest: owner, ClaimToken: claim.Token, Parts: stored, ServerRedactions: redactions,
		SnapshotJSON: string(snapshotJSON),
		CompletedAt:  now, ExpiresAt: now.Add(time.Duration(settings.RetentionDays) * 24 * time.Hour)})
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrProblemReportReady):
			// Another finish received it while this one outlived its lease.
			response.Header().Set("Cache-Control", "no-store")
			writeJSON(response, http.StatusOK, ownProblemReportResponse(ready, nil))
			return
		case errors.Is(err, storage.ErrProblemReportClaimLost):
			// This finish outlived its lease; finishing again continues it.
			response.Header().Set("Retry-After", "5")
			writeAPIError(response, request, http.StatusConflict, "problem_report_finishing",
				"The report is being finished; ask again shortly.")
			return
		case errors.Is(err, storage.ErrProblemReportFailed):
			writeProblemReportFailed(response, request)
			return
		}
		slog.Error("complete problem report", "error", err)
		fail("internal_error")
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The problem report could not be finished.")
		return
	}
	if removed, err := handler.problemReports.store.EnforceProblemReportQuotas(ctx, owner, settings,
		problemreports.PerAccountBytes); err != nil {
		slog.Error("enforce problem report quotas", "error", err)
	} else if removed > 0 {
		slog.Info("removed oldest problem reports over quota", "count", removed)
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, ownProblemReportResponse(ready, dropped))
}

type ownProblemReport struct {
	ReferenceCode    string   `json:"referenceCode"`
	CreatedAt        string   `json:"createdAt"`
	ExpiresAt        string   `json:"expiresAt"`
	Parts            []string `json:"parts"`
	DroppedParts     []string `json:"droppedParts,omitempty"`
	ServerRedactions int      `json:"serverRedactions"`
}

func ownProblemReportResponse(report storage.ProblemReport, dropped []string) ownProblemReport {
	parts := []string{}
	for _, part := range report.Parts {
		if part.StoredBytes > 0 {
			parts = append(parts, part.Name)
		}
	}
	return ownProblemReport{ReferenceCode: report.ReferenceCode, CreatedAt: report.CreatedAt.Format(time.RFC3339),
		ExpiresAt: report.ExpiresAt.Format(time.RFC3339), Parts: parts, DroppedParts: dropped,
		ServerRedactions: report.ServerRedactions}
}

func (handler *Handler) listOwnProblemReports(response http.ResponseWriter, request *http.Request) {
	sender, ok := handler.requireProblemReportSender(response, request, false)
	if !ok {
		return
	}
	owner := sender.owner
	var reports []storage.ProblemReport
	var err error
	if owner != "" {
		reports, err = handler.problemReports.store.ListOwnProblemReports(request.Context(), owner)
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Sent reports could not be read.")
		return
	}
	items := make([]ownProblemReport, 0, len(reports))
	for _, report := range reports {
		items = append(items, ownProblemReportResponse(report, nil))
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, struct {
		Reports []ownProblemReport `json:"reports"`
	}{Reports: items})
}

func (handler *Handler) deleteOwnProblemReport(response http.ResponseWriter, request *http.Request) {
	sender, ok := handler.requireProblemReportSender(response, request, false)
	if !ok || !requireProblemReportAccount(response, request, sender.principal, queryExpectedAccount(request)) {
		return
	}
	principal, owner := sender.principal, sender.owner
	code, err := problemreports.ParseReferenceCode(request.PathValue("referenceCode"))
	if err == nil && owner == "" {
		err = storage.ErrProblemReportNotFound
	}
	if err == nil {
		err = handler.problemReports.store.DeleteOwnProblemReport(request.Context(), owner, code)
	}
	switch {
	case err == nil:
	case errors.Is(err, problemreports.ErrInvalidReference), errors.Is(err, storage.ErrProblemReportNotFound):
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "No sent report has that reference code.")
		return
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The report could not be deleted.")
		return
	}
	handler.recordAuthorizationAuditTarget(request, principal, "problem_report.delete_own", "succeeded", code)
	response.WriteHeader(http.StatusNoContent)
}

// problemReportAccount is the anonymous account label administrators see: a
// keyed pseudonym of the stored owner, stable for one account across its
// reports, which no digest stored elsewhere computes.
func problemReportAccount(key []byte, owner string) string {
	return keyedPseudonym(key, "label", owner)[:12]
}

type adminProblemReport struct {
	ID               string                      `json:"id"`
	ReferenceCode    string                      `json:"referenceCode"`
	Account          string                      `json:"account"`
	State            string                      `json:"state"`
	Platform         string                      `json:"platform"`
	AppVersion       string                      `json:"appVersion"`
	CreatedAt        string                      `json:"createdAt"`
	ExpiresAt        string                      `json:"expiresAt"`
	TotalBytes       int64                       `json:"totalBytes"`
	ServerRedactions int                         `json:"serverRedactions"`
	FailureCode      string                      `json:"failureCode,omitempty"`
	HasDescription   bool                        `json:"hasDescription"`
	Parts            []problemReportPartResponse `json:"parts"`
}

func adminProblemReportResponse(report storage.ProblemReport, key []byte) adminProblemReport {
	parts := []problemReportPartResponse{}
	for _, part := range report.Parts {
		if part.StoredBytes == 0 {
			continue
		}
		parts = append(parts, problemReportPartResponse{Name: part.Name, Bytes: part.StoredBytes,
			ContentType: part.ContentType, ServerRedactions: part.ServerRedactions})
	}
	return adminProblemReport{ID: report.ID, ReferenceCode: report.ReferenceCode,
		Account: problemReportAccount(key, report.OwnerDigest), State: report.State, Platform: report.Platform,
		AppVersion: report.AppVersion, CreatedAt: report.CreatedAt.Format(time.RFC3339),
		ExpiresAt: report.ExpiresAt.Format(time.RFC3339), TotalBytes: report.TotalBytes,
		ServerRedactions: report.ServerRedactions, FailureCode: report.FailureCode,
		HasDescription: report.Description != "", Parts: parts}
}

type problemReportSettingsBody struct {
	Enabled              bool  `json:"enabled"`
	RetentionDays        int   `json:"retentionDays"`
	MaxReportsPerAccount int   `json:"maxReportsPerAccount"`
	MaxTotalBytes        int64 `json:"maxTotalBytes"`
}

func problemReportSettingsResponse(settings storage.ProblemReportSettings) problemReportSettingsBody {
	return problemReportSettingsBody(settings)
}

var problemReportCursorPattern = regexp.MustCompile(`^([0-9]{1,19})_([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

// formatProblemReportCursor names where a page ends by the last report's
// creation time and id, so the next page needs no lookup of that report (it
// may have been deleted since).
func formatProblemReportCursor(report storage.ProblemReport) string {
	return strconv.FormatInt(report.CreatedAt.UnixNano(), 10) + "_" + report.ID
}

// parseProblemReportCursor reads a cursor; empty is the first page.
func parseProblemReportCursor(value string) (*storage.ProblemReportCursor, bool) {
	if value == "" {
		return nil, true
	}
	parts := problemReportCursorPattern.FindStringSubmatch(value)
	if parts == nil {
		return nil, false
	}
	created, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return nil, false
	}
	return &storage.ProblemReportCursor{CreatedUnixNano: created, ID: parts[2]}, true
}

func (handler *Handler) listProblemReports(response http.ResponseWriter, request *http.Request) {
	if !handler.requireProblemReportStore(response, request) {
		return
	}
	limit := 50
	if raw := request.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200.")
			return
		}
		limit = parsed
	}
	cursor, valid := parseProblemReportCursor(request.URL.Query().Get("cursor"))
	if !valid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "cursor is invalid.")
		return
	}
	ctx := request.Context()
	reports, err := handler.problemReports.store.ListProblemReports(ctx, cursor, limit+1)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Problem reports could not be listed.")
		return
	}
	var next *string
	if len(reports) > limit {
		reports = reports[:limit]
		last := formatProblemReportCursor(reports[len(reports)-1])
		next = &last
	}
	usage, err := handler.problemReports.store.ProblemReportUsage(ctx)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Problem reports could not be listed.")
		return
	}
	settings, err := handler.problemReports.store.ProblemReportSettings(ctx)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Problem reports could not be listed.")
		return
	}
	key, ok := handler.problemReportLabelKey(response, request)
	if !ok {
		return
	}
	items := make([]adminProblemReport, 0, len(reports))
	for _, report := range reports {
		items = append(items, adminProblemReportResponse(report, key))
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, struct {
		Reports    []adminProblemReport      `json:"reports"`
		NextCursor *string                   `json:"nextCursor"`
		Usage      map[string]int64          `json:"usage"`
		Settings   problemReportSettingsBody `json:"settings"`
	}{Reports: items, NextCursor: next, Usage: map[string]int64{"reports": usage.Reports, "bytes": usage.Bytes},
		Settings: problemReportSettingsResponse(settings)})
}

// adminProblemReport reads the report the path names, answering 404 itself.
func (handler *Handler) adminProblemReport(response http.ResponseWriter, request *http.Request) (storage.ProblemReport, bool) {
	if !handler.requireProblemReportStore(response, request) {
		return storage.ProblemReport{}, false
	}
	reportID := request.PathValue("reportId")
	if !problemReportIDPattern.MatchString(reportID) {
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "The problem report does not exist.")
		return storage.ProblemReport{}, false
	}
	report, err := handler.problemReports.store.GetProblemReport(request.Context(), reportID)
	if errors.Is(err, storage.ErrProblemReportNotFound) || (err == nil && report.State == "receiving") {
		writeAPIError(response, request, http.StatusNotFound, "problem_report_not_found", "The problem report does not exist.")
		return storage.ProblemReport{}, false
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The problem report could not be read.")
		return storage.ProblemReport{}, false
	}
	return report, true
}

func (handler *Handler) auditProblemReport(request *http.Request, action, reportID string) {
	principal, _ := request.Context().Value(principalContextKey{}).(Principal)
	handler.recordAuthorizationAuditTarget(request, principal, action, "succeeded", reportID)
}

func (handler *Handler) getProblemReport(response http.ResponseWriter, request *http.Request) {
	report, ok := handler.adminProblemReport(response, request)
	if !ok {
		return
	}
	var snapshot json.RawMessage
	if report.SnapshotJSON != "" && json.Valid([]byte(report.SnapshotJSON)) {
		snapshot = json.RawMessage(report.SnapshotJSON)
	} else {
		snapshot = json.RawMessage(`null`)
	}
	key, ok := handler.problemReportLabelKey(response, request)
	if !ok {
		return
	}
	handler.auditProblemReport(request, "problem_report.read", report.ID)
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, struct {
		adminProblemReport
		Description string          `json:"description"`
		Snapshot    json.RawMessage `json:"snapshot"`
	}{adminProblemReport: adminProblemReportResponse(report, key), Description: report.Description, Snapshot: snapshot})
}

func (handler *Handler) getProblemReportPart(response http.ResponseWriter, request *http.Request) {
	report, ok := handler.adminProblemReport(response, request)
	if !ok {
		return
	}
	part := request.PathValue("part")
	if !problemreports.IsPart(part) {
		writeAPIError(response, request, http.StatusNotFound, "problem_report_part_not_found", "The report has no such part.")
		return
	}
	stored, err := handler.problemReports.store.ProblemReportPartContent(request.Context(), report.ID, part)
	if errors.Is(err, storage.ErrProblemReportNotFound) || (err == nil && len(stored.Content) == 0) {
		writeAPIError(response, request, http.StatusNotFound, "problem_report_part_not_found", "The report has no such part.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The part could not be read.")
		return
	}
	contentType := stored.ContentType
	if contentType != "image/png" && contentType != "image/jpeg" {
		contentType = "application/json"
	}
	handler.auditProblemReport(request, "problem_report.read_part", report.ID)
	response.Header().Set("Content-Type", contentType)
	response.Header().Set("Content-Length", strconv.Itoa(len(stored.Content)))
	response.Header().Set("Cache-Control", "private, no-store")
	response.Header().Set("Content-Disposition", "inline")
	response.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	response.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = response.Write(stored.Content)
	}
}

func (handler *Handler) downloadProblemReport(response http.ResponseWriter, request *http.Request) {
	report, ok := handler.adminProblemReport(response, request)
	if !ok {
		return
	}
	if report.State != "ready" {
		writeAPIError(response, request, http.StatusConflict, "problem_report_not_ready", "Only a received report can be downloaded.")
		return
	}
	sections := problemreports.SnapshotSections
	if raw, present := request.URL.Query()["sections"]; present {
		sections = nil
		for _, value := range strings.Split(strings.Join(raw, ","), ",") {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			known := false
			for _, section := range problemreports.SnapshotSections {
				known = known || section == value
			}
			if !known {
				writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "Unknown section "+strconv.Quote(value)+".")
				return
			}
			sections = append(sections, value)
		}
	}
	bundle := problemreports.BundleReport{ReferenceCode: report.ReferenceCode, CreatedAt: report.CreatedAt,
		Platform: report.Platform, AppVersion: report.AppVersion, Description: report.Description,
		ServerRedactions: report.ServerRedactions, Parts: map[string][]byte{}}
	if report.SnapshotJSON != "" {
		_ = json.Unmarshal([]byte(report.SnapshotJSON), &bundle.Snapshot)
	}
	ctx := request.Context()
	for _, part := range report.Parts {
		if part.StoredBytes == 0 {
			continue
		}
		stored, err := handler.problemReports.store.ProblemReportPartContent(ctx, report.ID, part.Name)
		if err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The report could not be read.")
			return
		}
		bundle.Parts[part.Name] = stored.Content
		if part.Name == problemreports.PartScreenshot {
			bundle.ScreenshotType = stored.ContentType
		}
	}
	var archive bytes.Buffer
	if err := problemreports.WriteBundle(&archive, bundle, sections); err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The bundle could not be built.")
		return
	}
	handler.auditProblemReport(request, "problem_report.download", report.ID)
	response.Header().Set("Content-Type", "application/zip")
	response.Header().Set("Content-Length", strconv.Itoa(archive.Len()))
	response.Header().Set("Content-Disposition", `attachment; filename="`+problemreports.BundleName(report.ReferenceCode)+`"`)
	response.Header().Set("Cache-Control", "private, no-store")
	response.WriteHeader(http.StatusOK)
	_, _ = response.Write(archive.Bytes())
}

func (handler *Handler) deleteProblemReport(response http.ResponseWriter, request *http.Request) {
	report, ok := handler.adminProblemReport(response, request)
	if !ok {
		return
	}
	if err := handler.problemReports.store.DeleteProblemReport(request.Context(), report.ID); err != nil &&
		!errors.Is(err, storage.ErrProblemReportNotFound) {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The report could not be deleted.")
		return
	}
	handler.auditProblemReport(request, "problem_report.delete", report.ID)
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) deleteAllProblemReports(response http.ResponseWriter, request *http.Request) {
	if !handler.requireProblemReportStore(response, request) {
		return
	}
	deleted, err := handler.problemReports.store.DeleteAllProblemReports(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Problem reports could not be deleted.")
		return
	}
	handler.auditProblemReport(request, "problem_report.delete_all", strconv.FormatInt(deleted, 10))
	writeJSON(response, http.StatusOK, struct {
		Deleted int64 `json:"deleted"`
	}{Deleted: deleted})
}

func (handler *Handler) getProblemReportSettings(response http.ResponseWriter, request *http.Request) {
	if !handler.requireProblemReportStore(response, request) {
		return
	}
	settings, err := handler.problemReports.store.ProblemReportSettings(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Problem report settings could not be read.")
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, problemReportSettingsResponse(settings))
}

func (handler *Handler) putProblemReportSettings(response http.ResponseWriter, request *http.Request) {
	if !handler.requireProblemReportStore(response, request) {
		return
	}
	var body problemReportSettingsBody
	if err := decodeStrictJSON(http.MaxBytesReader(response, request.Body, 4<<10), &body); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The settings are invalid.")
		return
	}
	settings := storage.ProblemReportSettings(body)
	if !settings.Valid() {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
			"Retention is 1 to 90 days, 5 to 100 reports per account, and 100 MiB to 5 GiB in all.")
		return
	}
	if err := handler.problemReports.store.SetProblemReportSettings(request.Context(), settings); err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Problem report settings could not be saved.")
		return
	}
	writeJSON(response, http.StatusOK, problemReportSettingsResponse(settings))
}

// problemReportSnapshot is Core's view at the moment the report arrived. A
// section that cannot be read is left out; it never fails the report.
// digest is the sender's principal digest, read only against the in-memory
// error ring; sessions are the sender's own, already checked.
func (handler *Handler) problemReportSnapshot(ctx context.Context, digest string, now time.Time,
	sessions []storage.PlaybackSession, requestIDs []string, names *problemreports.ServerNames) problemreports.Snapshot {
	snapshot := problemreports.Snapshot{CapturedAt: now.UTC(), ServerErrors: []problemreports.ServerError{},
		Sessions: []problemreports.SessionSection{}}
	paused := 0
	if handler.hardwareStall != nil {
		paused = len(handler.hardwareStall.State().Open)
	}
	snapshot.Server = problemreports.TypedServerSection(handler.buildInfo.Version, handler.buildInfo.Commit,
		map[string]string{
			"database":      healthProbeStatus(ctx, handler.componentHealthChecks.Database),
			"catalog":       healthProbeStatus(ctx, handler.componentHealthChecks.Catalog),
			"scanner":       healthProbeStatus(ctx, handler.componentHealthChecks.Scanner),
			"media_runtime": healthProbeStatus(ctx, handler.componentHealthChecks.MediaRuntime),
			"accelerators":  healthProbeStatus(ctx, handler.componentHealthChecks.Accelerators),
		}, paused, names)
	if queue, err := handler.problemReports.store.SnapshotJobQueue(ctx, now.Add(-time.Hour)); err == nil {
		jobs := &problemreports.JobsSection{Paused: queue.Policy.Paused, Mode: queue.Policy.Mode,
			Counts: []problemreports.JobCount{}, FailedLastHour: []problemreports.JobFailure{}}
		for _, count := range queue.Counts {
			jobs.Counts = append(jobs.Counts, problemreports.JobCount{Type: count.Type, Status: count.Status, Count: count.Count})
		}
		for _, failure := range queue.FailedSince {
			jobs.FailedLastHour = append(jobs.FailedLastHour,
				problemreports.JobFailure{Type: failure.Type, Code: failure.Code, Count: failure.Count})
		}
		if !queue.OldestQueuedAt.IsZero() {
			jobs.OldestQueuedSecond = max(0, int64(now.Sub(queue.OldestQueuedAt)/time.Second))
		}
		snapshot.Jobs = problemreports.TypedJobs(*jobs, names)
	} else {
		slog.Warn("problem report job snapshot", "error", err)
	}
	if matched := handler.problemReports.errors.Matching(digest, now.Add(-problemReportErrorWindow), requestIDs); matched != nil {
		// A request id is the client's to choose (X-Request-ID): the server's
		// side is held to the rules the client's errors part follows.
		snapshot.ServerErrors = problemreports.TypedServerErrors(matched, names, problemreports.DefaultRoutes)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].ID < sessions[j].ID })
	for _, session := range sessions {
		snapshot.Sessions = append(snapshot.Sessions, problemreports.TypedSession(problemreports.SessionSection{
			SessionID: session.ID, Found: true, Status: session.Status, Intent: session.Intent,
			Executor: session.Executor, ExecutorDevice: session.ExecutorDevice, FailureCode: session.FailureCode,
			Width: session.RenditionWidth, Height: session.RenditionHeight, Bitrate: session.Bitrate,
			CreatedAt: session.CreatedAt}, names))
	}
	return snapshot
}
