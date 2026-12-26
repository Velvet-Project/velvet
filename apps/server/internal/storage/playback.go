package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

var (
	ErrPlaybackSessionNotFound = errors.New("playback session not found")
	ErrPlaybackSessionInvalid  = errors.New("invalid playback session")
)

type CreatePlaybackSessionParams struct {
	LibraryID, SceneID, EditionID, PresentationID, RenditionID, BlobID, Intent string
	SelectedLocationID                                                         string
	ViewMode, Projection, StereoLayout, ClientXRMode                           string
	Executor, CapabilityKey                                                    string
	ExecutorDevice                                                             string
	OwnerSubjectDigest                                                         string
	StreamPlanJSON                                                             string
	HorizontalFOV, VerticalFOV                                                 float64
	Bitrate, RenditionWidth, RenditionHeight                                   int64
	// StartPositionMS is where a transcoded session's stream starts in scene
	// time; 0 starts at the beginning.
	StartPositionMS int64
	Lifetime        time.Duration
	// Purpose is PlaybackPurposeStream (the default) or
	// PlaybackPurposeDownload, a device download's package.
	Purpose string
}

// Playback session purposes. A download session lives longer and is served
// only through its device download link.
const (
	PlaybackPurposeStream   = "stream"
	PlaybackPurposeDownload = "download"
	// MaxDownloadSessionLifetime bounds a download session: long enough to
	// finish and resume a large download.
	MaxDownloadSessionLifetime = 72 * time.Hour
)

type PlaybackSession struct {
	ID, LibraryID, SceneID, EditionID, PresentationID, RenditionID, BlobID string
	SelectedLocationID                                                     string
	Intent, Status                                                         string
	ViewMode, Projection, StereoLayout, ClientXRMode                       string
	Executor, CapabilityKey                                                string
	ExecutorDevice                                                         string
	// FailureCode is the client-visible reason a failed session ended, such
	// as playback_restart_required; empty for a plain failure.
	FailureCode string
	// StartPositionMS is where the stream starts in scene time: a transcoded
	// session can start at a resume or restart position instead of 0.
	StartPositionMS                          int64
	OwnerSubjectDigest                       string
	StreamPlanJSON                           string
	HorizontalFOV, VerticalFOV               float64
	Bitrate, RenditionWidth, RenditionHeight int64
	ExpiresAt, CreatedAt, UpdatedAt          time.Time
	// MediaDurationMS is the media's duration as Core measured it; only
	// OwnedPlaybackSessions reads it (0 when unknown).
	MediaDurationMS int64
	Purpose         string
}

type PlaybackActivity struct {
	EventID                string
	Sequence               int64
	Kind                   string
	PositionMS, DurationMS int64
	PlaybackRate           float64
	LoopStartMS, LoopEndMS *int64
	Reason                 string
	OccurredAt             *time.Time
}

type PlaybackActivityInput struct {
	EventID                string
	Sequence               int64
	Kind                   string
	PositionMS, DurationMS int64
	PlaybackRate           float64
	LoopStartMS, LoopEndMS *int64
	Reason                 string
}

type PlaybackLocation struct {
	SourceRoot, RelativePath string
}

type PlaybackSessionWork struct {
	Session      PlaybackSession
	SourceSHA256 string
	Locations    []PlaybackLocation
}

type CreatePlaybackResourceParams struct {
	ID, Kind, StorageKey, ContentType, ChecksumSHA256 string
	MetadataJSON                                      string
	SequenceNumber                                    int
	SizeBytes                                         int64
}

type PlaybackResource struct {
	ID, SessionID, Kind, StorageKey, ContentType, ChecksumSHA256 string
	MetadataJSON                                                 string
	SequenceNumber                                               int
	SizeBytes                                                    int64
	CreatedAt                                                    time.Time
}

type OriginalMediaLocation struct {
	Width, Height, Bitrate                      int64
	LibraryID, SourceRoot, RelativePath, BlobID string
	EditionID, PresentationID, SHA256           string
	SizeBytes                                   int64
	ModifiedAt                                  time.Time
}

// PendingSession is the session these parameters create, before it has an
// identifier or timestamps. The playback planner uses it to find the
// package such a session would produce before creating it.
func (params CreatePlaybackSessionParams) PendingSession() PlaybackSession {
	return PlaybackSession{LibraryID: params.LibraryID, SceneID: params.SceneID,
		EditionID: params.EditionID, PresentationID: params.PresentationID, RenditionID: params.RenditionID,
		BlobID: params.BlobID, SelectedLocationID: params.SelectedLocationID, Intent: params.Intent,
		ViewMode: params.ViewMode, Projection: params.Projection, ClientXRMode: params.ClientXRMode,
		StereoLayout: params.StereoLayout, HorizontalFOV: params.HorizontalFOV, VerticalFOV: params.VerticalFOV,
		Executor: params.Executor, CapabilityKey: params.CapabilityKey, ExecutorDevice: params.ExecutorDevice,
		StreamPlanJSON:     params.StreamPlanJSON,
		OwnerSubjectDigest: params.OwnerSubjectDigest,
		Bitrate:            params.Bitrate,
		RenditionWidth:     params.RenditionWidth,
		RenditionHeight:    params.RenditionHeight,
		StartPositionMS:    params.StartPositionMS,
		Purpose:            params.Purpose,
		Status:             "pending"}
}

