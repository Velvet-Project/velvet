package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/confinedfile"
	"github.com/Velvet-Project/velvet-server/internal/offlineauthorization"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// DeviceDownloadStore keeps device downloads: converted copies packaged as
// VOD HLS for one device. Absent, the operations answer 503.
type DeviceDownloadStore interface {
	ReserveDeviceDownload(context.Context, storage.DeviceDownload, time.Time) (storage.DeviceDownloadState, bool, error)
	AttachDeviceDownloadSession(context.Context, string, string) error
	DiscardDeviceDownload(context.Context, string) error
	DeviceDownload(context.Context, string, string, string, time.Time) (storage.DeviceDownloadState, error)
	DeviceDownloadByToken(context.Context, string, time.Time) (storage.DeviceDownloadState, error)
	SetDeviceDownloadContent(context.Context, string, string, int64) error
	RevokeDeviceDownloads(context.Context, storage.DeviceDownloadRevocation, time.Time) ([]string, error)
	AuthorizeConvertedClientDownload(context.Context, string, string, string, string, int64, storage.EffectiveClientPolicy) error
}

// deviceDownloadContainer is a container no source has, so a download is
// always packaged (remuxed or converted), never played directly.
const deviceDownloadContainer = "velvet-hls-fmp4"

// deviceDownloadSegmentMS is the packager's segment length, for progress.
const deviceDownloadSegmentMS = 2000

// maxDeviceDownloadPlaylistBytes bounds a playlist read for rewriting.
const maxDeviceDownloadPlaylistBytes = 8 << 20

type deviceDownloadRequest struct {
	InstallationID string                       `json:"installationId"`
	XRMode         string                       `json:"xrMode"`
	FlatEyeMode    string                       `json:"flatEyeMode"`
	Capabilities   *playbackCapabilitiesRequest `json:"capabilities"`
}

type deviceDownloadResponse struct {
	ID             string    `json:"id"`
	SceneID        string    `json:"sceneId"`
	RenditionID    string    `json:"renditionId"`
	InstallationID string    `json:"installationId"`
	State          string    `json:"state"`
	Progress       float64   `json:"progress"`
	ExpiresAt      time.Time `json:"expiresAt"`
	// MasterPlaylistURL is only in the answer that created the link.
	MasterPlaylistURL string                      `json:"masterPlaylistUrl,omitempty"`
	Intent            string                      `json:"intent,omitempty"`
	StreamPlan        *playbackStreamPlanResponse `json:"streamPlan,omitempty"`
	ContentSHA256     string                      `json:"contentSha256,omitempty"`
	SizeBytes         int64                       `json:"sizeBytes,omitempty"`
}

func (handler *Handler) deviceDownloadsUnavailable(response http.ResponseWriter, request *http.Request) bool {
	if handler.deviceDownloads == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return true
	}
	return false
}

// convertedDownloadPermitted is the policy gate for a converted copy: the
// same as an original's, without original media.
func convertedDownloadPermitted(policy storage.EffectiveClientPolicy) bool {
	return policy.Rules.DownloadsAllowed && policy.Rules.OfflineStorageAllowed &&
		containsValue(policy.Rules.AllowedRenditionClasses, "offline")
}

// deviceDownloadLifetime is how long the link and package last: long enough
// to finish and resume a large download, and never past policy retention.
func deviceDownloadLifetime(policy storage.EffectiveClientPolicy) (time.Duration, time.Duration) {
	retention := time.Duration(policy.Rules.DownloadRetentionHours) * time.Hour
	return min(storage.MaxDownloadSessionLifetime, retention), retention
}

