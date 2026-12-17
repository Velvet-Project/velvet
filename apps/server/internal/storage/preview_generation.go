package storage

import (
	"context"
	"fmt"
	"time"
)

// Preview generation policy. Hover previews (preview,
// preview_stereo) and scrubbers (sprite, with the seek manifest written from
// it) are made on demand: a scene a viewer has on screen or opens asks for
// them (PrioritizeSceneScrubbers marks their queued jobs) and those jobs run
// as soon as their lane has room, on the GPU when a device is available. The
// background walk still queues one for every rendition, and the policy says
// how much of that backlog runs on its own:
//
//   - background: all of it, as fast as the lanes allow (the behavior before
//     the policy existed);
//   - trickle (the default): at most TricklePerHour starts an hour of each
//     asset type, in software unless BackgroundGPU is set;
//   - on_demand_only: none of it; it stays queued for a viewer to ask for.
//
// A job the policy holds is never deleted or failed: it stays queued with
// its age, so switching back to background runs it in its normal order.
// Perceptual fingerprints, covers, thumbnails and every other asset are not
// affected, nor is what a person's playback or explicit request queues.
type PreviewGenerationMode string

const (
	PreviewGenerationBackground   PreviewGenerationMode = "background"
	PreviewGenerationTrickle      PreviewGenerationMode = "trickle"
	PreviewGenerationOnDemandOnly PreviewGenerationMode = "on_demand_only"
)

const (
	// DefaultPreviewTricklePerHour is the trickle's default: 6 background
	// starts an hour of each asset type, 144 a day, under a tenth of the
	// roughly 1,800 sprites a day the backlog ran at before.
	DefaultPreviewTricklePerHour = 6
	// MaxPreviewTricklePerHour bounds the configurable trickle (one start
	// every 6 seconds).
	MaxPreviewTricklePerHour = 600
)

// PreviewGenerationPolicy is the stored policy. A policy document without one
// reads as the default: trickle, DefaultPreviewTricklePerHour, no GPU.
type PreviewGenerationPolicy struct {
	Mode PreviewGenerationMode `json:"mode"`
	// TricklePerHour is the trickle's starts an hour of each asset type; 0
	// reads as DefaultPreviewTricklePerHour.
	TricklePerHour int `json:"tricklePerHour,omitempty"`
	// BackgroundGPU lets the trickle decode on a GPU. Off, it decodes in
	// software only.
	BackgroundGPU bool `json:"backgroundGPU,omitempty"`
}

// DefaultPreviewGeneration is the policy of an installation that never set one.
func DefaultPreviewGeneration() PreviewGenerationPolicy {
	return PreviewGenerationPolicy{Mode: PreviewGenerationTrickle, TricklePerHour: DefaultPreviewTricklePerHour}
}

// ValidPreviewTricklePerHour reports whether perHour is a configurable rate.
func ValidPreviewTricklePerHour(perHour int) bool {
	return perHour >= 1 && perHour <= MaxPreviewTricklePerHour
}

// Valid reports whether the policy can be stored.
func (policy PreviewGenerationPolicy) Valid() bool {
	switch policy.Mode {
	case PreviewGenerationBackground, PreviewGenerationTrickle, PreviewGenerationOnDemandOnly:
	default:
		return false
	}
	return policy.TricklePerHour == 0 || ValidPreviewTricklePerHour(policy.TricklePerHour)
}

// Effective is the policy with its defaults filled in.
func (policy PreviewGenerationPolicy) Effective() PreviewGenerationPolicy {
	if policy.TricklePerHour == 0 {
		policy.TricklePerHour = DefaultPreviewTricklePerHour
	}
	return policy
}

// PreviewGenerationPolicy is the stored preview generation policy, or the
// default when none is stored.
func (policy ProcessingPolicy) PreviewGenerationPolicy() PreviewGenerationPolicy {
	if policy.PreviewGeneration == nil {
		return DefaultPreviewGeneration()
	}
	return policy.PreviewGeneration.Effective()
}

// PreviewGenerationAssetTypes are the asset types the policy governs. The
// seek manifest (vtt) is not one: it is written from its finished sprite
// without decoding the video, and follows the sprite.
var PreviewGenerationAssetTypes = []SeekAssetKind{SeekAssetPreview, SeekAssetStereoPreview, SeekAssetSprite}

// PreviewGenerationAssetType reports whether assetType is governed by the
// policy.
func PreviewGenerationAssetType(assetType string) bool {
	for _, kind := range PreviewGenerationAssetTypes {
		if string(kind) == assetType {
			return true
		}
	}
	return false
}

