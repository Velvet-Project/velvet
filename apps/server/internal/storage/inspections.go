package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type InspectionStatus string

const (
	InspectionPending               InspectionStatus = "pending"
	InspectionRunning               InspectionStatus = "running"
	InspectionCompleted             InspectionStatus = "completed"
	InspectionFailed                InspectionStatus = "failed"
	AutomaticInspectionAttemptLimit int64            = 3
)

var ErrInspectionNotFound = errors.New("media inspection not found")

// VideoColour is a video stream's color primaries, transfer, matrix and
// range in FFprobe's names; an empty field is unknown.
type VideoColour struct {
	Primaries, Transfer, Matrix, Range string
}

type AudioStream struct {
	Codec string `json:"codec"`
	// Bitrate is the stream's bitrate in bits per second; zero is unknown.
	Bitrate       int64  `json:"bitrate,omitempty"`
	Channels      int64  `json:"channels"`
	ChannelLayout string `json:"channelLayout"`
	Language      string `json:"language"`
	// Title and Default (the default disposition) are empty in inspections
	// stored before they were read.
	Title   string `json:"title,omitempty"`
	Default bool   `json:"default,omitempty"`
}

type MediaInspection struct {
	Status                   InspectionStatus
	AttemptCount             int64
	Container                string
	DurationMS               int64
	VideoCodec               string
	SubtitleCodec            string
	HDRFormat                string
	BitDepth                 int64
	Width                    int64
	Height                   int64
	FrameRate                string
	Audio                    []AudioStream
	Projection               string
	StereoMode               string
	HardwareAccelerationUsed bool
	ErrorCode                string
	ErrorMessage             string
	StartedAt                *time.Time
	InspectedAt              *time.Time
}

type InspectionWork struct {
	BlobID    string
	Locations []InspectionLocation
	// Deferrals counts the inspection's consecutive deferrals because its
	// mount was not answering.
	Deferrals int
}

// InspectionDeferral returns a running inspection to pending until Until
// without using an attempt. Counted ones (its mount not answering) add to
// the inspection's consecutive deferrals; a completed inspection resets them.
type InspectionDeferral struct {
	Code    string
	Message string
	Until   time.Time
	Counted bool
}

type InspectionLocation struct {
	SourceRoot        string
	RelativePath      string
	ArchiveMemberPath string
	// Size and ModifiedAt are what the scan recorded for the file it hashed;
	// zero values mean unknown.
	Size       int64
	ModifiedAt time.Time
}

type InspectionResult struct {
	BlobID        string
	Container     string
	DurationMS    int64
	VideoCodec    string
	SubtitleCodec string
	HDRFormat     string
	BitDepth      int64
	Width         int64
	Height        int64
	Bitrate       int64
	FrameRate     string
	// NominalFrameRate is FFprobe's r_frame_rate; FrameRate is the average.
	NominalFrameRate string
	VideoProfile     string
	VideoLevel       string
	// ChromaSubsampling is "420", "422", "444" or "400"; empty when unknown.
	ChromaSubsampling string
	// Color is the first video stream's FFprobe color properties.
	Colour VideoColour
	// Dolby Vision configuration (profile, level, base-layer compatibility
	// id); -1 when absent. Zero values from older callers read as absent.
	DolbyVisionProfile, DolbyVisionLevel, DolbyVisionCompatibility int64
	Audio                                                          []AudioStream
	Projection                                                     string
	StereoMode                                                     string
}