func (handler *Handler) createDeviceDownload(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "private, no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandDownloadOriginal)
	if !ok || refuseUserDeviceOffline(response, request, principal) || handler.deviceDownloadsUnavailable(response, request) {
		return
	}
	var input deviceDownloadRequest
	err := decodeJSONBody(response, request, &input)
	input.InstallationID = canonicalPlaybackSelectorUUID(input.InstallationID)
	if err != nil || !offlineauthorization.ValidUUID(input.InstallationID) || input.Capabilities == nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The device download request is invalid.")
		return
	}
	sceneID, renditionID := request.PathValue("sceneId"), canonicalPlaybackSelectorUUID(request.PathValue("renditionId"))
	location, err := handler.playbackSessions.ResolveRenditionOriginal(request.Context(), sceneID, renditionID)
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Downloadable media was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Downloadable media could not be resolved.")
		return
	}
	policy, err := handler.resolveClientPolicy(request, principal, location.LibraryID, "")
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "Download policy is unavailable.")
		return
	}
	lifetime, retention := deviceDownloadLifetime(policy)
	if !convertedDownloadPermitted(policy) || lifetime < time.Hour {
		writeAPIError(response, request, http.StatusForbidden, "download_denied_by_policy", "The effective server policy does not allow this download.")
		return
	}
	// Always packaged: remux or convert, never the original file.
	capabilities := *input.Capabilities
	capabilities.Containers, capabilities.AllowRemux, capabilities.AllowTranscode = []string{deviceDownloadContainer}, true, true
	if input.XRMode == "" {
		input.XRMode = "theater"
	}
	if input.FlatEyeMode == "" {
		input.FlatEyeMode = "auto"
	}
	keyVersion := "device-download-v1"
	if capabilities.MaxHEVCLevel >= 10 && slices.ContainsFunc(capabilities.VideoCodecs, func(codec string) bool {
		return strings.EqualFold(strings.TrimSpace(codec), transcode.CodecHEVC)
	}) {
		// Start a new plan when an earlier download might have copied HEVC above the declared level.
		keyVersion = "device-download-v2"
	}
	key, _ := json.Marshal(struct {
		Version, Scene, Rendition, XR, Eye string
		Capabilities                       playbackCapabilitiesRequest
	}{keyVersion, sceneID, renditionID, input.XRMode, input.FlatEyeMode, capabilities})
	keyDigest := sha256.Sum256(key)
	requestKey := hex.EncodeToString(keyDigest[:])
	token, tokenDigest, err := newDeviceDownloadToken()
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return
	}
	id, err := newDeviceDownloadID()
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return
	}
	account := PrincipalIdentityDigest(principal)
	now := time.Now().UTC().Truncate(time.Second)
	state, reused, err := handler.deviceDownloads.ReserveDeviceDownload(request.Context(), storage.DeviceDownload{
		ID: id, Environment: handler.deployment.Mode, AccountID: account, InstallationID: input.InstallationID,
		LibraryID: location.LibraryID, SceneID: sceneID, RenditionID: renditionID, RequestKey: requestKey,
		TokenDigest: tokenDigest, PolicySubject: storage.SubjectDigest(principal.Subject), PolicyRoles: principal.Roles,
		DeviceClass: normalizeDeviceClass(request.Header.Get(clientDeviceClassHeader)),
		ExpiresAt:   now.Add(lifetime), RetainUntil: now.Add(retention),
	}, now)
	if errors.Is(err, storage.ErrDeviceDownloadLimit) {
		response.Header().Set("Retry-After", "60")
		writeAPIError(response, request, http.StatusTooManyRequests, "device_download_limit", "Too many device downloads are being prepared; retry later.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return
	}
	if !reused {
		discard := func() {
			_ = handler.deviceDownloads.DiscardDeviceDownload(context.WithoutCancel(request.Context()), id)
		}
		if err := handler.deviceDownloads.AuthorizeConvertedClientDownload(request.Context(), handler.deployment.Mode, account,
			location.LibraryID, downloadReservationID(renditionID, requestKey), location.SizeBytes, policy); err != nil {
			discard()
			if errors.Is(err, storage.ErrClientPolicyDenied) {
				writeAPIError(response, request, http.StatusForbidden, "download_denied_by_policy", "The download exceeds the effective server limits.")
				return
			}
			writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "Download quota enforcement is unavailable.")
			return
		}
		plan, planned := handler.resolvePlaybackInput(response, request, principal, playbackPlanRequest{
			RenditionID: renditionID, DeliveryMode: "local", RenditionClass: "offline", XRMode: input.XRMode,
			FlatEyeMode: input.FlatEyeMode, Capabilities: &capabilities, InstallationID: input.InstallationID,
			downloadLifetime: lifetime,
		}, handler.playbackPlanner)
		if !planned {
			discard()
			return
		}
		if plan.SessionID == "" {
			discard()
			writeAPIError(response, request, http.StatusServiceUnavailable, "playback_unavailable", "Playback delivery is unavailable.")
			return
		}
		if err := handler.deviceDownloads.AttachDeviceDownloadSession(request.Context(), id, plan.SessionID); err != nil {
			_ = handler.revokeOwnedPlaybackSession(context.WithoutCancel(request.Context()), principal, plan.SessionID)
			handler.playbackCancellation.Cancel(plan.SessionID)
			discard()
			writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
			return
		}
		state.Download.SessionID, state.SessionStatus = plan.SessionID, "pending"
	}
	result := handler.deviceDownloadView(request.Context(), state)
	result.MasterPlaylistURL = "/api/v1/device-download-files/" + token + "/master.m3u8"
	status := http.StatusAccepted
	if reused {
		status = http.StatusOK
	}
	writeJSON(response, status, result)
}

