import { useSyncExternalStore } from 'react';

/**
 * The audio stream the viewer picked per scene, for this page session only: never persisted, so a
 * reload plays each scene's first stream again. Every player of the scene (page, mini, VR) asks
 * for the same stream.
 */
const chosen = new Map<string, number>();
const listeners = new Set<() => void>();

export function chosenAudioStream(sceneId: string | undefined): number | undefined {
  return sceneId ? chosen.get(sceneId) : undefined;
}

export function chooseAudioStream(sceneId: string, index: number): void {
  if (!Number.isInteger(index) || index < 0 || chosen.get(sceneId) === index) return;
  if (index === 0) chosen.delete(sceneId);
  else chosen.set(sceneId, index);
  for (const listener of listeners) listener();
}

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

/** The scene's picked audio stream; undefined is the file's first. */
export function useChosenAudioStream(sceneId: string | undefined): number | undefined {
  return useSyncExternalStore(subscribe, () => chosenAudioStream(sceneId));
}

/** Forgets every choice (tests). */
export function resetAudioStreamChoices(): void {
  chosen.clear();
}