// BlobAudioStreams returns the audio streams of a blob's completed
// inspection; known is false when the blob has no completed inspection.
func (database *Database) BlobAudioStreams(ctx context.Context, blobID string) ([]AudioStream, bool, error) {
	var audioJSON string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT audio_streams_json FROM media_inspections
		WHERE blob_id = ? AND status = ?`), blobID, InspectionCompleted).Scan(&audioJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read inspected audio streams: %w", err)
	}
	var streams []AudioStream
	if err := json.Unmarshal([]byte(audioJSON), &streams); err != nil {
		return nil, false, nil
	}
	return streams, true, nil
}

// InterruptedInspectionRefunds is how many times in a row an inspection
// interrupted by a restart gets its attempt back; past it (a file that
// brings the server down, say) the attempt is spent as usual. Each reset is
// counted in deferral_count, which a completed inspection clears.
const InterruptedInspectionRefunds = 10

// ResetInterruptedInspections returns the inspections a stopped server left
// running to pending, giving back the attempt each claim used, up to
// InterruptedInspectionRefunds in a row. Past that, one whose attempts are
// spent fails as interrupted, so a file that brings the server down stops
// being tried.
func (database *Database) ResetInterruptedInspections(ctx context.Context) error {
	exhausted := `COALESCE(deferral_count, 0) >= ? AND attempt_count >= ?`
	now := formatTime(time.Now().UTC())
	_, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET
		status = CASE WHEN `+exhausted+` THEN ? ELSE ? END,
		error_code = CASE WHEN `+exhausted+` THEN ? ELSE error_code END,
		error_message = CASE WHEN `+exhausted+` THEN ? ELSE error_message END,
		inspected_at = CASE WHEN `+exhausted+` THEN ? ELSE inspected_at END,
		attempt_count = CASE WHEN COALESCE(deferral_count, 0) < ? AND attempt_count > 0
			THEN attempt_count - 1 ELSE attempt_count END,
		deferral_count = COALESCE(deferral_count, 0) + 1,
		started_at = NULL, updated_at = ? WHERE status = ?`),
		InterruptedInspectionRefunds, AutomaticInspectionAttemptLimit, InspectionFailed, InspectionPending,
		InterruptedInspectionRefunds, AutomaticInspectionAttemptLimit, "interrupted",
		InterruptedInspectionRefunds, AutomaticInspectionAttemptLimit,
		"The inspection was interrupted by a server stop too many times in a row.",
		InterruptedInspectionRefunds, AutomaticInspectionAttemptLimit, now,
		InterruptedInspectionRefunds, now, InspectionRunning)
	if err != nil {
		return fmt.Errorf("reset interrupted media inspections: %w", err)
	}
	// A pending row whose attempts are spent is never claimed: fail it, so it
	// shows and an operator retry can requeue it.
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET status = ?,
		error_code = ?, error_message = ?, inspected_at = ?, updated_at = ?
		WHERE status = ? AND attempt_count >= ?`), InspectionFailed, "attempts_exhausted",
		"The inspection used all of its attempts.", now, now, InspectionPending,
		AutomaticInspectionAttemptLimit); err != nil {
		return fmt.Errorf("fail exhausted media inspections: %w", err)
	}
	return nil
}

func (database *Database) ClaimPendingInspection(ctx context.Context) (InspectionWork, error) {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return InspectionWork{}, fmt.Errorf("begin media inspection claim: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()

	var work InspectionWork
	err = transaction.QueryRowContext(ctx, database.bind(`SELECT mi.blob_id, COALESCE(mi.deferral_count, 0)
		FROM media_inspections mi WHERE mi.status = ? AND mi.attempt_count < ?
		AND (mi.retry_after IS NULL OR mi.retry_after <= ?) AND EXISTS (
			SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id = fl.source_id
			WHERE fl.blob_id = mi.blob_id AND fl.available = ? AND ls.enabled = TRUE
			AND (ls.kind = ? OR (ls.kind = ? AND ls.system_managed=TRUE)))
		ORDER BY mi.created_at, mi.blob_id LIMIT 1`), InspectionPending, AutomaticInspectionAttemptLimit,
		formatHoldTime(time.Now()), true,
		LibrarySourceKindFilesystem, LibrarySourceKindObjectStore).Scan(&work.BlobID, &work.Deferrals)
	if errors.Is(err, sql.ErrNoRows) {
		return InspectionWork{}, ErrInspectionNotFound
	}
	if err != nil {
		return InspectionWork{}, fmt.Errorf("find pending media inspection: %w", err)
	}
	now := time.Now().UTC()
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE media_inspections SET status = ?,
		attempt_count = attempt_count + 1, started_at = ?, error_code = NULL, error_message = NULL,
		updated_at = ? WHERE blob_id = ? AND status = ?`), InspectionRunning, formatTime(now),
		formatTime(now), work.BlobID, InspectionPending)
	if err != nil {
		return InspectionWork{}, fmt.Errorf("claim media inspection: %w", err)
	}
	if err := requireChangedInspection(result); err != nil {
		return InspectionWork{}, err
	}
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT ls.locator, fl.relative_path
		FROM file_locations fl JOIN library_sources ls ON ls.id = fl.source_id
		WHERE fl.blob_id = ? AND fl.available = ? AND ls.enabled = TRUE
		AND (ls.kind = ? OR (ls.kind = ? AND ls.system_managed=TRUE))
		ORDER BY fl.source_id, fl.relative_path`), work.BlobID, true, LibrarySourceKindFilesystem, LibrarySourceKindObjectStore)
	if err != nil {
		return InspectionWork{}, fmt.Errorf("list media inspection locations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var location InspectionLocation
		if err := rows.Scan(&location.SourceRoot, &location.RelativePath); err != nil {
			return InspectionWork{}, fmt.Errorf("scan media inspection location: %w", err)
		}
		work.Locations = append(work.Locations, location)
	}
	if err := rows.Err(); err != nil {
		return InspectionWork{}, fmt.Errorf("iterate media inspection locations: %w", err)
	}
	if err := rows.Close(); err != nil {
		return InspectionWork{}, fmt.Errorf("close media inspection locations: %w", err)
	}
	if len(work.Locations) == 0 {
		return InspectionWork{}, ErrInspectionNotFound
	}
	if err := transaction.Commit(); err != nil {
		return InspectionWork{}, fmt.Errorf("commit media inspection claim: %w", err)
	}
	return work, nil
}

func (database *Database) CompleteInspection(ctx context.Context, inspection InspectionResult) error {
	audioJSON, err := json.Marshal(inspection.Audio)
	if err != nil {
		return fmt.Errorf("encode inspected audio streams: %w", err)
	}
	now := time.Now().UTC()
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin completed media inspection: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE media_inspections SET status = ?,
		container = ?, duration_ms = ?, video_codec = ?, width = ?, height = ?, frame_rate = ?,
		nominal_frame_rate = ?, video_profile = ?, video_level = ?, dv_profile = ?, dv_level = ?, dv_compatibility = ?, chroma_subsampling = ?,
		color_primaries = ?, color_transfer = ?, color_matrix = ?, color_range = ?,
		audio_streams_json = ?, projection = ?, stereo_mode = ?, subtitle_codec = ?, hdr_format = ?, bit_depth = ?, hardware_acceleration_used = ?,
		error_code = NULL, error_message = NULL, deferral_count = NULL, inspected_at = ?, updated_at = ?
		WHERE blob_id = ? AND status = ?`), InspectionCompleted, nullableString(inspection.Container),
		inspection.DurationMS, nullableString(inspection.VideoCodec), inspection.Width, inspection.Height,
		nullableString(inspection.FrameRate), nullableString(inspection.NominalFrameRate), boundedText(inspection.VideoProfile, 80),
		boundedText(inspection.VideoLevel, 40), dolbyVisionValue(inspection, inspection.DolbyVisionProfile),
		dolbyVisionValue(inspection, inspection.DolbyVisionLevel),
		dolbyVisionValue(inspection, inspection.DolbyVisionCompatibility), boundedText(inspection.ChromaSubsampling, 8),
		boundedText(inspection.Colour.Primaries, 24), boundedText(inspection.Colour.Transfer, 24),
		boundedText(inspection.Colour.Matrix, 24), boundedText(inspection.Colour.Range, 24),
		string(audioJSON), nullableString(inspection.Projection),
		nullableString(inspection.StereoMode), inspection.SubtitleCodec, inspection.HDRFormat, inspection.BitDepth,
		false, formatTime(now), formatTime(now), inspection.BlobID,
		InspectionRunning)
	if err != nil {
		return fmt.Errorf("complete media inspection: %w", err)
	}
	if err := requireChangedInspection(result); err != nil {
		return err
	}
	if err := database.reconcileInspectedBlob(ctx, transaction, inspection, "", true); err != nil {
		return fmt.Errorf("reconcile completed inspection into catalog: %w", err)
	}
	if err := database.enqueueCatalogChangedTx(ctx, transaction, "catalog.inspection", json.RawMessage(`{"operation":"complete"}`)); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit completed media inspection: %w", err)
	}
	return nil
}