func (handler *Handler) getDeviceDownload(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "private, no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandDownloadOriginal)
	if !ok || refuseUserDeviceOffline(response, request, principal) || handler.deviceDownloadsUnavailable(response, request) {
		return
	}
	state, err := handler.deviceDownloads.DeviceDownload(request.Context(), handler.deployment.Mode,
		PrincipalIdentityDigest(principal), canonicalPlaybackSelectorUUID(request.PathValue("downloadId")), time.Now().UTC())
	if errors.Is(err, storage.ErrDeviceDownloadNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "device_download_not_found", "The device download was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return
	}
	writeJSON(response, http.StatusOK, handler.deviceDownloadView(request.Context(), state))
}

// deleteDeviceDownload ends a download's link and package. Its record stays
// so the copy's offline playback grant can still be refreshed.
func (handler *Handler) deleteDeviceDownload(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "private, no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok || refuseUserDeviceOffline(response, request, principal) || handler.deviceDownloadsUnavailable(response, request) {
		return
	}
	account, id := PrincipalIdentityDigest(principal), canonicalPlaybackSelectorUUID(request.PathValue("downloadId"))
	now := time.Now().UTC()
	if _, err := handler.deviceDownloads.DeviceDownload(request.Context(), handler.deployment.Mode, account, id, now); err != nil {
		if errors.Is(err, storage.ErrDeviceDownloadNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "device_download_not_found", "The device download was not found.")
			return
		}
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return
	}
	if err := handler.endDeviceDownloads(request.Context(), storage.DeviceDownloadRevocation{
		Environment: handler.deployment.Mode, AccountID: account, ID: id}); err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

// endDeviceDownloads revokes the selected downloads and stops their
// conversions. Without a store there is nothing to end.
func (handler *Handler) endDeviceDownloads(ctx context.Context, revocation storage.DeviceDownloadRevocation) error {
	if handler.deviceDownloads == nil {
		return nil
	}
	sessions, err := handler.deviceDownloads.RevokeDeviceDownloads(context.WithoutCancel(ctx), revocation, time.Now().UTC())
	for _, session := range sessions {
		handler.playbackCancellation.Cancel(session)
	}
	return err
}

// deviceDownloadView reports a download's state and progress. The first
// time it sees the package ready it records the package's identity, which
// its offline playback grant binds.
func (handler *Handler) deviceDownloadView(ctx context.Context, state storage.DeviceDownloadState) deviceDownloadResponse {
	download := state.Download
	result := deviceDownloadResponse{ID: download.ID, SceneID: download.SceneID, RenditionID: download.RenditionID,
		InstallationID: download.InstallationID, State: "ended", ExpiresAt: download.ExpiresAt,
		ContentSHA256: download.ContentSHA256, SizeBytes: download.SizeBytes}
	if !download.RevokedAt.IsZero() || !download.ExpiresAt.After(time.Now()) || download.SessionID == "" {
		return result
	}
	session, err := handler.playbackSessions.GetPlaybackSession(ctx, download.SessionID, download.AccountID, false)
	if err != nil || session.Purpose != storage.PlaybackPurposeDownload {
		return result
	}
	var plan transcode.Plan
	if json.Unmarshal([]byte(session.StreamPlanJSON), &plan) == nil {
		streamPlan := toPlaybackStreamPlanResponse(plan)
		result.StreamPlan = &streamPlan
	}
	result.Intent = session.Intent
	switch session.Status {
	case "pending":
		result.State = "preparing"
	case "running":
		result.State = "preparing"
		if expected := (plan.ExpectedDurationMS + deviceDownloadSegmentMS - 1) / deviceDownloadSegmentMS; expected > 0 {
			resources, _ := handler.playbackSessions.ListPlaybackResources(ctx, session.ID, download.AccountID, false)
			segments := 0
			for _, resource := range resources {
				if resource.Kind == "segment" {
					segments++
				}
			}
			result.Progress = min(0.99, float64(segments)/float64(expected))
		}
	case "ready":
		result.State, result.Progress = "ready", 1
		if result.ContentSHA256 == "" {
			resources, err := handler.playbackSessions.ListPlaybackResources(ctx, session.ID, download.AccountID, false)
			if digest, size := deviceDownloadContent(resources); err == nil && size > 0 &&
				handler.deviceDownloads.SetDeviceDownloadContent(ctx, download.ID, digest, size) == nil {
				result.ContentSHA256, result.SizeBytes = digest, size
			}
		}
	case "failed":
		result.State = "failed"
	}
	return result
}

