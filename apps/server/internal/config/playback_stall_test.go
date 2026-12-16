package config

import (
	"testing"
	"time"
)

// TestLoadPlaybackHardwareStallSettings covers the playback watchdog and
// software-fallback settings: their defaults, an override each, and the
// values Load refuses.
func TestLoadPlaybackHardwareStallSettings(t *testing.T) {
	configuration, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !configuration.PlaybackQuickSyncEarlyRetry || configuration.PlaybackFirstOutputDeadline != 10*time.Second || configuration.PlaybackStallWindow != 30*time.Second ||
		configuration.PlaybackSoftwareVRMaxWidth != 2880 || configuration.PlaybackSoftwarePreset != "superfast" ||
		configuration.PlaybackSoftwareThreads != 0 || !configuration.PlaybackVOD ||
		configuration.PlaybackPausedIdleTimeout != 10*time.Minute {
		t.Fatalf("playback stall defaults = %s, %s, %d, %q, %d", configuration.PlaybackFirstOutputDeadline,
			configuration.PlaybackStallWindow, configuration.PlaybackSoftwareVRMaxWidth,
			configuration.PlaybackSoftwarePreset, configuration.PlaybackSoftwareThreads)
	}
	t.Setenv("VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE", "45s")
	t.Setenv("VELVET_PLAYBACK_STALL_WINDOW", "1m")
	t.Setenv("VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH", "2048")
	t.Setenv("VELVET_PLAYBACK_SOFTWARE_PRESET", "ultrafast")
	t.Setenv("VELVET_PLAYBACK_SOFTWARE_THREADS", "12")
	t.Setenv("VELVET_PLAYBACK_VOD", "false")
	t.Setenv("VELVET_PLAYBACK_PAUSED_IDLE_TIMEOUT", "3m")
	configuration, err = Load()
	if err != nil || configuration.PlaybackQuickSyncEarlyRetry || configuration.PlaybackVOD || configuration.PlaybackFirstOutputDeadline != 45*time.Second ||
		configuration.PlaybackStallWindow != time.Minute || configuration.PlaybackSoftwareVRMaxWidth != 2048 ||
		configuration.PlaybackSoftwarePreset != "ultrafast" || configuration.PlaybackSoftwareThreads != 12 ||
		configuration.PlaybackPausedIdleTimeout != 3*time.Minute {
		t.Fatalf("playback stall overrides = %s, %s, %d, %q, %d, %v", configuration.PlaybackFirstOutputDeadline,
			configuration.PlaybackStallWindow, configuration.PlaybackSoftwareVRMaxWidth,
			configuration.PlaybackSoftwarePreset, configuration.PlaybackSoftwareThreads, err)
	}
	for _, setting := range []struct{ name, value string }{
		{"VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE", "4s"},
		{"VELVET_PLAYBACK_FIRST_OUTPUT_DEADLINE", "6m"},
		{"VELVET_PLAYBACK_STALL_WINDOW", "4s"},
		{"VELVET_PLAYBACK_STALL_WINDOW", "11m"},
		{"VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH", "959"},
		{"VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH", "8193"},
		{"VELVET_PLAYBACK_SOFTWARE_VR_MAX_WIDTH", "wide"},
		{"VELVET_PLAYBACK_SOFTWARE_PRESET", "placebo"},
		{"VELVET_PLAYBACK_SOFTWARE_THREADS", "-1"},
		{"VELVET_PLAYBACK_SOFTWARE_THREADS", "257"},
		{"VELVET_PLAYBACK_VOD", "sometimes"},
		{"VELVET_PLAYBACK_PAUSED_IDLE_TIMEOUT", "59s"},
		{"VELVET_PLAYBACK_PAUSED_IDLE_TIMEOUT", "3h"},
	} {
		t.Run(setting.name+"="+setting.value, func(t *testing.T) {
			t.Setenv(setting.name, setting.value)
			if _, err := Load(); err == nil {
				t.Fatalf("Load() accepted %s=%q", setting.name, setting.value)
			}
		})
	}
}
