import React, { Suspense, lazy, useEffect } from 'react';

import type SceneStreamPreview from './SceneStreamPreview';
import { loadSceneStreamPreview } from './playerChunks';

type StreamPreviewProps = React.ComponentProps<typeof SceneStreamPreview>;

// A chunk that fails to load fails the preview, as a stream failure does.
const StreamPreviewUnavailable = ({ onFailure }: StreamPreviewProps) => {
  useEffect(onFailure, [onFailure]);
  return null;
};

const LazyPreview = lazy(() =>
  loadSceneStreamPreview().catch(() => ({ default: StreamPreviewUnavailable }))
);

/** SceneStreamPreview behind a lazy boundary: it needs the playback session code. */
const LazySceneStreamPreview = (props: StreamPreviewProps) => (
  <Suspense fallback={null}>
    <LazyPreview {...props} />
  </Suspense>
);

export default LazySceneStreamPreview;