func (database *Database) CreatePlaybackSession(ctx context.Context,
	params CreatePlaybackSessionParams) (PlaybackSession, error) {
	if strings.TrimSpace(params.StreamPlanJSON) == "" {
		params.StreamPlanJSON = "{}"
	}
	if strings.TrimSpace(params.ClientXRMode) == "" {
		params.ClientXRMode = "theater"
	}
	if params.Purpose == "" {
		params.Purpose = PlaybackPurposeStream
	}
	maxLifetime := 24 * time.Hour
	if params.Purpose == PlaybackPurposeDownload {
		maxLifetime = MaxDownloadSessionLifetime
	}
	if strings.TrimSpace(params.LibraryID) == "" || strings.TrimSpace(params.SceneID) == "" ||
		strings.TrimSpace(params.EditionID) == "" || strings.TrimSpace(params.PresentationID) == "" ||
		strings.TrimSpace(params.RenditionID) == "" || strings.TrimSpace(params.BlobID) == "" ||
		strings.TrimSpace(params.SelectedLocationID) == "" ||
		len(params.OwnerSubjectDigest) != 64 ||
		len(params.StreamPlanJSON) > 4096 || !json.Valid([]byte(params.StreamPlanJSON)) ||
		(params.Intent != "direct" && params.Intent != "remux" && params.Intent != "transcode") ||
		(params.ClientXRMode != "theater" && params.ClientXRMode != "immersive" &&
			params.ClientXRMode != "passthrough" && params.ClientXRMode != "mixed_reality") ||
		params.Bitrate < 0 || params.StartPositionMS < 0 ||
		params.Lifetime < time.Minute || params.Lifetime > maxLifetime ||
		(params.Purpose != PlaybackPurposeStream && params.Purpose != PlaybackPurposeDownload) {
		return PlaybackSession{}, ErrPlaybackSessionInvalid
	}
	var exists int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM renditions rendition
		JOIN presentations presentation ON presentation.id=rendition.presentation_id
		JOIN editions edition ON edition.id=presentation.edition_id JOIN scenes scene ON scene.id=edition.scene_id
		WHERE scene.library_id=? AND scene.id=? AND edition.id=? AND presentation.id=? AND rendition.id=?
		AND rendition.blob_id=? AND EXISTS (SELECT 1 FROM file_locations location
		JOIN library_sources source ON source.id=location.source_id
		WHERE location.id=? AND location.library_id=scene.library_id AND location.blob_id=rendition.blob_id
		AND location.available=? AND source.enabled=? AND source.kind=?)`), params.LibraryID, params.SceneID,
		params.EditionID, params.PresentationID, params.RenditionID, params.BlobID, params.SelectedLocationID,
		true, true, LibrarySourceKindFilesystem).Scan(&exists); err != nil {
		return PlaybackSession{}, fmt.Errorf("validate playback session graph: %w", err)
	}
	if exists != 1 {
		return PlaybackSession{}, ErrPlaybackSessionInvalid
	}
	id, err := newUUIDv7()
	if err != nil {
		return PlaybackSession{}, fmt.Errorf("create playback session identifier: %w", err)
	}
	now := time.Now().UTC()
	session := params.PendingSession()
	session.ID, session.ExpiresAt, session.CreatedAt, session.UpdatedAt = id, now.Add(params.Lifetime), now, now
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO playback_sessions
		(id,library_id,scene_id,edition_id,presentation_id,rendition_id,blob_id,intent,status,expires_at,created_at,updated_at,
		 view_mode,projection,stereo_layout,horizontal_fov,vertical_fov,bitrate,rendition_width,rendition_height,executor,capability_key,selected_location_id,executor_device,owner_subject_digest,stream_plan_json,client_xr_mode,start_position_ms,purpose)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`), session.ID, session.LibraryID, session.SceneID, session.EditionID,
		session.PresentationID, session.RenditionID, session.BlobID, session.Intent, session.Status,
		formatTime(session.ExpiresAt), formatTime(now), formatTime(now), session.ViewMode, session.Projection,
		session.StereoLayout, session.HorizontalFOV, session.VerticalFOV, session.Bitrate, session.RenditionWidth,
		session.RenditionHeight, session.Executor,
		session.CapabilityKey, params.SelectedLocationID, params.ExecutorDevice, params.OwnerSubjectDigest,
		params.StreamPlanJSON, params.ClientXRMode, params.StartPositionMS, params.Purpose); err != nil {
		return PlaybackSession{}, fmt.Errorf("create playback session: %w", err)
	}
	return session, nil
}

func (database *Database) GetPlaybackSession(ctx context.Context, id, ownerSubjectDigest string,
	allowAnyOwner bool) (PlaybackSession, error) {
	ownerClause, ownerArgs, err := playbackOwnerClause(ownerSubjectDigest, allowAnyOwner)
	if err != nil {
		return PlaybackSession{}, err
	}
	query := `SELECT id,library_id,scene_id,edition_id,
		presentation_id,rendition_id,blob_id,intent,status,expires_at,created_at,updated_at,
		view_mode,projection,stereo_layout,horizontal_fov,vertical_fov,bitrate,rendition_width,rendition_height,executor,capability_key,selected_location_id,executor_device,owner_subject_digest,stream_plan_json,client_xr_mode,failure_code,start_position_ms,purpose
		FROM playback_sessions session WHERE session.id=? AND session.expires_at>? AND session.status <> 'revoked'` + ownerClause
	args := []any{id, formatTime(time.Now().UTC())}
	args = append(args, ownerArgs...)
	return scanPlaybackSession(database.sql.QueryRowContext(ctx, database.bind(query), args...))
}

