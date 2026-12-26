import { useState, type ComponentProps } from 'react';
import { accountEpoch } from '../modules/user-data/accountState';
import { detailCardMedia } from '../platform/velvet/detailCardMedia';
import type { SceneCardScene } from './sceneCardScene';
import SceneCard from './SceneCard';

// Older browser saves only carry a still. Reuse the normal dwell lookup
// without fetching every saved title on mount or writing back to storage.
export default function SavedSceneCard({ scene, ...props }: ComponentProps<typeof SceneCard>) {
  const [warmed, setWarmed] = useState<{
    source: SceneCardScene;
    epoch: number;
    card: SceneCardScene;
  }>();
  if ('artworkUrl' in scene || scene.paths?.preview || scene.vrPreview)
    return <SceneCard {...props} scene={scene} />;
  if (warmed?.source === scene && warmed.epoch === accountEpoch())
    return <SceneCard {...props} scene={warmed.card} />;
  return (
    <SceneCard
      {...props}
      scene={scene}
      onWarmDetail={(detail) => {
        if (scene.libraryId && scene.libraryId !== detail.library.id) return;
        const media = detailCardMedia(detail);
        if (!media.paths.preview && !media.paths.scrubber) return;
        setWarmed({
          source: scene,
          epoch: accountEpoch(),
          card: {
            ...scene,
            ...media,
            libraryId: detail.library.id,
            paths: {
              ...media.paths,
              screenshot: media.paths.screenshot || scene.paths?.screenshot || '',
            },
          },
        });
      }}
    />
  );
}