// PreviewGenerationBacklog counts the background jobs the policy governs
// that are queued, by asset type: what the walk queued and no viewer has
// asked for. Jobs a viewer asked for (marked) and jobs a person's playback or
// explicit request queued are not counted.
type PreviewGenerationBacklog struct {
	Previews           int64
	StereoPreviews     int64
	Sprites            int64
	OldestDueAt        string
	LastAssetSuccessAt string
}

// CountPreviewGenerationBacklog counts the policy's backlog. It reads the
// active-asset partial index, so its cost grows with the queued work, not
// the library.
func (database *Database) CountPreviewGenerationBacklog(ctx context.Context) (PreviewGenerationBacklog, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT assets.asset_type,COUNT(*), COALESCE(MIN(jobs.created_at) FILTER (WHERE jobs.claim_not_before_unix_nano<=?),'')
		FROM generated_assets assets JOIN operational_jobs jobs ON jobs.id=assets.job_id
		WHERE assets.status='pending' AND assets.asset_type IN ('preview','preview_stereo','sprite')
		AND jobs.job_type=? AND jobs.status=? AND jobs.request_json NOT LIKE ?
		AND NOT EXISTS (SELECT 1 FROM generated_asset_view_priorities priority
			WHERE priority.job_id=jobs.id AND priority.requested_unix_nano>=?)
		GROUP BY assets.asset_type`), time.Now().UnixNano(), JobTypeGeneratedAsset, JobQueued, likeFragment(interactiveRequestFragment),
		time.Now().Add(-scrubberPriorityExpiry).UnixNano())
	if err != nil {
		return PreviewGenerationBacklog{}, fmt.Errorf("count preview generation backlog: %w", err)
	}
	defer rows.Close()
	var backlog PreviewGenerationBacklog
	for rows.Next() {
		var assetType string
		var count int64
		var oldest string
		if err := rows.Scan(&assetType, &count, &oldest); err != nil {
			return PreviewGenerationBacklog{}, fmt.Errorf("count preview generation backlog: %w", err)
		}
		if oldest != "" && (backlog.OldestDueAt == "" || oldest < backlog.OldestDueAt) {
			backlog.OldestDueAt = oldest
		}
		switch SeekAssetKind(assetType) {
		case SeekAssetPreview:
			backlog.Previews = count
		case SeekAssetStereoPreview:
			backlog.StereoPreviews = count
		case SeekAssetSprite:
			backlog.Sprites = count
		}
	}
	if err := rows.Err(); err != nil {
		return PreviewGenerationBacklog{}, fmt.Errorf("count preview generation backlog: %w", err)
	}
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MAX(completed_at),'') FROM operational_jobs WHERE completed_at>=? AND job_type=? AND status=?`), formatTime(time.Now().UTC().Add(-24*time.Hour)), JobTypeGeneratedAsset, JobSucceeded).Scan(&backlog.LastAssetSuccessAt); err != nil {
		return PreviewGenerationBacklog{}, fmt.Errorf("read last generated asset success: %w", err)
	}
	return backlog, nil
}

// GeneratedAssetJobPriority is what the preview generation policy reads of a
// job about to take a worker.
type GeneratedAssetJobPriority struct {
	// Marked: a viewer's scene cards or an opened scene asked for the job (a
	// mark that has not expired). Such a job is on-demand work the policy
	// never holds.
	Marked bool
	// GPUExcluded: the job's source file is kept off the GPU
	// (gpu_file_quarantine, any decision but allow_gpu), so the job runs in
	// software however it was asked for.
	GPUExcluded bool
}

// GeneratedAssetJobViewPriority reads jobID's view priority mark and whether
// its source file is kept off the GPU.
func (database *Database) GeneratedAssetJobViewPriority(ctx context.Context, jobID string) (GeneratedAssetJobPriority, error) {
	var priority GeneratedAssetJobPriority
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT
		EXISTS (SELECT 1 FROM generated_asset_view_priorities WHERE job_id=? AND requested_unix_nano>=?),
		EXISTS (SELECT 1 FROM generated_assets asset JOIN gpu_file_quarantine quarantine
			ON quarantine.blob_id=asset.blob_id AND quarantine.decision<>'allow_gpu' WHERE asset.job_id=?)`),
		jobID, time.Now().Add(-scrubberPriorityExpiry).UnixNano(), jobID).Scan(&priority.Marked, &priority.GPUExcluded)
	if err != nil {
		return GeneratedAssetJobPriority{}, fmt.Errorf("read view priority: %w", err)
	}
	return priority, nil
}