func (database *Database) RecordPlaybackActivity(ctx context.Context, id, ownerSubjectDigest string,
	allowAnyOwner bool, input PlaybackActivityInput) (PlaybackActivity, error) {
	if !isUUID(input.EventID) || input.Sequence < 1 || input.PositionMS < 0 || input.DurationMS <= 0 ||
		input.PositionMS > input.DurationMS || input.PlaybackRate < 0.25 || input.PlaybackRate > 4 ||
		len(input.Reason) > 40 || (input.Kind != "started" && input.Kind != "progress" && input.Kind != "stopped") ||
		(input.LoopStartMS != nil && (*input.LoopStartMS < 0 || *input.LoopStartMS > input.DurationMS)) ||
		(input.LoopEndMS != nil && (*input.LoopEndMS < 0 || *input.LoopEndMS > input.DurationMS)) ||
		(input.LoopStartMS != nil && input.LoopEndMS != nil && *input.LoopStartMS >= *input.LoopEndMS) {
		return PlaybackActivity{}, ErrPlaybackSessionInvalid
	}
	ownerClause, ownerArgs, err := playbackOwnerClause(ownerSubjectDigest, allowAnyOwner)
	if err != nil {
		return PlaybackActivity{}, err
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return PlaybackActivity{}, fmt.Errorf("begin playback activity: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := `SELECT activity_event_id,activity_sequence,activity_kind,activity_position_ms,
		activity_duration_ms,activity_rate,activity_loop_start_ms,activity_loop_end_ms,activity_reason,
		activity_occurred_at FROM playback_sessions session WHERE session.id=? AND session.expires_at>?
		AND session.status <> 'revoked'` + ownerClause
	args := []any{id, formatTime(time.Now().UTC())}
	args = append(args, ownerArgs...)
	current, err := scanPlaybackActivity(tx.QueryRowContext(ctx, database.bind(query), args...))
	if err != nil {
		return PlaybackActivity{}, err
	}
	if current.EventID == input.EventID {
		return current, nil
	}
	if input.Sequence != current.Sequence+1 || !validPlaybackActivityTransition(current.Kind, input.Kind) {
		return PlaybackActivity{}, ErrPlaybackSessionInvalid
	}
	now := time.Now().UTC()
	update := `UPDATE playback_sessions SET activity_event_id=?,activity_sequence=?,activity_kind=?,
		activity_position_ms=?,activity_duration_ms=?,activity_rate=?,activity_loop_start_ms=?,activity_loop_end_ms=?,
		activity_reason=?,activity_occurred_at=?,updated_at=? WHERE id=? AND activity_sequence=?` + ownerClause
	update = strings.ReplaceAll(update, "session.owner_subject_digest", "owner_subject_digest")
	updateArgs := []any{input.EventID, input.Sequence, input.Kind, input.PositionMS, input.DurationMS,
		input.PlaybackRate, input.LoopStartMS, input.LoopEndMS, input.Reason, formatTime(now), formatTime(now), id,
		current.Sequence}
	updateArgs = append(updateArgs, ownerArgs...)
	result, err := tx.ExecContext(ctx, database.bind(update), updateArgs...)
	if err != nil {
		return PlaybackActivity{}, fmt.Errorf("record playback activity: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return PlaybackActivity{}, ErrPlaybackSessionInvalid
	}
	if err := tx.Commit(); err != nil {
		return PlaybackActivity{}, fmt.Errorf("commit playback activity: %w", err)
	}
	return PlaybackActivity{EventID: input.EventID, Sequence: input.Sequence, Kind: input.Kind,
		PositionMS: input.PositionMS, DurationMS: input.DurationMS, PlaybackRate: input.PlaybackRate,
		LoopStartMS: input.LoopStartMS, LoopEndMS: input.LoopEndMS, Reason: input.Reason, OccurredAt: &now}, nil
}

func (database *Database) GetPlaybackActivity(ctx context.Context, id, ownerSubjectDigest string,
	allowAnyOwner bool) (PlaybackActivity, error) {
	ownerClause, ownerArgs, err := playbackOwnerClause(ownerSubjectDigest, allowAnyOwner)
	if err != nil {
		return PlaybackActivity{}, err
	}
	query := `SELECT activity_event_id,activity_sequence,activity_kind,activity_position_ms,
		activity_duration_ms,activity_rate,activity_loop_start_ms,activity_loop_end_ms,activity_reason,
		activity_occurred_at FROM playback_sessions session WHERE session.id=? AND session.expires_at>?
		AND session.status <> 'revoked'` + ownerClause
	args := []any{id, formatTime(time.Now().UTC())}
	args = append(args, ownerArgs...)
	return scanPlaybackActivity(database.sql.QueryRowContext(ctx, database.bind(query), args...))
}

func validPlaybackActivityTransition(current, next string) bool {
	if current == "" || current == "stopped" {
		return next == "started"
	}
	if current == "started" || current == "progress" {
		return next == "progress" || next == "stopped"
	}
	return false
}

func scanPlaybackActivity(row rowScanner) (PlaybackActivity, error) {
	var activity PlaybackActivity
	var loopStart, loopEnd sql.NullInt64
	var occurred sql.NullString
	err := row.Scan(&activity.EventID, &activity.Sequence, &activity.Kind, &activity.PositionMS,
		&activity.DurationMS, &activity.PlaybackRate, &loopStart, &loopEnd, &activity.Reason, &occurred)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaybackActivity{}, ErrPlaybackSessionNotFound
	}
	if err != nil {
		return PlaybackActivity{}, fmt.Errorf("get playback activity: %w", err)
	}
	if loopStart.Valid {
		value := loopStart.Int64
		activity.LoopStartMS = &value
	}
	if loopEnd.Valid {
		value := loopEnd.Int64
		activity.LoopEndMS = &value
	}
	if occurred.Valid {
		value, parseErr := parseTime(occurred.String)
		if parseErr != nil {
			return PlaybackActivity{}, fmt.Errorf("parse playback activity time: %w", parseErr)
		}
		activity.OccurredAt = &value
	}
	return activity, nil
}

func (database *Database) ResolveRenditionOriginal(ctx context.Context, sceneID,
	renditionID string) (OriginalMediaLocation, error) {
	var location OriginalMediaLocation
	var modifiedAt string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT scene.library_id,source.locator,location.relative_path,
		location.size_bytes,location.modified_at,rendition.blob_id,edition.id,presentation.id,blob.sha256,rendition.width,rendition.height,rendition.bitrate FROM renditions rendition
		JOIN media_blobs blob ON blob.id=rendition.blob_id
		JOIN presentations presentation ON presentation.id=rendition.presentation_id
		JOIN editions edition ON edition.id=presentation.edition_id
		JOIN scenes scene ON scene.id=edition.scene_id
		JOIN file_locations location ON location.blob_id=rendition.blob_id AND location.library_id=scene.library_id
		JOIN library_sources source ON source.id=location.source_id
		WHERE scene.id=? AND rendition.id=? AND location.available=? AND source.enabled=? AND source.kind=?
		ORDER BY location.source_id,location.relative_path LIMIT 1`), sceneID, renditionID, true, true,
		LibrarySourceKindFilesystem).Scan(&location.LibraryID, &location.SourceRoot, &location.RelativePath, &location.SizeBytes, &modifiedAt, &location.BlobID, &location.EditionID, &location.PresentationID, &location.SHA256, &location.Width, &location.Height, &location.Bitrate)
	if errors.Is(err, sql.ErrNoRows) {
		return OriginalMediaLocation{}, ErrPlaybackSessionNotFound
	}
	if err != nil {
		return OriginalMediaLocation{}, fmt.Errorf("resolve rendition original: %w", err)
	}
	location.ModifiedAt, err = parseTime(modifiedAt)
	if err != nil {
		return OriginalMediaLocation{}, fmt.Errorf("parse rendition original modification: %w", err)
	}
	return location, nil
}