// ReleaseDeferredInspections makes the pending inspections last deferred
// with code claimable at once, as when FFprobe is found again.
// It reports how many it released.
func (database *Database) ReleaseDeferredInspections(ctx context.Context, code string) (int64, error) {
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET retry_after = NULL,
		updated_at = ? WHERE status = ? AND error_code = ? AND retry_after IS NOT NULL`),
		formatTime(time.Now().UTC()), InspectionPending, code)
	if err != nil {
		return 0, fmt.Errorf("release deferred media inspections: %w", err)
	}
	return result.RowsAffected()
}

func (database *Database) FailInspection(ctx context.Context, blobID, code, message string) error {
	now := time.Now().UTC()
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET
		status = CASE WHEN attempt_count < ? THEN ? ELSE ? END,
		error_code = ?, error_message = ?, started_at = NULL,
		inspected_at = CASE WHEN attempt_count < ? THEN NULL ELSE ? END, updated_at = ?
		WHERE blob_id = ? AND status = ?`), AutomaticInspectionAttemptLimit, InspectionPending,
		InspectionFailed, code, message, AutomaticInspectionAttemptLimit, formatTime(now), formatTime(now),
		blobID, InspectionRunning)
	if err != nil {
		return fmt.Errorf("fail media inspection: %w", err)
	}
	return requireChangedInspection(result)
}

