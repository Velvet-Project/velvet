import React from 'react';
import { useLocation } from '@tanstack/react-router';
import SceneSubtitles from '../../components/SceneSubtitles';

import EntityMetadataRefresh from '../../components/EntityMetadataRefresh';
import SceneArtworkPicker from '../../components/SceneArtworkPicker';
import LocalMetadataImport from '../../components/LocalMetadataImport';
import SceneEditPage from '../../components/SceneEditPage';
import SceneGenerationPanel from '../../components/SceneGenerationPanel';

// The scene editor and its admin panels, loaded by CanonicalSceneDetail only on the edit
// route, so viewers do not download the editing code. One module keeps the panels from
// suspending one after another inside the editor.

type SceneEditPageProps = React.ComponentProps<typeof SceneEditPage>;

export interface CanonicalSceneEditorProps extends Omit<
  SceneEditPageProps,
  'maintenance' | 'artwork' | 'generation'
> {
  maintenance: React.ComponentProps<typeof EntityMetadataRefresh>;
  artwork: React.ComponentProps<typeof SceneArtworkPicker>;
  generation: React.ComponentProps<typeof SceneGenerationPanel>;
}

export default function CanonicalSceneEditor({
  maintenance,
  artwork,
  generation,
  ...page
}: CanonicalSceneEditorProps) {
  const initialSection = useLocation({ select: (location) => location.hash });
  return (
    <SceneEditPage
      {...page}
      initialSection={initialSection}
      maintenance={
        <>
          <EntityMetadataRefresh {...maintenance} />
          <LocalMetadataImport
            libraryId={maintenance.libraryId}
            isFilm={maintenance.isFilm}
            sceneId={maintenance.entityId}
          />
        </>
      }
      artwork={<SceneArtworkPicker {...artwork} />}
      subtitles={
        <SceneSubtitles
          libraryId={maintenance.libraryId}
          isFilm={maintenance.isFilm}
          sceneId={maintenance.entityId}
        />
      }
      generation={<SceneGenerationPanel {...generation} />}
    />
  );
}