func scanPlaybackSession(row rowScanner) (PlaybackSession, error) {
	var session PlaybackSession
	var expiresAt, createdAt, updatedAt string
	err := row.Scan(&session.ID,
		&session.LibraryID, &session.SceneID, &session.EditionID, &session.PresentationID, &session.RenditionID,
		&session.BlobID, &session.Intent, &session.Status, &expiresAt, &createdAt, &updatedAt,
		&session.ViewMode, &session.Projection, &session.StereoLayout, &session.HorizontalFOV,
		&session.VerticalFOV, &session.Bitrate, &session.RenditionWidth, &session.RenditionHeight,
		&session.Executor, &session.CapabilityKey, &session.SelectedLocationID,
		&session.ExecutorDevice, &session.OwnerSubjectDigest, &session.StreamPlanJSON, &session.ClientXRMode,
		&session.FailureCode, &session.StartPositionMS, &session.Purpose)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaybackSession{}, ErrPlaybackSessionNotFound
	}
	if err != nil {
		return PlaybackSession{}, fmt.Errorf("get playback session: %w", err)
	}
	if session.ExpiresAt, err = parseTime(expiresAt); err != nil {
		return PlaybackSession{}, fmt.Errorf("parse playback session expiry: %w", err)
	}
	if session.CreatedAt, err = parseTime(createdAt); err != nil {
		return PlaybackSession{}, fmt.Errorf("parse playback session creation: %w", err)
	}
	if session.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return PlaybackSession{}, fmt.Errorf("parse playback session update: %w", err)
	}
	return session, nil
}