// DeferInspection returns a running inspection to pending, claimable again
// from deferral.Until, giving back the attempt its claim used: its file could
// not be read for a reason that says nothing about the file, such as its
// mount not answering.
func (database *Database) DeferInspection(ctx context.Context, blobID string, deferral InspectionDeferral) error {
	counted := 0
	if deferral.Counted {
		counted = 1
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET
		status = ?, attempt_count = CASE WHEN attempt_count > 0 THEN attempt_count - 1 ELSE 0 END,
		deferral_count = COALESCE(deferral_count, 0) + ?,
		retry_after = ?, started_at = NULL, error_code = ?, error_message = ?, updated_at = ?
		WHERE blob_id = ? AND status = ?`), InspectionPending, counted, formatHoldTime(deferral.Until),
		deferral.Code, deferral.Message, formatTime(time.Now().UTC()), blobID, InspectionRunning)
	if err != nil {
		return fmt.Errorf("defer media inspection: %w", err)
	}
	return requireChangedInspection(result)
}

func requireChangedInspection(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read changed media inspection count: %w", err)
	}
	if affected == 0 {
		return ErrInspectionNotFound
	}
	return nil
}

// dolbyVisionValue stores a Dolby Vision field only for a Dolby Vision
// stream; anything else is -1 (absent).
func dolbyVisionValue(inspection InspectionResult, value int64) int64 {
	if inspection.HDRFormat != "dolby_vision" || value < 0 || value > 20 {
		return -1
	}
	return value
}

// boundedText keeps an optional descriptive probe value within its column.
func boundedText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) > limit {
		return ""
	}
	return value
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
