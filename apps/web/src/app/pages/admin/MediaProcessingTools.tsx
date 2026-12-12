import React from 'react';
import LibraryFingerprintsAdmin from './LibraryFingerprintsAdmin';
import BackgroundProcessorAdmin from './BackgroundProcessorAdmin';
import PreviewGenerationAdmin from './PreviewGenerationAdmin';
import PreviewSamplingAdmin from './PreviewSamplingAdmin';
import MediaDevicesAdmin from './MediaDevicesAdmin';

// These controls share one navigation target. Fetch them together on first use.
export default function MediaProcessingTools({ libraryId }: { libraryId: string | null }) {
  return (
    <>
      {libraryId ? (
        <div>
          <LibraryFingerprintsAdmin key={libraryId} libraryId={libraryId} />
        </div>
      ) : null}
      <BackgroundProcessorAdmin />
      <PreviewGenerationAdmin />
      <PreviewSamplingAdmin />
      <MediaDevicesAdmin />
    </>
  );
}