func (database *Database) ClaimPlaybackSession(ctx context.Context, id string) (PlaybackSessionWork, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return PlaybackSessionWork{}, fmt.Errorf("begin playback session claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	session, err := scanPlaybackSession(tx.QueryRowContext(ctx, database.bind(`SELECT id,library_id,scene_id,edition_id,
		presentation_id,rendition_id,blob_id,intent,status,expires_at,created_at,updated_at,
		view_mode,projection,stereo_layout,horizontal_fov,vertical_fov,bitrate,rendition_width,rendition_height,executor,capability_key,selected_location_id,executor_device,owner_subject_digest,stream_plan_json,client_xr_mode,failure_code,start_position_ms,purpose
		FROM playback_sessions WHERE id=? AND expires_at>? AND status IN ('pending','failed')
		AND NOT EXISTS(SELECT 1 FROM playback_resources WHERE session_id=playback_sessions.id)`), id,
		formatTime(time.Now().UTC())))
	if err != nil {
		return PlaybackSessionWork{}, err
	}
	now := time.Now().UTC()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET status='running',failure_code='',updated_at=?
		WHERE id=? AND status IN ('pending','failed')`), formatTime(now), id)
	if err != nil {
		return PlaybackSessionWork{}, fmt.Errorf("claim playback session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return PlaybackSessionWork{}, ErrPlaybackSessionInvalid
	}
	locations, err := database.playbackLocations(ctx, tx, session.LibraryID, session.BlobID, session.SelectedLocationID)
	if err != nil {
		return PlaybackSessionWork{}, err
	}
	if len(locations) == 0 {
		return PlaybackSessionWork{}, ErrPlaybackSessionNotFound
	}
	var sourceSHA256 string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT sha256 FROM media_blobs WHERE id=?`), session.BlobID).
		Scan(&sourceSHA256); err != nil {
		return PlaybackSessionWork{}, fmt.Errorf("get playback source digest: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return PlaybackSessionWork{}, fmt.Errorf("commit playback session claim: %w", err)
	}
	session.Status, session.FailureCode, session.UpdatedAt = "running", "", now
	return PlaybackSessionWork{Session: session, SourceSHA256: sourceSHA256, Locations: locations}, nil
}

// PlaybackSourceLocations lists where a blob can be read for playback,
// preferredLocationID first; empty when none is available.
func (database *Database) PlaybackSourceLocations(ctx context.Context, libraryID, blobID,
	preferredLocationID string) ([]PlaybackLocation, error) {
	return database.playbackLocations(ctx, database.sql, libraryID, blobID, preferredLocationID)
}

func (database *Database) playbackLocations(ctx context.Context, query queryContextRunner, libraryID, blobID,
	preferredLocationID string) ([]PlaybackLocation, error) {
	rows, err := query.QueryContext(ctx, database.bind(`SELECT ls.locator,fl.relative_path
		FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
		WHERE fl.library_id=? AND fl.blob_id=? AND fl.available=? AND ls.enabled=? AND ls.kind=?
		ORDER BY CASE WHEN fl.id=? THEN 0 ELSE 1 END,fl.source_id,fl.relative_path LIMIT 8`), libraryID,
		blobID, true, true, LibrarySourceKindFilesystem, preferredLocationID)
	if err != nil {
		return nil, fmt.Errorf("list playback locations: %w", err)
	}
	defer rows.Close()
	locations := make([]PlaybackLocation, 0, 8)
	for rows.Next() {
		var location PlaybackLocation
		if err := rows.Scan(&location.SourceRoot, &location.RelativePath); err != nil {
			return nil, fmt.Errorf("scan playback location: %w", err)
		}
		locations = append(locations, location)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate playback locations: %w", err)
	}
	return locations, nil
}

// MaxPlaybackResources bounds one session's package against runaway output:
// about 27 hours of 2 s segments, whose playlist stays under its 8 MiB limit.
const MaxPlaybackResources = 50_000

// playbackResourceBatch is how many resources one publication statement reads or
// inserts: it bounds a message to about 1 MB.
const playbackResourceBatch = 2000

func (database *Database) CompletePlaybackSession(ctx context.Context, sessionID string,
	params []CreatePlaybackResourceParams) ([]PlaybackResource, error) {
	return database.publishPlaybackResources(ctx, sessionID, params, true)
}

// PublishPlaybackResources makes only complete, atomically installed resources
// readable while the encoder continues. Session ownership and policy are unchanged.
func (database *Database) PublishPlaybackResources(ctx context.Context, sessionID string,
	params []CreatePlaybackResourceParams) ([]PlaybackResource, error) {
	return database.publishPlaybackResources(ctx, sessionID, params, false)
}

func (database *Database) publishPlaybackResources(ctx context.Context, sessionID string,
	params []CreatePlaybackResourceParams, complete bool) ([]PlaybackResource, error) {
	if len(params) == 0 || len(params) > MaxPlaybackResources {
		return nil, ErrPlaybackSessionInvalid
	}
	seen, ids := make(map[string]struct{}, len(params)), make(map[string]struct{}, len(params))
	for _, item := range params {
		identity := fmt.Sprintf("%s:%d", item.Kind, item.SequenceNumber)
		if item.ID == "" || !validPlaybackResourceKind(item.Kind) || item.SequenceNumber < 0 ||
			!validPlaybackStorageKey(item.StorageKey) || len(item.ContentType) == 0 || len(item.ContentType) > 128 ||
			item.SizeBytes < 0 || !validLowerHex(item.ChecksumSHA256, 64) || !validPlaybackResourceMetadata(item.MetadataJSON) {
			return nil, ErrPlaybackSessionInvalid
		}
		if _, exists := seen[identity]; exists {
			return nil, ErrPlaybackSessionInvalid
		}
		if _, exists := ids[item.ID]; exists {
			return nil, ErrPlaybackSessionInvalid
		}
		seen[identity], ids[item.ID] = struct{}{}, struct{}{}
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin playback completion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	status := "running"
	if complete {
		status = "ready"
	}
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET status=?,updated_at=?
		WHERE id=? AND status='running' AND expires_at>?`), status, formatTime(now), sessionID, formatTime(now))
	if err != nil {
		return nil, fmt.Errorf("publish playback session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return nil, ErrPlaybackSessionInvalid
	}
	// The session UPDATE above serializes publication, so a read followed by the
	// writes keeps the immutability checks explicit.
	resources := make([]PlaybackResource, 0, len(params))
	for batch := range slices.Chunk(params, playbackResourceBatch) {
		prior, err := database.priorPlaybackResources(ctx, tx, batch)
		if err != nil {
			return nil, fmt.Errorf("read published playback resources: %w", err)
		}
		fresh := make([]CreatePlaybackResourceParams, 0, len(batch))
		for _, item := range batch {
			published, exists := prior[item.ID]
			if !exists {
				fresh = append(fresh, item)
			} else if err := database.revisePlaybackResource(ctx, tx, sessionID, published, item); err != nil {
				return nil, err
			}
			resources = append(resources, PlaybackResource{ID: item.ID, SessionID: sessionID, Kind: item.Kind,
				SequenceNumber: item.SequenceNumber, StorageKey: item.StorageKey, ContentType: item.ContentType,
				SizeBytes: item.SizeBytes, ChecksumSHA256: item.ChecksumSHA256,
				MetadataJSON: normalizedPlaybackResourceMetadata(item.MetadataJSON), CreatedAt: now})
		}
		if err := database.insertPlaybackResources(ctx, tx, sessionID, fresh, now); err != nil {
			return nil, fmt.Errorf("publish playback resources: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit playback completion: %w", err)
	}
	return resources, nil
}

// priorPlaybackResources returns the published resources among items, by ID,
// whichever session owns them.
func (database *Database) priorPlaybackResources(ctx context.Context, tx *sql.Tx,
	items []CreatePlaybackResourceParams) (map[string]PlaybackResource, error) {
	ids := make([]string, len(items))
	for index, item := range items {
		ids[index] = item.ID
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id,session_id,kind,sequence_number,storage_key,
		content_type,size_bytes,checksum_sha256,metadata_json FROM playback_resources WHERE id=ANY(?::varchar[])`), ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prior := map[string]PlaybackResource{}
	for rows.Next() {
		var item PlaybackResource
		if err := rows.Scan(&item.ID, &item.SessionID, &item.Kind, &item.SequenceNumber, &item.StorageKey,
			&item.ContentType, &item.SizeBytes, &item.ChecksumSHA256, &item.MetadataJSON); err != nil {
			return nil, err
		}
		prior[item.ID] = item
	}
	return prior, rows.Err()
}

// revisePlaybackResource accepts item for an already published resource: it
// must be identical, except that a manifest may name a newer revision.
func (database *Database) revisePlaybackResource(ctx context.Context, tx *sql.Tx, sessionID string,
	prior PlaybackResource, item CreatePlaybackResourceParams) error {
	mutable := item.Kind == "master" || item.Kind == "media" || item.Kind == "caption_manifest" ||
		item.Kind == "iframe_manifest"
	if prior.SessionID != sessionID || prior.Kind != item.Kind || prior.SequenceNumber != item.SequenceNumber ||
		prior.ContentType != item.ContentType || prior.MetadataJSON != normalizedPlaybackResourceMetadata(item.MetadataJSON) ||
		(!mutable && (prior.StorageKey != item.StorageKey || prior.SizeBytes != item.SizeBytes || prior.ChecksumSHA256 != item.ChecksumSHA256)) {
		return ErrPlaybackSessionInvalid
	}
	if !mutable {
		return nil
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE playback_resources SET storage_key=?,size_bytes=?,checksum_sha256=?
		WHERE id=? AND session_id=?`), item.StorageKey, item.SizeBytes, item.ChecksumSHA256, item.ID, sessionID); err != nil {
		return fmt.Errorf("publish playback resource: %w", err)
	}
	return nil
}

