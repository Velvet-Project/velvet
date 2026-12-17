import React from 'react';
import { t } from '@lingui/core/macro';

import ClipRow from './ClipRow';
import { useSceneClips } from '../platform/query/clipQueryOptions';
import type { Clip } from '../platform/velvet/clipsSdk';

interface SceneClipsProps {
  sceneId: string;
  /** Loops the clip's range in this page's player. */
  onPlay: (clip: Clip) => void;
}

/**
 * The scene's own clips, in the scene details: nothing at all until the person has
 * saved one for this scene. Play loops the clip in the player above.
 */
const SceneClips: React.FC<SceneClipsProps> = ({ sceneId, onPlay }) => {
  const { available, clips } = useSceneClips(sceneId);
  if (!available || clips.length === 0) return null;
  return (
    <section aria-labelledby="scene-clips-heading" className="space-y-2">
      <h3 id="scene-clips-heading" className="text-sm font-medium text-pearl-50">
        {t`Saved clips`}
      </h3>
      <ul className="divide-y divide-noir-800 overflow-hidden rounded-lg border border-noir-800">
        {clips.map((clip) => (
          <ClipRow key={clip.id} clip={clip} onOpen={onPlay} />
        ))}
      </ul>
    </section>
  );
};

export default SceneClips;
