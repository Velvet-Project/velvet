package config

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// Playback hardware-stall settings. A wedged GPU never fails a
// transcode, it just never answers, so playback bounds a hardware transcode
// itself and continues in software.
const (
	// DefaultPlaybackFirstOutputDeadline is how long a hardware playback
	// transcode may run, from FFmpeg's start, before its first media segment
	// (VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE). Ten seconds allows several
	// two-second segment intervals for source seeking and encoder startup.
	DefaultPlaybackFirstOutputDeadline = 10 * time.Second
	// DefaultPlaybackStallWindow is how long a hardware playback transcode
	// may go without a new segment while a viewer waits at its live edge
	// (VELVET_PLAYBACK_STALL_WINDOW).
	DefaultPlaybackStallWindow = 30 * time.Second
	// DefaultPlaybackSoftwareVRMaxWidth caps the longer edge of a software
	// VR playback transcode (VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH): 2880 is
	// a 2880x1440 side-by-side 180 frame, which a CPU can decode and encode
	// in real time where a 4096-wide one from an 8K source may not be.
	DefaultPlaybackSoftwareVRMaxWidth = 2880
	// DefaultPlaybackSoftwarePreset is the x264 preset of a software
	// playback transcode (VELVET_PLAYBACK_SOFTWARE_PRESET).
	DefaultPlaybackSoftwarePreset = "superfast"
	// DefaultPlaybackPausedIdleTimeout is how long an on-demand run paused
	// ahead of its viewers waits without any request from them before it ends
	// (VELVET_PLAYBACK_PAUSED_IDLE_TIMEOUT): well past a viewer's pause or seek.
	DefaultPlaybackPausedIdleTimeout = 10 * time.Minute

	minPlaybackFirstOutputDeadline = 5 * time.Second
	maxPlaybackFirstOutputDeadline = 5 * time.Minute
	minPlaybackStallWindow         = 5 * time.Second
	maxPlaybackStallWindow         = 10 * time.Minute
	minPlaybackSoftwareVRMaxWidth  = 960
	maxPlaybackSoftwareVRMaxWidth  = 8192
	maxPlaybackSoftwareThreads     = 256
	minPlaybackPausedIdleTimeout   = time.Minute
	maxPlaybackPausedIdleTimeout   = 2 * time.Hour
)

// PlaybackSoftwarePresets are the x264 presets a software playback
// transcode may use: none slower than fast keeps up with live HLS.
var PlaybackSoftwarePresets = []string{"ultrafast", "superfast", "veryfast", "faster", "fast"}

// loadPlaybackStall reads the playback hardware-stall settings into config.
func (config *Config) loadPlaybackStall() error {
	var err error
	if config.PlaybackFirstOutputDeadline, err = durationFromEnv("VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE",
		DefaultPlaybackFirstOutputDeadline); err != nil {
		return err
	}
	_, explicitDeadline := os.LookupEnv("VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE")
	config.PlaybackQuickSyncEarlyRetry = !explicitDeadline
	if config.PlaybackStallWindow, err = durationFromEnv("VELVET_PLAYBACK_STALL_WINDOW",
		DefaultPlaybackStallWindow); err != nil {
		return err
	}
	if config.PlaybackSoftwareVRMaxWidth, err = intFromEnv("VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH",
		DefaultPlaybackSoftwareVRMaxWidth); err != nil {
		return err
	}
	config.PlaybackSoftwarePreset = strings.ToLower(stringFromEnv("VELVET_PLAYBACK_SOFTWARE_PRESET",
		DefaultPlaybackSoftwarePreset))
	if config.PlaybackSoftwareThreads, err = intFromEnv("VELVET_PLAYBACK_SOFTWARE_THREADS", 0); err != nil {
		return err
	}
	if config.PlaybackVOD, err = boolFromEnv("VELVET_PLAYBACK_VOD", true); err != nil {
		return err
	}
	if config.PlaybackPausedIdleTimeout, err = durationFromEnv("VELVET_PLAYBACK_PAUSED_IDLE_TIMEOUT",
		DefaultPlaybackPausedIdleTimeout); err != nil {
		return err
	}
	return nil
}

// validatePlaybackStall checks the playback hardware-stall settings. Zero
// values (a Config built in code) are the defaults.
func (config Config) validatePlaybackStall() error {
	if deadline := config.PlaybackFirstOutputDeadline; deadline != 0 &&
		(deadline < minPlaybackFirstOutputDeadline || deadline > maxPlaybackFirstOutputDeadline) {
		return fmt.Errorf("VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE must be between %s and %s",
			minPlaybackFirstOutputDeadline, maxPlaybackFirstOutputDeadline)
	}
	if window := config.PlaybackStallWindow; window != 0 &&
		(window < minPlaybackStallWindow || window > maxPlaybackStallWindow) {
		return fmt.Errorf("VELVET_PLAYBACK_STALL_WINDOW must be between %s and %s",
			minPlaybackStallWindow, maxPlaybackStallWindow)
	}
	if width := config.PlaybackSoftwareVRMaxWidth; width != 0 &&
		(width < minPlaybackSoftwareVRMaxWidth || width > maxPlaybackSoftwareVRMaxWidth) {
		return fmt.Errorf("VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH must be between %d and %d",
			minPlaybackSoftwareVRMaxWidth, maxPlaybackSoftwareVRMaxWidth)
	}
	if preset := config.PlaybackSoftwarePreset; preset != "" && !slices.Contains(PlaybackSoftwarePresets, preset) {
		return fmt.Errorf("VELVET_PLAYBACK_SOFTWARE_PRESET must be one of %s", strings.Join(PlaybackSoftwarePresets, ", "))
	}
	if threads := config.PlaybackSoftwareThreads; threads < 0 || threads > maxPlaybackSoftwareThreads {
		return fmt.Errorf("VELVET_PLAYBACK_SOFTWARE_THREADS must be between 0 (every CPU the server may use) and %d",
			maxPlaybackSoftwareThreads)
	}
	if idle := config.PlaybackPausedIdleTimeout; idle != 0 &&
		(idle < minPlaybackPausedIdleTimeout || idle > maxPlaybackPausedIdleTimeout) {
		return fmt.Errorf("VELVET_PLAYBACK_PAUSED_IDLE_TIMEOUT must be between %s and %s",
			minPlaybackPausedIdleTimeout, maxPlaybackPausedIdleTimeout)
	}
	return nil
}