// insertPlaybackResources adds items in one statement. Each column is one array
// parameter, so the bind parameter limit does not depend on the row count.
func (database *Database) insertPlaybackResources(ctx context.Context, tx *sql.Tx, sessionID string,
	items []CreatePlaybackResourceParams, now time.Time) error {
	if len(items) == 0 {
		return nil
	}
	ids, kinds, keys := make([]string, len(items)), make([]string, len(items)), make([]string, len(items))
	types, checksums, metadata := make([]string, len(items)), make([]string, len(items)), make([]string, len(items))
	sequences, sizes := make([]int64, len(items)), make([]int64, len(items))
	for index, item := range items {
		ids[index], kinds[index], keys[index] = item.ID, item.Kind, item.StorageKey
		types[index], checksums[index] = item.ContentType, item.ChecksumSHA256
		metadata[index] = normalizedPlaybackResourceMetadata(item.MetadataJSON)
		sequences[index], sizes[index] = int64(item.SequenceNumber), item.SizeBytes
	}
	_, err := tx.ExecContext(ctx, database.bind(`INSERT INTO playback_resources
		(id,session_id,kind,sequence_number,storage_key,content_type,size_bytes,checksum_sha256,metadata_json,created_at)
		SELECT item.id,?,item.kind,item.sequence_number,item.storage_key,item.content_type,item.size_bytes,
			item.checksum_sha256,item.metadata_json,?
		FROM unnest(?::text[],?::text[],?::bigint[],?::text[],?::text[],?::bigint[],?::text[],?::text[])
			AS item(id,kind,sequence_number,storage_key,content_type,size_bytes,checksum_sha256,metadata_json)`),
		sessionID, formatTime(now), ids, kinds, sequences, keys, types, sizes, checksums, metadata)
	return err
}

func (database *Database) FailPlaybackSession(ctx context.Context, sessionID string) error {
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET status='failed',updated_at=?
		WHERE id=? AND status IN ('pending','running')`), formatTime(time.Now().UTC()), sessionID)
	if err != nil {
		return fmt.Errorf("fail playback session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return ErrPlaybackSessionInvalid
	}
	return nil
}

// FailPlaybackSessionWithCode fails a pending or running session with a
// client-visible failure code (a short lowercase identifier), such as
// playback_restart_required.
func (database *Database) FailPlaybackSessionWithCode(ctx context.Context, sessionID, code string) error {
	if code == "" || len(code) > 40 {
		return ErrPlaybackSessionInvalid
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET status='failed',failure_code=?,
		updated_at=? WHERE id=? AND status IN ('pending','running')`), code, formatTime(time.Now().UTC()), sessionID)
	if err != nil {
		return fmt.Errorf("fail playback session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return ErrPlaybackSessionInvalid
	}
	return nil
}