// deviceDownloadContent identifies a finished package by its resources.
func deviceDownloadContent(resources []storage.PlaybackResource) (string, int64) {
	sorted := append([]storage.PlaybackResource(nil), resources...)
	sort.Slice(sorted, func(left, right int) bool { return sorted[left].ID < sorted[right].ID })
	digest := sha256.New()
	var size int64
	for _, resource := range sorted {
		if !deviceDownloadResourceKind(resource.Kind) {
			continue
		}
		fmt.Fprintf(digest, "%s\x00%s\x00%d\x00%s\x00%d\n", resource.ID, resource.Kind, resource.SequenceNumber,
			resource.ChecksumSHA256, resource.SizeBytes)
		size += resource.SizeBytes
	}
	return hex.EncodeToString(digest.Sum(nil)), size
}

// deviceDownloadResourceKind reports whether a package resource is part of
// the downloaded HLS stream.
func deviceDownloadResourceKind(kind string) bool {
	switch kind {
	case "master", "media", "iframe_manifest", "init", "segment", "caption_manifest", "caption", "chapters":
		return true
	}
	return false
}

func deviceDownloadPlaylistKind(kind string) bool {
	return kind == "master" || kind == "media" || kind == "iframe_manifest" || kind == "caption_manifest"
}

// serveDeviceDownloadFile serves one file of a ready package through the
// download link. The link secret is the only credential; each fetch checks
// it has not expired or been revoked, and re-resolves the policy.
func (handler *Handler) serveDeviceDownloadFile(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Referrer-Policy", "no-referrer")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Cache-Control", "private, no-store")
	notFound := func() {
		writeAPIError(response, request, http.StatusNotFound, "device_download_not_found", "The download link is unavailable.")
	}
	token, file := request.PathValue("token"), request.PathValue("file")
	if handler.deviceDownloads == nil || strings.TrimSpace(handler.generatedAssetRoot) == "" || !validDeviceDownloadToken(token) ||
		(file != "master.m3u8" && (len(file) != 32 || !isLowerHex(file))) {
		notFound()
		return
	}
	digest := sha256.Sum256([]byte(token))
	ctx := request.Context()
	state, err := handler.deviceDownloads.DeviceDownloadByToken(ctx, hex.EncodeToString(digest[:]), time.Now().UTC())
	if errors.Is(err, storage.ErrDeviceDownloadNotFound) {
		notFound()
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_downloads_unavailable", "Device downloads are unavailable.")
		return
	}
	download := state.Download
	session, err := handler.playbackSessions.GetPlaybackSession(ctx, download.SessionID, download.AccountID, false)
	if err != nil || session.Purpose != storage.PlaybackPurposeDownload {
		notFound()
		return
	}
	policy, err := handler.clientPolicies.ResolveClientPolicy(ctx, storage.ClientPolicyContext{
		Environment: handler.deployment.Mode, LibraryID: download.LibraryID, Roles: download.PolicyRoles,
		SubjectDigest: download.PolicySubject, DeviceClass: download.DeviceClass})
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "Download policy is unavailable.")
		return
	}
	width, height, bitrate := deliveredPlaybackEnvelope(session)
	if !convertedDownloadPermitted(policy) || !clientXRModeAllowed(session.ClientXRMode, policy.Rules) ||
		width > policy.Rules.MaxPlaybackWidth || height > policy.Rules.MaxPlaybackHeight || bitrate > policy.Rules.MaxPlaybackBitrate {
		_ = handler.endDeviceDownloads(ctx, storage.DeviceDownloadRevocation{Environment: handler.deployment.Mode,
			AccountID: download.AccountID, ID: download.ID})
		writeAPIError(response, request, http.StatusForbidden, "download_revoked_by_policy", "The effective server policy no longer allows this download.")
		return
	}
	switch session.Status {
	case "ready":
	case "pending", "running":
		response.Header().Set("Retry-After", "5")
		writeAPIError(response, request, http.StatusTooEarly, "download_preparing", "The download is being prepared.")
		return
	default:
		writeAPIError(response, request, http.StatusConflict, "download_failed", "The download could not be prepared.")
		return
	}
	var resource storage.PlaybackResource
	if file == "master.m3u8" {
		resources, listErr := handler.playbackSessions.ListPlaybackResources(ctx, session.ID, download.AccountID, false)
		err = storage.ErrPlaybackSessionNotFound
		if listErr != nil {
			err = listErr
		}
		for _, item := range resources {
			if item.Kind == "master" {
				resource, err = item, nil
				break
			}
		}
	} else {
		resource, err = handler.playbackSessions.GetPlaybackResource(ctx, session.ID, file, download.AccountID, false)
	}
	if err != nil || !deviceDownloadResourceKind(resource.Kind) {
		notFound()
		return
	}
	if !deviceDownloadPlaylistKind(resource.Kind) {
		handler.serveMedia(func() { handler.serveResolvedPlaybackResource(response, request, resource, "private, no-store") })
		return
	}
	body, modified, err := handler.readDeviceDownloadPlaylist(resource.StorageKey)
	if err != nil {
		notFound()
		return
	}
	body = deviceDownloadPlaylist(body, session.ID)
	if (resource.Kind == "media" || resource.Kind == "iframe_manifest") && !bytes.Contains(body, []byte("#EXT-X-ENDLIST")) {
		writeAPIError(response, request, http.StatusConflict, "download_failed", "The download could not be prepared.")
		return
	}
	sum := sha256.Sum256(body)
	response.Header().Set("Content-Type", resource.ContentType)
	response.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
	if etagMatches(request.Header.Get("If-None-Match"), response.Header().Get("ETag")) {
		response.WriteHeader(http.StatusNotModified)
		return
	}
	handler.serveMedia(func() {
		clearDeliveryWriteDeadline(response, request)
		http.ServeContent(response, request, filepath.Base(resource.StorageKey), modified, bytes.NewReader(body))
	})
}

