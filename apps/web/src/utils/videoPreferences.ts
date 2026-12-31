/**
 * Video player preferences storage
 * Persists user preferences like mute state across sessions
 */

import type { MediaStorage } from '@vidstack/react';

const VIDEO_PREFERENCES_STORAGE_KEY = 'stash_video_preferences';

interface VideoPreferences {
  userHasUnmuted: boolean; // Has the user manually unmuted at least once?
  volume?: number; // Last user-selected volume, normalized from 0 to 1.
  timestamp: number; // When was this preference set?
}

const DEFAULT_VIDEO_VOLUME = 1;

const normalizeVolumePreference = (volume: unknown): number | undefined => {
  if (typeof volume !== 'number' || !Number.isFinite(volume)) {
    return undefined;
  }

  return volume >= 0 && volume <= 1 ? volume : undefined;
};

/**
 * Get the current video preferences from localStorage
 */
export function getVideoPreferences(): VideoPreferences {
  try {
    const stored = localStorage.getItem(VIDEO_PREFERENCES_STORAGE_KEY);
    if (stored) {
      const prefs = JSON.parse(stored);
      return {
        userHasUnmuted: prefs.userHasUnmuted || false,
        volume: normalizeVolumePreference(prefs.volume),
        timestamp: prefs.timestamp || Date.now(),
      };
    }
  } catch (error) {
    console.error('Failed to read video preferences:', error);
  }

  // Default preferences
  return {
    userHasUnmuted: false,
    timestamp: Date.now(),
  };
}

/**
 * Save video preferences to localStorage
 */
export function saveVideoPreferences(prefs: Partial<VideoPreferences>): void {
  try {
    const currentPreferences = getVideoPreferences();
    const updated = {
      ...currentPreferences,
      ...prefs,
      timestamp: Date.now(),
    };
    localStorage.setItem(VIDEO_PREFERENCES_STORAGE_KEY, JSON.stringify(updated));
  } catch (error) {
    console.error('Failed to save video preferences:', error);
  }
}

export function getPreferredVideoVolume(): number {
  return getVideoPreferences().volume ?? DEFAULT_VIDEO_VOLUME;
}

export function savePreferredVideoVolume(volume: number): void {
  const normalizedVolume = normalizeVolumePreference(volume);

  saveVideoPreferences({
    volume: normalizedVolume ?? DEFAULT_VIDEO_VOLUME,
    userHasUnmuted: volume > 0,
  });
}

export function applyPreferredVideoVolume(video: HTMLVideoElement): void {
  video.volume = getPreferredVideoVolume();
  // Before autoplay can be heard; Vidstack asks only at canplay.
  if (viewerChoice.muted) video.muted = true;
}

/** The viewer's mute stays for every source and scene until they change it or the page reloads. */
export const viewerChoice = { muted: false };

const nothing = async () => null;
/**
 * Vidstack asks this for each new source; without it, it turns the sound on and the speed to 1.
 * The speed lasts for one play.
 */
export const playerStorage = (speed: { current: number }): MediaStorage => ({
  getVolume: async () => getPreferredVideoVolume(),
  getMuted: async () => viewerChoice.muted,
  getPlaybackRate: async () => speed.current,
  // Not called while a source loads, when the browser itself sets the speed to 1.
  setPlaybackRate: async (rate) => void (speed.current = rate),
  getTime: nothing,
  // No setLang: with one, Vidstack shows subtitles the viewer turned off again.
  getLang: nothing,
  getCaptions: nothing,
  getVideoQuality: nothing,
  getAudioGain: nothing,
});

/**
 * Mark that the user has manually unmuted a video
 * This will cause future videos to start unmuted
 */
export function recordUserUnmuted(): void {
  saveVideoPreferences({ userHasUnmuted: true });
}

/**
 * Check if the user has previously unmuted videos
 * Used to determine initial muted state
 */
export function hasUserUnmuted(): boolean {
  const prefs = getVideoPreferences();
  return prefs.userHasUnmuted;
}

/**
 * Reset video preferences (for testing/debugging)
 */
export function resetVideoPreferences(): void {
  try {
    localStorage.removeItem(VIDEO_PREFERENCES_STORAGE_KEY);
  } catch (error) {
    console.error('Failed to reset video preferences:', error);
  }
}