// SetPlaybackSessionExecutor records the executor that actually serves a
// pending or running session, so the session row tells the truth after
// playback leaves a stalled GPU for software. Software has no device.
func (database *Database) SetPlaybackSessionExecutor(ctx context.Context, sessionID, executor string) error {
	if executor == "" || len(executor) > 40 {
		return ErrPlaybackSessionInvalid
	}
	device := "executor_device"
	if executor == "software" {
		device = "''"
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET executor=?,executor_device=`+
		device+`,updated_at=? WHERE id=? AND status IN ('pending','running')`), executor, formatTime(time.Now().UTC()), sessionID)
	if err != nil {
		return fmt.Errorf("record playback session executor: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return ErrPlaybackSessionInvalid
	}
	return nil
}

// SetPlaybackSessionSoftwarePlan records a running session's late software
// fallback: the software executor on no device, and the capped stream plan
// the fallback packages.
func (database *Database) SetPlaybackSessionSoftwarePlan(ctx context.Context, sessionID, streamPlanJSON string) error {
	if streamPlanJSON == "" || !json.Valid([]byte(streamPlanJSON)) {
		return ErrPlaybackSessionInvalid
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET executor='software',
		executor_device='',stream_plan_json=?,updated_at=? WHERE id=? AND status IN ('pending','running')`),
		streamPlanJSON, formatTime(time.Now().UTC()), sessionID)
	if err != nil {
		return fmt.Errorf("record playback session software plan: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return ErrPlaybackSessionInvalid
	}
	return nil
}

// SetPlaybackSessionStreamPlan records a running session's new plan on the same executor (a tone map for Main10).
func (database *Database) SetPlaybackSessionStreamPlan(ctx context.Context, sessionID, streamPlanJSON string) error {
	if streamPlanJSON == "" || !json.Valid([]byte(streamPlanJSON)) {
		return ErrPlaybackSessionInvalid
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET stream_plan_json=?,updated_at=?
		WHERE id=? AND status IN ('pending','running')`), streamPlanJSON, formatTime(time.Now().UTC()), sessionID)
	if err != nil {
		return fmt.Errorf("record playback session stream plan: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return ErrPlaybackSessionInvalid
	}
	return nil
}

// interruptedPlaybackSQL returns a session the server stopped packaging to the
// queue. One with published resources cannot be packaged again under the same
// names: its code tells the client to continue in a new session.
const interruptedPlaybackSQL = `(status,failure_code)=(SELECT CASE WHEN published THEN 'failed' ELSE 'pending' END,
	CASE WHEN published THEN 'playback_restart_required' ELSE '' END
	FROM (SELECT EXISTS(SELECT 1 FROM playback_resources WHERE session_id=playback_sessions.id) AS published) interrupted)`

func (database *Database) ResetPlaybackSession(ctx context.Context, sessionID string) error {
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET `+interruptedPlaybackSQL+`,updated_at=?
		WHERE id=? AND status='running'`), formatTime(time.Now().UTC()), sessionID)
	if err != nil {
		return fmt.Errorf("reset interrupted playback session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read interrupted playback reset result: %w", err)
	}
	if changed != 1 {
		return ErrPlaybackSessionInvalid
	}
	return nil
}