// deviceDownloadPlaylist makes a package playlist a complete VOD playlist
// whose URIs are relative to the link: the session path never leaves the
// server, and every file is fetched with the same link secret.
func deviceDownloadPlaylist(body []byte, sessionID string) []byte {
	text := strings.ReplaceAll(string(body), "/api/v1/playback-sessions/"+sessionID+"/resources/", "")
	text = strings.Replace(text, "#EXT-X-PLAYLIST-TYPE:EVENT", "#EXT-X-PLAYLIST-TYPE:VOD", 1)
	return []byte(text)
}

func (handler *Handler) readDeviceDownloadPlaylist(key string) ([]byte, time.Time, error) {
	root, err := confinedfile.OpenRoot(handler.generatedAssetRoot)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer root.Close()
	file, info, err := confinedfile.OpenRegular(root, filepath.FromSlash(key))
	if err != nil {
		return nil, time.Time{}, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, maxDeviceDownloadPlaylistBytes+1))
	if err == nil && (len(body) == 0 || len(body) > maxDeviceDownloadPlaylistBytes || !bytes.HasPrefix(body, []byte("#EXTM3U"))) {
		err = errInvalidPlaybackMaster
	}
	return body, info.ModTime(), err
}

// newDeviceDownloadToken returns a link secret and the digest stored for it.
func newDeviceDownloadToken() (string, string, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", "", err
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(digest[:]), nil
}

func validDeviceDownloadToken(token string) bool {
	if len(token) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil
}

// newDeviceDownloadID returns a random version 4 UUID.
func newDeviceDownloadID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	text := hex.EncodeToString(value[:])
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:], nil
}

func isLowerHex(value string) bool {
	_, err := hex.DecodeString(value)
	return err == nil && strings.ToLower(value) == value
}