func (database *Database) RevokePlaybackSession(ctx context.Context, sessionID, ownerSubjectDigest string,
	allowAnyOwner bool) error {
	ownerClause := " AND owner_subject_digest=?"
	arguments := []any{formatTime(time.Now().UTC()), sessionID, ownerSubjectDigest}
	if allowAnyOwner {
		ownerClause = ""
		arguments = arguments[:2]
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET status='revoked',updated_at=?
		WHERE id=? AND status <> 'revoked'`+ownerClause), arguments...)
	if err != nil {
		return fmt.Errorf("revoke playback session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return ErrPlaybackSessionNotFound
	}
	return nil
}

func (database *Database) GetPlaybackResource(ctx context.Context, sessionID, resourceID, ownerSubjectDigest string,
	allowAnyOwner bool) (PlaybackResource, error) {
	ownerClause, ownerArgs, err := playbackOwnerClause(ownerSubjectDigest, allowAnyOwner)
	if err != nil {
		return PlaybackResource{}, err
	}
	var resource PlaybackResource
	var createdAt string
	query := `SELECT resource.id,resource.session_id,resource.kind,
		resource.sequence_number,resource.storage_key,resource.content_type,resource.size_bytes,
		resource.checksum_sha256,resource.metadata_json,resource.created_at FROM playback_resources resource
		JOIN playback_sessions session ON session.id=resource.session_id
		WHERE resource.id=? AND resource.session_id=? AND session.status IN ('running','ready') AND session.expires_at>?` + ownerClause
	args := []any{resourceID, sessionID, formatTime(time.Now().UTC())}
	args = append(args, ownerArgs...)
	err = database.sql.QueryRowContext(ctx, database.bind(query), args...).Scan(&resource.ID, &resource.SessionID, &resource.Kind,
		&resource.SequenceNumber, &resource.StorageKey, &resource.ContentType, &resource.SizeBytes,
		&resource.ChecksumSHA256, &resource.MetadataJSON, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaybackResource{}, ErrPlaybackSessionNotFound
	}
	if err != nil {
		return PlaybackResource{}, fmt.Errorf("get playback resource: %w", err)
	}
	resource.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return PlaybackResource{}, fmt.Errorf("parse playback resource creation: %w", err)
	}
	return resource, nil
}

func (database *Database) ListPlaybackResources(ctx context.Context, sessionID, ownerSubjectDigest string,
	allowAnyOwner bool) ([]PlaybackResource, error) {
	ownerClause, ownerArgs, err := playbackOwnerClause(ownerSubjectDigest, allowAnyOwner)
	if err != nil {
		return nil, err
	}
	query := `SELECT resource.id,resource.session_id,resource.kind,
		resource.sequence_number,resource.storage_key,resource.content_type,resource.size_bytes,
		resource.checksum_sha256,resource.metadata_json,resource.created_at FROM playback_resources resource
		JOIN playback_sessions session ON session.id=resource.session_id
		WHERE resource.session_id=? AND session.status IN ('running','ready') AND session.expires_at>?` + ownerClause + `
		ORDER BY resource.kind,resource.sequence_number,resource.id`
	args := []any{sessionID, formatTime(time.Now().UTC())}
	args = append(args, ownerArgs...)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list playback resources: %w", err)
	}
	defer rows.Close()
	resources := []PlaybackResource{}
	for rows.Next() {
		var resource PlaybackResource
		var createdAt string
		if err := rows.Scan(&resource.ID, &resource.SessionID, &resource.Kind, &resource.SequenceNumber,
			&resource.StorageKey, &resource.ContentType, &resource.SizeBytes, &resource.ChecksumSHA256,
			&resource.MetadataJSON, &createdAt); err != nil {
			return nil, fmt.Errorf("scan playback resource: %w", err)
		}
		resource.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, fmt.Errorf("parse playback resource creation: %w", err)
		}
		resources = append(resources, resource)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate playback resources: %w", err)
	}
	return resources, nil
}

func playbackOwnerClause(ownerSubjectDigest string, allowAnyOwner bool) (string, []any, error) {
	if allowAnyOwner {
		return "", nil, nil
	}
	if !validLowerHex(ownerSubjectDigest, 64) {
		return "", nil, ErrPlaybackSessionInvalid
	}
	return " AND session.owner_subject_digest=?", []any{ownerSubjectDigest}, nil
}

func (database *Database) RecoverPlaybackSessions(ctx context.Context, after string, limit int) ([]string, error) {
	if limit < 1 || limit > 500 {
		return nil, ErrPlaybackSessionInvalid
	}
	now := time.Now().UTC()
	if after == "" {
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET `+interruptedPlaybackSQL+`,updated_at=?
		WHERE status='running' AND expires_at>?`), formatTime(now), formatTime(now)); err != nil {
			return nil, fmt.Errorf("reset interrupted playback sessions: %w", err)
		}
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id FROM playback_sessions
		WHERE status='pending' AND expires_at>? AND id>? ORDER BY id LIMIT ?`), formatTime(now), after, limit)
	if err != nil {
		return nil, fmt.Errorf("list recoverable playback sessions: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan recoverable playback session: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recoverable playback sessions: %w", err)
	}
	return ids, nil
}

// ListRetiredPlaybackPackages returns unservable files only. Keep the rows until
// expiry for failure reporting. A failed session with no resources can be reclaimed
// by a worker, so its directory must stay out of the sweep.
func (database *Database) ListRetiredPlaybackPackages(ctx context.Context, before time.Time) ([]string, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id FROM playback_sessions s
 WHERE updated_at < ? AND (status='revoked' OR (status='failed' AND EXISTS
 (SELECT 1 FROM playback_resources r WHERE r.session_id=s.id)))`), formatTime(before.UTC()))
	if err != nil {
		return nil, fmt.Errorf("list retired playback packages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (database *Database) ListExpiredPlaybackSessions(ctx context.Context) ([]string, error) {
	now := formatTime(time.Now().UTC())
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id FROM playback_sessions
		WHERE expires_at<=? ORDER BY expires_at,id LIMIT 1000`), now)
	if err != nil {
		return nil, fmt.Errorf("list expired playback sessions: %w", err)
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan expired playback session: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate expired playback sessions: %w", err)
	}
	_ = rows.Close()
	return ids, nil
}

func (database *Database) DeleteExpiredPlaybackSession(ctx context.Context, id string) error {
	result, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM playback_sessions WHERE id=? AND expires_at<=?`),
		id, formatTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("delete expired playback session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted playback session: %w", err)
	}
	if changed > 1 {
		return ErrPlaybackSessionInvalid
	}
	return nil
}

func validPlaybackResourceKind(value string) bool {
	switch value {
	case "master", "media", "iframe_manifest", "init", "segment", "caption_manifest", "caption", "chapters",
		"artwork", "timed_action":
		return true
	default:
		return false
	}
}

func validPlaybackResourceMetadata(value string) bool {
	if value == "" {
		return true
	}
	if len(value) > 4096 || !json.Valid([]byte(value)) {
		return false
	}
	var object map[string]any
	return json.Unmarshal([]byte(value), &object) == nil
}

func normalizedPlaybackResourceMetadata(value string) string {
	if value == "" {
		return "{}"
	}
	return value
}

func validPlaybackStorageKey(value string) bool {
	cleaned := path.Clean(value)
	return value != "" && len(value) <= 512 && cleaned == value && cleaned != "." &&
		!strings.HasPrefix(cleaned, "/") && !strings.HasPrefix(cleaned, "../")
}

func validLowerHex(value string, size int) bool {
	if len(value) != size {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
