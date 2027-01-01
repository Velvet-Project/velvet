import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import EntityMetadataRefresh from '../EntityMetadataRefresh';
import { queryKeys } from '../../platform/query/keys';
import { waitForMetadataJob } from '../../platform/admin/waitForMetadataJob';
import {
  forceSceneFingerprint,
  getSceneMetadataMatchEvidence,
  listMetadataMatchCandidates,
  listMetadataProviderEvents,
  listMetadataProviders,
  listSceneLinkReviews,
  reviewMetadataMatchCandidate,
  runMetadataProvider,
} from '../../platform/admin/metadataApi';
import { getOperationalJob } from '../../platform/admin/jobsApi';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import { listPerformerPortraitCandidates } from '../../platform/admin/peopleIdentificationApi';
import { getCatalogImage } from '../../platform/velvet/imageGallerySdk';
import {
  getGeneratedAsset,
  regenerateGeneratedAsset,
  selectCatalogArtwork,
  startThumbnailGeneration,
} from '../../platform/velvet/generatedAssetsSdk';

vi.mock('../../platform/admin/metadataApi', () => ({
  forceSceneFingerprint: vi.fn(),
  getSceneMetadataMatchEvidence: vi.fn(),
  listMetadataProviders: vi.fn(),
  listMetadataMatchCandidates: vi.fn(),
  listMetadataProviderEvents: vi.fn(),
  reviewMetadataMatchCandidate: vi.fn(),
  listSceneLinkReviews: vi.fn(),
  decideSceneLinkReview: vi.fn(),
  runMetadataProvider: vi.fn(),
}));

vi.mock('../../platform/admin/jobsApi', () => ({
  getOperationalJob: vi.fn(),
}));

vi.mock('../../platform/admin/peopleIdentificationApi', () => ({
  listPerformerPortraitCandidates: vi.fn(),
}));

vi.mock('../../platform/velvet/imageGallerySdk', () => ({
  getCatalogImage: vi.fn(),
}));

vi.mock('../../platform/velvet/generatedAssetsSdk', () => ({
  getGeneratedAsset: vi.fn(),
  regenerateGeneratedAsset: vi.fn(),
  selectCatalogArtwork: vi.fn(),
  startThumbnailGeneration: vi.fn(),
}));

const provider = (id: string, name: string, enabled = true, outboundEnabled = true) =>
  ({ id, key: id, name, enabled, outboundEnabled }) as never;

const renderRefresh = (
  overrides: Partial<React.ComponentProps<typeof EntityMetadataRefresh>> = {}
) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return {
    client,
    ...render(
      <QueryClientProvider client={client}>
        <EntityMetadataRefresh
          libraryId="library-1"
          entityId="performer-1"
          entityName="Claudia Dee"
          entityKind="performer"
          {...overrides}
        />
      </QueryClientProvider>
    ),
  };
};

describe('EntityMetadataRefresh', () => {
  it('keeps a film folder visible without suggesting it as a studio', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([]);
    const folder = 'Example (2020) {tmdb-123}';
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: [],
      studioHints: [folder],
      folderPaths: [folder],
      fingerprints: [],
    });
    renderRefresh({ entityKind: 'scene', isFilm: true });
    expect(await screen.findByText(folder)).toBeVisible();
    expect(screen.queryByText(/Studio from folder:|Folder suggests:/)).toBeNull();
  });

  it('does not infer readiness from a hash when current processing evidence is unavailable', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: [],
      studioHints: [],
      fingerprints: [
        { algorithm: 'phash', algorithmVersion: 'old', durationMs: 1, observedAt: '' },
      ],
    });
    renderRefresh({ entityKind: 'scene' });
    expect(
      await within(screen.getByRole('region', { name: 'Fingerprint' })).findByText('Unknown')
    ).toBeVisible();
  });
  it.each(['partial', 'outdated', 'pending', 'running', 'failed', 'missing'])(
    'uses the %s processing state even when a fingerprint exists',
    async (state) => {
      vi.mocked(listMetadataProviders).mockResolvedValue([]);
      vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
        titleHints: [],
        studioHints: [],
        fingerprints: [
          { algorithm: 'phash', algorithmVersion: 'old', durationMs: 1, observedAt: '' },
        ],
        processing: {
          file: { state: 'ready', message: 'Verified' },
          fingerprint: { state, message: 'Current state from server' },
          metadata: { state: 'missing', message: '' },
          artwork: { state: 'missing', message: '' },
        },
      });
      renderRefresh({ entityKind: 'scene' });
      const status = screen.getByRole('region', { name: 'Fingerprint' });
      expect(
        await within(status).findByText(
          state === 'pending' ? 'Queued' : state[0].toUpperCase() + state.slice(1)
        )
      ).toBeVisible();
      expect(within(status).queryByText('Ready')).not.toBeInTheDocument();
    }
  );

  it('does not claim an unmatched scene when provider or fingerprint status fails to load', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(listMetadataMatchCandidates).mockRejectedValue(new Error('offline'));
    vi.mocked(getSceneMetadataMatchEvidence).mockRejectedValue(new Error('offline'));
    renderRefresh({ entityKind: 'scene' });
    const group = await screen.findByRole('group', { name: 'StashDB' });
    expect(await within(group).findByText('Status unavailable')).toBeVisible();
    expect(within(group).queryByText('Not matched')).not.toBeInTheDocument();
    expect(within(group).getByRole('button', { name: 'Try again' })).toBeVisible();
    expect(
      await within(screen.getByRole('region', { name: 'Fingerprint' })).findByText(
        'Status unavailable'
      )
    ).toBeVisible();
  });

  it('retains a confirmed provider match after an empty re-search and can correct it by ID', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    const matched = {
      id: 'original',
      externalId: 'original-id',
      status: 'matched',
      available: true,
      displayName: 'Original match',
      observedAt: '2026-09-01T00:00:00Z',
      entityKind: 'scene',
    };
    const replacement = {
      ...matched,
      id: 'replacement',
      externalId: 'replacement-id',
      status: 'pending',
      displayName: 'Correct match',
      observedAt: '2026-09-21T00:00:00Z',
    };
    vi.mocked(listMetadataMatchCandidates)
      .mockResolvedValueOnce([matched] as never)
      .mockResolvedValue([]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'search-job' } as never);
    renderRefresh({ entityKind: 'scene', entityId: 'scene-1' });
    const group = await screen.findByRole('group', { name: 'StashDB' });
    await waitFor(() =>
      expect(within(group).getByRole('button', { name: 'Change match — StashDB' })).toBeVisible()
    );
    expect(within(group).queryByRole('searchbox')).not.toBeInTheDocument();
    fireEvent.click(within(group).getByRole('button', { name: 'Change match — StashDB' }));
    // A search that finds nothing finishes as no_match; a "matched" outcome
    // would mean the provider imported a match on its own.
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'no_match' },
    } as never);
    fireEvent.click(within(group).getByRole('button', { name: 'Search StashDB' }));
    expect(
      await within(group).findByText('No additional matches found. Your saved link is unchanged.')
    ).toBeVisible();
    expect(within(group).getByText('Matched')).toBeVisible();
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([replacement] as never);
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'review_required' },
    } as never);
    fireEvent.click(within(group).getByText('Use provider ID'));
    fireEvent.change(within(group).getByRole('textbox', { name: 'Provider ID — StashDB' }), {
      target: { value: 'replacement-id' },
    });
    fireEvent.click(within(group).getByRole('button', { name: 'Find by ID StashDB' }));
    fireEvent.click(await within(group).findByRole('option', { name: 'Correct match' }));
    vi.mocked(reviewMetadataMatchCandidate).mockResolvedValue({
      ...replacement,
      status: 'matched',
    } as never);
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'matched' },
    } as never);
    fireEvent.click(within(group).getByRole('button', { name: 'Match Correct match — StashDB' }));
    expect(await within(group).findByRole('status')).toHaveTextContent('Correct match');
    expect(within(group).queryByText('original-id')).not.toBeInTheDocument();
    expect(within(group).getByRole('button', { name: 'Change match — StashDB' })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
    expect(within(group).queryByRole('searchbox')).not.toBeInTheDocument();
    fireEvent.click(within(group).getByRole('button', { name: 'Change match — StashDB' }));
    expect(within(group).getByRole('searchbox', { name: 'Search text — StashDB' })).toBeVisible();
  });
  it('refreshes terminal processing evidence after metadata completes', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'metadata-job' } as never);
    const before = {
      titleHints: [],
      studioHints: [],
      fingerprints: [],
      processing: {
        file: { state: 'ready', message: 'Verified byte identity.' },
        fingerprint: { state: 'missing', message: 'No fingerprint.' },
        metadata: { state: 'missing', message: 'No provider match.' },
        artwork: { state: 'missing', message: 'No artwork.' },
      },
    };
    vi.mocked(getSceneMetadataMatchEvidence)
      .mockResolvedValueOnce(before)
      .mockResolvedValue({
        ...before,
        processing: {
          ...before.processing,
          metadata: { state: 'ready', message: 'Provider match saved.' },
        },
      });
    renderRefresh({ entityKind: 'scene', entityId: 'scene-1' });
    expect(await screen.findByText('No provider match.')).toBeInTheDocument();
    fireEvent.click(await screen.findByRole('button', { name: 'Refresh metadata' }));
    expect(await screen.findByText('Provider match saved.')).toBeInTheDocument();
  });
  it('summarizes fingerprints and keeps processing explanations behind details', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: [],
      studioHints: [],
      fingerprints: [],
      processing: {
        file: { state: 'ready', message: 'Verified byte identity.' },
        fingerprint: { state: 'partial', message: 'Perceptual fingerprint still needed.' },
        metadata: { state: 'missing', message: 'No provider match.' },
        artwork: { state: 'pending', message: 'Cover generation queued.' },
      },
    });
    renderRefresh({ entityKind: 'scene', entityId: 'scene-1' });
    const status = await screen.findByRole('region', { name: 'Fingerprint' });
    expect(await within(status).findByText('Partial')).toBeVisible();
    expect(screen.queryByText('Matching evidence')).not.toBeInTheDocument();
    expect(
      screen.queryByText('The video, matching data, and cover are processed separately.')
    ).not.toBeInTheDocument();
    const details = screen.getByText('Processing details').closest('details')!;
    expect(details).not.toHaveAttribute('open');
    expect(within(details).getByText('Verified byte identity.')).not.toBeVisible();
    fireEvent.click(screen.getByText('Processing details'));
    expect(details).toHaveAttribute('open');
    expect(within(details).getByText('Verified byte identity.')).toBeVisible();
    expect(within(details).getByText('Perceptual fingerprint still needed.')).toBeVisible();
    expect(within(details).getByText('Cover generation queued.')).toBeVisible();
    expect(within(details).getByText('Queued')).toBeVisible();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  beforeEach(() => {
    vi.mocked(forceSceneFingerprint).mockReset();
    vi.mocked(getSceneMetadataMatchEvidence).mockReset();
    vi.mocked(listMetadataProviders).mockReset();
    vi.mocked(listMetadataMatchCandidates).mockReset();
    vi.mocked(listMetadataProviderEvents).mockReset().mockResolvedValue([]);
    vi.mocked(reviewMetadataMatchCandidate).mockReset();
    vi.mocked(listSceneLinkReviews).mockReset().mockResolvedValue([]);
    vi.mocked(runMetadataProvider).mockReset();
    vi.mocked(getOperationalJob).mockReset();
    vi.mocked(listPerformerPortraitCandidates).mockReset();
    vi.mocked(getCatalogImage).mockReset();
    vi.mocked(getGeneratedAsset).mockReset();
    vi.mocked(regenerateGeneratedAsset).mockReset();
    vi.mocked(selectCatalogArtwork).mockReset();
    vi.mocked(startThumbnailGeneration).mockReset();
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: [],
      studioHints: [],
      fingerprints: [],
    });
    vi.mocked(forceSceneFingerprint).mockResolvedValue({ id: 'fingerprint-job-1' } as never);
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'matched' },
    } as never);
    vi.mocked(listPerformerPortraitCandidates).mockResolvedValue([]);
  });

  it('shows attached studio and redacted fingerprint evidence for scene matching', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: ['Glasshouse Crumble 133'],
      studioHints: ['Glasshouse Crumble'],
      folderPaths: ['Glasshouse Crumble/Glasshouse Crumble 133'],
      fingerprints: [
        {
          algorithm: 'oshash',
          algorithmVersion: 'oshash-v1',
          durationMs: 1_337_000,
          observedAt: '2026-08-27T12:00:00Z',
        },
      ],
    });

    renderRefresh({
      entityId: 'scene-1',
      entityName: 'Glasshouse Crumble 133',
      entityKind: 'scene',
      studioNames: ['Glasshouse Crumble'],
    });

    const status = await screen.findByRole('region', { name: 'Fingerprint' });
    expect(await within(status).findByText('Unknown')).toBeVisible();
    expect(await screen.findByText('Studio attached: Glasshouse Crumble')).toBeInTheDocument();
    expect(screen.getByText('OSHASH')).toBeInTheDocument();
    fireEvent.click(await screen.findByRole('button', { name: 'Find match — StashDB' }));
    // The path is one line cut in the middle; the whole path is its tooltip.
    expect(screen.getByTitle('Glasshouse Crumble/Glasshouse Crumble 133')).toBeVisible();
  });

  it('shows a scene studio conflict a provider holds for review', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(listSceneLinkReviews).mockResolvedValue([
      {
        id: 'conflict-1',
        providerId: 'stashdb',
        libraryId: 'library-1',
        entityId: 'scene-1',
        entityKind: 'scene',
        kind: 'studio_conflict',
        externalId: 'remote-studio',
        displayName: 'Provider Studio',
        status: 'pending',
        available: true,
        reviewedBy: '',
        evidence: {},
        observedAt: '2026-11-09T12:00:00Z',
        reviewedAt: null,
        updatedAt: '2026-11-09T12:00:00Z',
        localEntities: [{ id: 'studio-1', kind: 'studio', name: 'Operator Studio', sceneCount: 1 }],
      },
    ]);
    renderRefresh({ entityId: 'scene-1', entityName: 'Scene', entityKind: 'scene' });
    const conflict = await screen.findByRole('group', { name: 'Review studio from StashDB' });
    expect(within(conflict).getByRole('button', { name: 'Use Provider Studio' })).toBeEnabled();
    expect(within(conflict).getByRole('button', { name: 'Keep Operator Studio' })).toBeEnabled();
    expect(listSceneLinkReviews).toHaveBeenCalledWith(
      'library-1',
      'stashdb',
      'scene-1',
      expect.anything()
    );
  });

  it('prefills scene searches with the filename-derived tagger query', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: ['SLR VRArbour Strip Pool original 22200'],
      studioHints: ['Strip Pool - 2021-08-19 {stashdb-00000000-0000-4000-8000-000000000133}'],
      fingerprints: [],
    });

    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'search-job' } as never);
    vi.mocked(getOperationalJob).mockResolvedValue({
      id: 'search-job',
      status: 'succeeded',
    } as never);

    renderRefresh({
      entityId: 'scene-1',
      entityName: 'SLR VRArbour Strip Pool original 22200',
      entityKind: 'scene',
    });

    fireEvent.click(await screen.findByRole('button', { name: 'Find match — StashDB' }));
    expect(await screen.findByRole('searchbox', { name: 'Search text — StashDB' })).toHaveValue(
      'Strip Pool'
    );
    await waitFor(() =>
      expect(runMetadataProvider).toHaveBeenCalledWith(
        'library-1',
        'stashdb',
        'scene-1',
        expect.any(String),
        expect.objectContaining({ searchQuery: 'Strip Pool' })
      )
    );
  });

  it('offers direct StashDB lookup for an ID found in the scene path', async () => {
    const stashId = '00000000-0000-4000-8000-000000000133';
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: ['Pool Scene'],
      studioHints: ['Studio'],
      folderPaths: [`Studio/Pool Scene {stashdb-${stashId}}`],
      pathStashDbIds: [stashId],
      fingerprints: [],
    });
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'lookup-job' } as never);

    renderRefresh({ entityId: 'scene-1', entityName: 'Pool Scene', entityKind: 'scene' });
    fireEvent.click(await screen.findByRole('button', { name: 'Find match — StashDB' }));
    const group = screen.getByRole('group', { name: 'StashDB' });
    expect(within(group).getByText('StashDB ID found in path')).toBeVisible();
    // Opening an unmatched row starts a text search first; the path ID lookup
    // becomes available once that search settles.
    const lookup = within(group).getByRole('button', { name: `Find by ID StashDB: ${stashId}` });
    await waitFor(() => expect(lookup).toBeEnabled());
    fireEvent.click(lookup);
    await waitFor(() =>
      expect(runMetadataProvider).toHaveBeenCalledWith(
        'library-1',
        'stashdb',
        'scene-1',
        expect.any(String),
        expect.objectContaining({ externalId: stashId })
      )
    );
    expect(reviewMetadataMatchCandidate).not.toHaveBeenCalled();
  });

  it('forces a scene fingerprint in the interactive lane and reloads matching evidence', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(getSceneMetadataMatchEvidence)
      .mockResolvedValueOnce({ titleHints: [], studioHints: [], fingerprints: [] })
      .mockResolvedValueOnce({
        titleHints: [],
        studioHints: [],
        processing: {
          file: { state: 'ready', message: '' },
          fingerprint: { state: 'ready', message: '' },
          metadata: { state: 'missing', message: '' },
          artwork: { state: 'missing', message: '' },
        },
        fingerprints: [
          {
            algorithm: 'phash',
            algorithmVersion: 'stash-v0.31.1-exact-v1',
            durationMs: 60_000,
            observedAt: '2026-08-27T12:00:00Z',
          },
        ],
      });

    renderRefresh({ entityId: 'scene-1', entityName: 'Scene', entityKind: 'scene' });
    fireEvent.click(await screen.findByRole('button', { name: 'Force fingerprint' }));

    await waitFor(() => expect(forceSceneFingerprint).toHaveBeenCalledWith('library-1', 'scene-1'));
    await waitFor(() =>
      expect(getOperationalJob).toHaveBeenCalledWith('library-1', 'fingerprint-job-1', undefined)
    );
    expect(
      await within(screen.getByRole('region', { name: 'Fingerprint' })).findByText('Ready')
    ).toBeVisible();
  });

  it('shows recorded fingerprint failures immediately and the latest failed attempt reason', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([]);
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'failed',
      error: { code: 'unavailable', message: 'Media unavailable.' },
    } as never);
    vi.mocked(getSceneMetadataMatchEvidence)
      .mockResolvedValueOnce({
        titleHints: [],
        studioHints: [],
        fingerprints: [],
        processing: {
          file: { state: 'ready', message: '' },
          fingerprint: { state: 'failed', message: 'The previous attempt timed out.' },
          metadata: { state: 'missing', message: '' },
          artwork: { state: 'missing', message: '' },
        },
      })
      .mockResolvedValue({
        titleHints: [],
        studioHints: [],
        fingerprints: [],
        processing: {
          file: { state: 'unavailable', message: 'Source unavailable.' },
          fingerprint: { state: 'failed', message: 'Current fingerprint attempt failed.' },
          metadata: { state: 'missing', message: 'No provider match.' },
          artwork: { state: 'missing', message: 'No artwork.' },
        },
      });
    renderRefresh({ entityId: 'scene-1', entityKind: 'scene' });
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Fingerprint failed: The previous attempt timed out.'
    );
    fireEvent.click(await screen.findByRole('button', { name: 'Force fingerprint' }));
    await waitFor(() =>
      expect(screen.getByRole('alert')).toHaveTextContent('Fingerprint failed: Media unavailable.')
    );
    expect(await screen.findByText('Current fingerprint attempt failed.')).toBeInTheDocument();
  });

  it('offers every imported provider portrait and selects one as the primary photo', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([]);
    vi.mocked(listPerformerPortraitCandidates).mockResolvedValue([
      {
        libraryId: 'library-1',
        imageId: 'stash-image',
        performerId: 'performer-1',
        providerId: 'stash-provider',
        providerName: 'StashDB',
        evidenceDigest: 'a'.repeat(64),
        imageUrl: '/api/v1/libraries/library-1/images/stash-image/original',
      },
      {
        libraryId: 'library-1',
        imageId: 'tpdb-image',
        performerId: 'performer-1',
        providerId: 'tpdb-provider',
        providerName: 'ThePornDB',
        evidenceDigest: 'b'.repeat(64),
        imageUrl: '/api/v1/libraries/library-1/images/tpdb-image/original',
      },
      {
        libraryId: 'library-1',
        imageId: 'babepedia-image',
        performerId: 'performer-1',
        providerId: 'babepedia-provider',
        providerName: 'Babepedia',
        evidenceDigest: 'c'.repeat(64),
        imageUrl: '/api/v1/libraries/library-1/images/babepedia-image/original',
      },
    ]);
    vi.mocked(getCatalogImage).mockResolvedValue({
      id: 'babepedia-image',
      blobId: 'blob-1',
      assets: { thumbnail: { id: 'asset-1', status: 'ready', url: '/thumb' } },
    } as never);
    vi.mocked(selectCatalogArtwork).mockResolvedValue({ status: 'ready' } as never);

    renderRefresh();

    expect(await screen.findByRole('heading', { name: 'Primary photo' })).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: /Use photo from/ })).toHaveLength(3);
    fireEvent.click(screen.getByRole('button', { name: 'Use photo from Babepedia' }));

    await waitFor(() =>
      expect(selectCatalogArtwork).toHaveBeenCalledWith(
        {
          libraryId: 'library-1',
          targetKind: 'performer',
          targetId: 'performer-1',
          role: 'portrait',
        },
        'asset-1'
      )
    );
    expect(startThumbnailGeneration).not.toHaveBeenCalled();
    expect(screen.getByRole('status')).toHaveTextContent('Primary photo updated.');
  });

  it('refreshes the image list and performer directory after choosing a primary photo', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([]);
    vi.mocked(listPerformerPortraitCandidates).mockResolvedValue([
      {
        libraryId: 'library-1',
        imageId: 'stash-image',
        performerId: 'performer-1',
        providerId: 'stash-provider',
        providerName: 'StashDB',
        evidenceDigest: 'a'.repeat(64),
        imageUrl: '/api/v1/libraries/library-1/images/stash-image/original',
      },
    ]);
    vi.mocked(getCatalogImage).mockResolvedValue({
      id: 'stash-image',
      blobId: 'blob-1',
      assets: { thumbnail: { id: 'asset-1', status: 'ready', url: '/thumb' } },
    } as never);
    vi.mocked(selectCatalogArtwork).mockResolvedValue({ status: 'ready' } as never);
    const { client } = renderRefresh();
    const imagesKey = queryKeys.catalogImages('library-1');
    const directoryKey = queryKeys.entityDirectory('library-1', 'performer');
    client.setQueryData(imagesKey, []);
    client.setQueryData(directoryKey, []);

    fireEvent.click(await screen.findByRole('button', { name: 'Use photo from StashDB' }));

    await waitFor(() => expect(client.getQueryState(imagesKey)?.isInvalidated).toBe(true));
    expect(client.getQueryState(directoryKey)?.isInvalidated).toBe(true);
  });

  it('retries a previously failed portrait thumbnail and waits for the asset to become ready', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([]);
    vi.mocked(listPerformerPortraitCandidates).mockResolvedValue([
      {
        libraryId: 'library-1',
        imageId: 'stash-image',
        performerId: 'performer-1',
        providerId: 'stash-provider',
        providerName: 'StashDB',
        evidenceDigest: 'a'.repeat(64),
        imageUrl: '/api/v1/libraries/library-1/images/stash-image/original',
      },
    ]);
    vi.mocked(getCatalogImage).mockResolvedValue({
      id: 'stash-image',
      blobId: 'blob-1',
      assets: { thumbnail: { id: 'failed-asset', status: 'failed', url: '' } },
    } as never);
    vi.mocked(startThumbnailGeneration).mockResolvedValue({
      asset: { id: 'failed-asset', status: 'failed' },
      job: { id: 'failed-job' },
    } as never);
    vi.mocked(regenerateGeneratedAsset).mockResolvedValue({
      asset: { id: 'failed-asset', status: 'pending' },
      job: { id: 'retry-job' },
    } as never);
    vi.mocked(getGeneratedAsset)
      .mockResolvedValueOnce({ id: 'failed-asset', status: 'running' } as never)
      .mockResolvedValueOnce({ id: 'failed-asset', status: 'ready' } as never);
    vi.mocked(selectCatalogArtwork).mockResolvedValue({ status: 'ready' } as never);

    renderRefresh();
    fireEvent.click(await screen.findByRole('button', { name: 'Use photo from StashDB' }));

    await waitFor(() => expect(regenerateGeneratedAsset).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(selectCatalogArtwork).toHaveBeenCalledWith(
        {
          libraryId: 'library-1',
          targetKind: 'performer',
          targetId: 'performer-1',
          role: 'portrait',
        },
        'failed-asset'
      )
    );
    expect(getGeneratedAsset).toHaveBeenCalledTimes(2);
  });

  it.each(['scene', 'studio', 'performer'] as const)(
    'only offers applicable providers when editing a %s',
    async (entityKind) => {
      vi.mocked(listMetadataProviders).mockResolvedValue([
        provider('stashdb', 'StashDB'),
        provider('babepedia', 'Babepedia'),
        provider('timestamp_trade', 'timestamp.trade'),
        provider('javdb', 'JavDB'),
        {
          ...provider('custom-javdb', 'Custom JavDB'),
          pluginId: 'app.velvetproject.metadata.javdb',
        } as never,
        {
          ...provider('custom-timestamps', 'Custom timestamps'),
          pluginId: 'app.velvetproject.metadata.timestamp-trade',
        } as never,
        {
          id: 'website-2',
          key: 'custom-website-key',
          name: 'Boobpedia',
          pluginId: 'app.velvetproject.metadata.boobpedia',
          enabled: true,
          outboundEnabled: true,
        } as never,
      ]);
      vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);

      renderRefresh({ entityKind });
      expect(await screen.findByRole('group', { name: 'StashDB' })).toBeVisible();
      for (const name of ['Babepedia', 'Boobpedia']) {
        if (entityKind === 'performer') {
          expect(screen.getByRole('group', { name })).toBeVisible();
        } else {
          expect(screen.queryByRole('group', { name })).not.toBeInTheDocument();
        }
      }
      for (const name of ['timestamp.trade', 'Custom timestamps', 'JavDB', 'Custom JavDB']) {
        if (entityKind === 'scene') {
          expect(screen.getByRole('group', { name })).toBeVisible();
        } else {
          expect(screen.queryByRole('group', { name })).not.toBeInTheDocument();
        }
      }
      fireEvent.click(
        screen.getByRole('button', {
          name: entityKind === 'scene' ? 'Refresh metadata' : 'Refresh',
        })
      );
      await waitFor(() =>
        expect(screen.getByRole('status')).toHaveTextContent(/^Refresh finished\.$/)
      );
      expect(vi.mocked(runMetadataProvider).mock.calls.map((call) => call[1])).toEqual(
        entityKind === 'performer'
          ? ['stashdb', 'babepedia', 'website-2']
          : entityKind === 'scene'
            ? ['stashdb', 'timestamp_trade', 'javdb', 'custom-javdb', 'custom-timestamps']
            : ['stashdb']
      );
    }
  );

  it('queues a fresh asynchronous pull from every enabled provider', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      provider('stashdb', 'StashDB'),
      provider('tpdb', 'ThePornDB'),
      provider('disabled', 'Disabled service', false),
      provider('offline', 'Outbound disabled', true, false),
    ]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);

    const { client } = renderRefresh();
    const invalidateQueries = vi.spyOn(client, 'invalidateQueries');

    expect(await screen.findByText('StashDB')).toBeInTheDocument();
    expect(screen.getByText('ThePornDB')).toBeInTheDocument();
    expect(screen.queryByText(/Disabled service/)).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));

    await waitFor(() => expect(runMetadataProvider).toHaveBeenCalledTimes(2));
    expect(runMetadataProvider).toHaveBeenCalledWith(
      'library-1',
      'stashdb',
      'performer-1',
      expect.any(String),
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    );
    expect(runMetadataProvider).toHaveBeenCalledWith(
      'library-1',
      'tpdb',
      'performer-1',
      expect.any(String),
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    );
    await waitFor(() => expect(getOperationalJob).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(invalidateQueries).toHaveBeenCalledWith({
        queryKey: ['velvet', 'entity', 'library-1', 'performer-1'],
      })
    );
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: ['velvet', 'provider-portraits', 'library-1', 'performer-1'],
    });
    expect(screen.getByRole('status')).toHaveTextContent('Refresh');
  });

  it('reports a provider job failure instead of showing a successful refresh', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);
    vi.mocked(getOperationalJob).mockResolvedValue({
      id: 'job-1',
      status: 'failed',
      error: { message: 'Provider lookup failed' },
    } as never);

    const { client } = renderRefresh();
    const invalidateQueries = vi.spyOn(client, 'invalidateQueries');

    fireEvent.click(await screen.findByRole('button', { name: 'Refresh' }));

    // One short count; the row says why, with a link to its job.
    expect(await screen.findByRole('alert')).toHaveTextContent("1 provider couldn't refresh.");
    const row = screen.getByRole('group', { name: 'StashDB' });
    expect(row).toHaveTextContent(
      'Refresh could not be completed. Check Activity before retrying.'
    );
    expect(within(row).getByRole('link', { name: 'View in Activity, StashDB' })).toHaveAttribute(
      'href',
      '/admin?library=library-1&job=job-1#operational-jobs'
    );
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: ['velvet', 'entity', 'library-1', 'performer-1'],
    });
    expect(screen.queryByRole('status', { name: 'Refresh' })).not.toBeInTheDocument();
  });

  it('updates the performer while reporting a partial provider refresh failure', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      provider('stashdb', 'StashDB'),
      provider('tpdb', 'ThePornDB'),
    ]);
    vi.mocked(runMetadataProvider)
      .mockResolvedValueOnce({ id: 'job-1' } as never)
      .mockRejectedValueOnce(new Error('Provider unavailable'));
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'matched' },
    } as never);

    const { client } = renderRefresh();
    const invalidateQueries = vi.spyOn(client, 'invalidateQueries');

    fireEvent.click(await screen.findByRole('button', { name: 'Refresh' }));

    expect(await screen.findByRole('alert')).toHaveTextContent("1 provider couldn't refresh.");
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: ['velvet', 'entity', 'library-1', 'performer-1'],
    });
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: ['velvet', 'provider-portraits', 'library-1', 'performer-1'],
    });
  });

  // Four providers polled every half second overran the gateway's
  // per-address budget a minute in, and the first throttled status read failed every row, though
  // three of the jobs then succeeded. Only the provider whose job failed may say so, in its words.
  it('marks only the provider whose job failed, through throttled status reads', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      provider('stashdb', 'StashDB'),
      provider('babepedia', 'Babepedia'),
      provider('boobpedia', 'Boobpedia'),
      provider('tpdb', 'ThePornDB'),
    ]);
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([]);
    vi.mocked(runMetadataProvider).mockImplementation(
      async (_library, providerId) => ({ id: `job-${providerId}` }) as never
    );
    const reads: Record<string, number> = {};
    vi.mocked(getOperationalJob).mockImplementation(async (_library, jobId) => {
      reads[jobId] = (reads[jobId] ?? 0) + 1;
      if (reads[jobId] === 1)
        throw new VelvetSdkError('Too many requests, please try again later', undefined, {
          status: 429,
          method: 'GET',
        });
      if (jobId === 'job-tpdb')
        return {
          id: jobId,
          status: 'failed',
          error: {
            code: 'upstream_unavailable',
            message: 'The metadata provider is temporarily unavailable.',
          },
        } as never;
      return {
        id: jobId,
        status: 'succeeded',
        result: { outcome: jobId === 'job-stashdb' ? 'matched' : 'no_match' },
      } as never;
    });
    renderRefresh({
      compactProviders: true,
      externalAliases: [{ namespace: 'stashdb', externalId: 'e1f0a971-live' }],
    });
    fireEvent.click(await screen.findByRole('button', { name: 'Refresh' }));

    // One short count, never every row's error again.
    expect(await screen.findByRole('alert', {}, { timeout: 5_000 })).toHaveTextContent(
      "1 provider couldn't refresh."
    );
    expect(screen.getByRole('alert')).not.toHaveTextContent('StashDB');
    const stashdb = screen.getByRole('group', { name: 'StashDB' });
    expect(within(stashdb).getByText('Matched')).toBeVisible();
    for (const name of ['Babepedia', 'Boobpedia']) {
      const group = screen.getByRole('group', { name });
      expect(within(group).getByText('No match')).toBeVisible();
      expect(group).not.toHaveTextContent('Error');
      expect(group).not.toHaveTextContent('Refresh could not be completed');
    }
    expect(stashdb).not.toHaveTextContent('Refresh could not be completed');
    const tpdb = screen.getByRole('group', { name: 'ThePornDB' });
    expect(within(tpdb).getByText('Unavailable')).toBeVisible();
    expect(tpdb).toHaveTextContent('ThePornDB is temporarily unavailable. Try again later.');
    expect(within(tpdb).getByRole('link', { name: 'View in Activity, ThePornDB' })).toHaveAttribute(
      'href',
      '/admin?library=library-1&job=job-tpdb#operational-jobs'
    );
  });

  it.each([
    [
      'invalid_result',
      'Error',
      (name: string) => `${name} returned data Velvet could not use. Try refreshing later.`,
    ],
    [
      'timeout',
      'Unavailable',
      (name: string) =>
        `Couldn't reach ${name}. Check the endpoint and the server's network, then try again.`,
    ],
    ['no_match', 'No timestamps found', null],
  ])('shows the saved %s outcome when reopening scene edit', async (code, label, message) => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      provider('stashdb', 'StashDB'),
      provider('timestamp_trade', 'timestamp.trade'),
    ]);
    vi.mocked(listMetadataProviderEvents).mockImplementation(async (_library, providerId) =>
      providerId === 'timestamp_trade' || providerId === 'stashdb'
        ? [
            {
              id: 'event-1',
              providerId,
              libraryId: 'library-1',
              entityId: 'scene-1',
              action: 'run_failed',
              actor: 'admin',
              detail: { code },
              occurredAt: '2026-10-21T16:06:28Z',
            },
          ]
        : []
    );
    renderRefresh({
      entityId: 'scene-1',
      entityKind: 'scene',
      externalAliases: [{ namespace: 'stashdb', externalId: 'saved-id' }],
    });
    const timestamps = await screen.findByRole('group', { name: 'timestamp.trade' });
    expect(await within(timestamps).findByText(label)).toBeVisible();
    if (message) expect(timestamps).toHaveTextContent(message('timestamp.trade'));
    expect(within(timestamps).queryByText('Not matched')).not.toBeInTheDocument();
    expect(
      within(screen.getByRole('group', { name: 'StashDB' })).getByText('Matched')
    ).toBeVisible();
    if (message)
      expect(screen.getByRole('group', { name: 'StashDB' })).toHaveTextContent(message('StashDB'));
  });

  it('keeps following a long-running provider job until it can update the performer', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);
    for (let attempt = 0; attempt < 60; attempt += 1) {
      vi.mocked(getOperationalJob).mockResolvedValueOnce({ status: 'running' } as never);
    }
    vi.mocked(getOperationalJob).mockResolvedValueOnce({
      status: 'succeeded',
      result: { outcome: 'matched' },
    } as never);
    const { client } = renderRefresh();
    const invalidateQueries = vi.spyOn(client, 'invalidateQueries');

    const refreshButton = await screen.findByRole('button', { name: 'Refresh' });
    vi.useFakeTimers();
    fireEvent.click(refreshButton);
    // Reads back off from half a second to five, so sixty take a few minutes.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(420_000);
    });
    vi.useRealTimers();

    await waitFor(() => expect(getOperationalJob).toHaveBeenCalledTimes(61));
    await waitFor(() =>
      expect(invalidateQueries).toHaveBeenCalledWith({
        queryKey: ['velvet', 'entity', 'library-1', 'performer-1'],
      })
    );
  });

  it('stops waiting after the durable refresh deadline', async () => {
    vi.mocked(getOperationalJob).mockResolvedValue({ status: 'running' } as never);
    const controller = new AbortController();

    await expect(waitForMetadataJob('library-1', 'job-1', controller.signal, 0)).rejects.toThrow(
      'Metadata refresh is still running'
    );
    expect(getOperationalJob).toHaveBeenCalledTimes(1);
  });

  it('passes cancellation into an in-flight job status request', async () => {
    const controller = new AbortController();
    vi.mocked(getOperationalJob).mockImplementation(
      async (_libraryId, _jobId, signal) =>
        new Promise((_resolve, reject) => {
          signal?.addEventListener(
            'abort',
            () => reject(signal.reason ?? new DOMException('Aborted', 'AbortError')),
            { once: true }
          );
        })
    );

    const pending = waitForMetadataJob('library-1', 'job-1', controller.signal);
    controller.abort();

    await expect(pending).rejects.toHaveProperty('name', 'AbortError');
    expect(getOperationalJob).toHaveBeenCalledWith('library-1', 'job-1', controller.signal);
  });

  it('aborts a stalled provider enqueue at the refresh deadline', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(runMetadataProvider).mockImplementation(
      async (_libraryId, _providerId, _entityId, _idempotencyKey, options) =>
        new Promise((_resolve, reject) => {
          options.signal?.addEventListener('abort', () => reject(options.signal?.reason), {
            once: true,
          });
        })
    );

    renderRefresh();
    const refreshButton = await screen.findByRole('button', { name: 'Refresh' });
    vi.useFakeTimers();
    fireEvent.click(refreshButton);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30 * 60 * 1000);
      await vi.runOnlyPendingTimersAsync();
    });

    expect(screen.getByRole('alert')).toHaveTextContent('Try again');
    expect(refreshButton).toBeEnabled();
  });

  it('aborts a stalled job status request at the refresh deadline', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);
    vi.mocked(getOperationalJob).mockImplementation(
      async (_libraryId, _jobId, signal) =>
        new Promise((_resolve, reject) => {
          signal?.addEventListener('abort', () => reject(signal.reason), { once: true });
        })
    );

    renderRefresh();
    const refreshButton = await screen.findByRole('button', { name: 'Refresh' });
    vi.useFakeTimers();
    fireEvent.click(refreshButton);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(getOperationalJob).toHaveBeenCalledTimes(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30 * 60 * 1000);
      await vi.runOnlyPendingTimersAsync();
    });

    expect(screen.getByRole('alert')).toHaveTextContent('Try again');
    expect(refreshButton).toBeEnabled();
  });

  it('searches and saves a manual match independently for each provider', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      provider('stashdb', 'StashDB'),
      provider('tpdb', 'ThePornDB'),
    ]);
    vi.mocked(listMetadataMatchCandidates).mockImplementation(async (_libraryId, providerId) =>
      providerId === 'stashdb'
        ? [
            {
              id: 'candidate-1',
              providerId: 'stashdb',
              libraryId: 'library-1',
              entityId: 'performer-1',
              entityKind: 'performer',
              externalId: 'external-1',
              displayName: 'Claudia Dee',
              status: 'pending',
              available: true,
              reviewedBy: '',
              evidence: {
                disambiguation: '2022, USA',
                gender: 'FEMALE',
                birthDate: '2002-04-15',
                country: 'USA',
                images: [
                  {
                    id: 'image-1',
                    url: 'https://images.stashdb.org/performer.jpg',
                    width: 800,
                    height: 1200,
                  },
                ],
              },
              observedAt: '2026-08-24T00:00:00Z',
              reviewedAt: null,
              updatedAt: '2026-08-24T00:00:00Z',
            },
          ]
        : []
    );
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);
    vi.mocked(reviewMetadataMatchCandidate).mockImplementation(
      async () =>
        ({
          id: 'candidate-1',
          providerId: 'stashdb',
          libraryId: 'library-1',
          entityId: 'performer-1',
          entityKind: 'performer',
          externalId: 'external-1',
          displayName: 'Claudia Dee',
          status: 'matched',
          available: true,
          reviewedBy: 'admin',
          evidence: {},
          observedAt: '2026-08-24T00:00:00Z',
          reviewedAt: '2026-08-24T00:00:01Z',
          updatedAt: '2026-08-24T00:00:01Z',
        }) as never
    );

    renderRefresh();

    const providerGroup = await screen.findByRole('group', { name: 'StashDB' });
    expect(providerGroup).toHaveTextContent('Claudia Dee');
    const results = await screen.findByRole('listbox', { name: 'Search results' });
    expect(within(results).getByText('2022, USA')).toBeInTheDocument();
    expect(within(results).getByText('Female')).toBeInTheDocument();
    expect(within(results).getByText(/years old/)).toBeInTheDocument();
    expect(within(results).getByText('USA')).toBeInTheDocument();
    // The option is already named by the candidate, so its image is decorative.
    expect(
      within(results)
        .getByRole('option', { name: /Claudia Dee/ })
        .querySelector('img')
    ).toHaveAttribute(
      'src',
      '/api/v1/libraries/library-1/metadata/providers/stashdb/matches/candidate-1/image'
    );
    fireEvent.click(within(results).getByRole('option', { name: /Claudia Dee/ }));
    fireEvent.click(screen.getByRole('button', { name: 'Match Claudia Dee — StashDB' }));

    await waitFor(() =>
      expect(reviewMetadataMatchCandidate).toHaveBeenCalledWith(
        'library-1',
        'stashdb',
        'candidate-1',
        'matched',
        expect.any(AbortSignal)
      )
    );
    expect(runMetadataProvider).toHaveBeenCalledWith(
      'library-1',
      'stashdb',
      'performer-1',
      expect.any(String),
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    );
    expect(screen.getByText(/^Selected:/)).toHaveTextContent('Claudia Dee');
  });

  it('requests a review thumbnail for a provider candidate with an on-demand profile image', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('babepedia', 'Babepedia')]);
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([
      {
        id: 'candidate-photo',
        providerId: 'babepedia',
        libraryId: 'library-1',
        entityId: 'performer-1',
        entityKind: 'performer',
        externalId: 'Profile_Name',
        displayName: 'Profile Name',
        status: 'pending',
        available: true,
        reviewedBy: '',
        evidence: { sourceEvidence: { candidateImageLookup: true } },
        observedAt: '2026-08-24T00:00:00Z',
        reviewedAt: null,
        updatedAt: '2026-08-24T00:00:00Z',
      },
    ]);
    renderRefresh();
    const option = await screen.findByRole('option', { name: 'Profile Name' });
    expect(option.querySelector('img')).toHaveAttribute(
      'src',
      '/api/v1/libraries/library-1/metadata/providers/babepedia/matches/candidate-photo/image'
    );
  });

  it('shows studio matches as selectable cards and keeps the selected provider ID visible', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    const studioCandidates = [
      {
        id: 'studio-candidate-1',
        providerId: 'stashdb',
        libraryId: 'library-1',
        entityId: 'studio-1',
        entityKind: 'studio',
        externalId: 'studio-external-1',
        displayName: 'AZQ',
        status: 'pending',
        available: true,
        reviewedBy: '',
        evidence: {
          aliases: ['AZQ Girlfriends'],
          urls: [{ url: 'https://www.azq.example/studio' }],
          images: [
            {
              id: 'logo-1',
              url: 'https://images.stashdb.org/studio.jpg',
              width: 800,
              height: 800,
            },
          ],
        },
        observedAt: '2026-08-24T00:00:00Z',
        reviewedAt: null,
        updatedAt: '2026-08-24T00:00:00Z',
      },
      {
        id: 'studio-candidate-2',
        providerId: 'stashdb',
        libraryId: 'library-1',
        entityId: 'studio-1',
        entityKind: 'studio',
        externalId: 'studio-external-2',
        displayName: 'AZQ Premium',
        status: 'pending',
        available: true,
        reviewedBy: '',
        evidence: { aliases: ['AZQ Network'] },
        observedAt: '2026-08-24T00:00:00Z',
        reviewedAt: null,
        updatedAt: '2026-08-24T00:00:00Z',
      },
    ] as const;
    vi.mocked(listMetadataMatchCandidates)
      .mockResolvedValueOnce([])
      .mockResolvedValue(studioCandidates as never);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'review_required' },
    } as never);
    vi.mocked(reviewMetadataMatchCandidate).mockResolvedValue({
      ...studioCandidates[0],
      status: 'matched',
      reviewedBy: 'admin',
      reviewedAt: '2026-08-24T00:00:01Z',
      updatedAt: '2026-08-24T00:00:01Z',
    } as never);

    renderRefresh({
      entityId: 'studio-1',
      entityName: 'AZQ Girlfriends',
      entityKind: 'studio',
    });

    // Studio providers are compact: opening an unmatched row searches it.
    fireEvent.click(await screen.findByRole('button', { name: 'Find match — StashDB' }));
    const results = await screen.findByRole('listbox', { name: 'Search results' });
    expect(within(results).getAllByRole('option')).toHaveLength(2);
    expect(within(results).getByText('AZQ Girlfriends')).toBeInTheDocument();
    expect(within(results).getByText('azq.example')).toBeInTheDocument();
    // The option is already named by the candidate, so its logo is decorative.
    expect(
      within(results)
        .getByRole('option', { name: /AZQ, AZQ Girlfriends/ })
        .querySelector('img')
    ).toHaveAttribute(
      'src',
      '/api/v1/libraries/library-1/metadata/providers/stashdb/matches/studio-candidate-1/image'
    );

    fireEvent.click(within(results).getByRole('option', { name: /AZQ, AZQ Girlfriends/ }));
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'matched' },
    } as never);
    fireEvent.click(screen.getByRole('button', { name: 'Match AZQ — StashDB' }));

    const selected = await screen.findByRole('status');
    expect(selected).toHaveTextContent('Selected: AZQ');
    expect(selected).toHaveTextContent('Provider ID: studio-external-1');
    expect(within(selected).getByText('studio-external-1')).toHaveAttribute('dir', 'ltr');
  });

  it('allows a provider-specific search term and a direct provider ID lookup', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    let searched = false;
    vi.mocked(runMetadataProvider).mockImplementation(async () => {
      searched = true;
      return { id: 'job-1' } as never;
    });
    vi.mocked(listMetadataMatchCandidates).mockImplementation(async () =>
      searched
        ? [
            {
              id: 'candidate-1',
              providerId: 'stashdb',
              libraryId: 'library-1',
              entityId: 'performer-1',
              entityKind: 'performer',
              externalId: 'external-1',
              displayName: 'Claudia Dee',
              status: 'pending',
              available: true,
              reviewedBy: '',
              evidence: {},
              observedAt: '2026-08-24T00:00:00Z',
              reviewedAt: null,
              updatedAt: '2026-08-24T00:00:00Z',
            },
          ]
        : []
    );

    renderRefresh();

    const providerGroup = await screen.findByRole('group', { name: 'StashDB' });
    const searchInput = within(providerGroup).getByRole('searchbox', {
      name: 'Search text — StashDB',
    });
    fireEvent.change(searchInput, { target: { value: 'Claire' } });
    fireEvent.click(within(providerGroup).getByRole('button', { name: 'Search StashDB' }));

    await waitFor(() =>
      expect(runMetadataProvider).toHaveBeenCalledWith(
        'library-1',
        'stashdb',
        'performer-1',
        expect.any(String),
        expect.objectContaining({ searchQuery: 'Claire' })
      )
    );

    const idInput = within(providerGroup).getByRole('textbox', {
      name: 'Provider ID — StashDB',
    });
    fireEvent.change(idInput, { target: { value: 'stashdb-performer-id' } });
    const directIdButton = within(providerGroup).getByRole('button', {
      name: 'Find by ID StashDB',
    });
    await waitFor(() => expect(directIdButton).toBeEnabled());
    fireEvent.click(directIdButton);

    await waitFor(() =>
      expect(runMetadataProvider).toHaveBeenCalledWith(
        'library-1',
        'stashdb',
        'performer-1',
        expect.any(String),
        expect.objectContaining({ externalId: 'stashdb-performer-id' })
      )
    );
  });

  it('distinguishes the current profile from an identically named provider match', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([
      {
        id: 'candidate',
        providerId: 'stashdb',
        libraryId: 'library-1',
        entityId: 'performer-1',
        entityKind: 'performer',
        externalId: 'remote',
        displayName: 'Claudia Dee',
        status: 'pending',
        available: true,
        evidence: {},
        matchedEntityId: 'performer-2',
      },
    ] as never);
    renderRefresh();
    fireEvent.click(await screen.findByRole('option', { name: /Claudia Dee/ }));
    expect(
      screen.getByRole('button', { name: 'Keep current profile (Claudia Dee)' })
    ).toBeEnabled();
    fireEvent.click(screen.getByRole('button', { name: 'Keep search result (Claudia Dee)' }));
    expect(
      screen.getByText(
        'Merge the current profile (Claudia Dee) into the search result (Claudia Dee)?'
      )
    ).toBeVisible();
  });

  it('waits for fresh candidates instead of showing results from the previous search', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);
    const staleCandidate = {
      id: 'candidate-stale',
      providerId: 'stashdb',
      libraryId: 'library-1',
      entityId: 'performer-1',
      entityKind: 'performer',
      externalId: 'stale',
      displayName: 'Old result',
      status: 'pending',
      available: true,
      reviewedBy: '',
      evidence: {},
      observedAt: '2026-08-24T00:00:00Z',
      reviewedAt: null,
      updatedAt: '2026-08-24T00:00:00Z',
    } as const;
    const freshCandidate = {
      ...staleCandidate,
      id: 'candidate-fresh',
      externalId: 'fresh',
      displayName: 'Fresh result',
      observedAt: '2026-08-25T00:00:00Z',
      updatedAt: '2026-08-25T00:00:00Z',
    } as const;
    let callCount = 0;
    vi.mocked(listMetadataMatchCandidates).mockImplementation(async () => {
      callCount += 1;
      if (callCount <= 1) return [staleCandidate] as never;
      return [freshCandidate] as never;
    });

    renderRefresh();

    const providerGroup = await screen.findByRole('group', { name: 'StashDB' });
    expect(await within(providerGroup).findByText('Old result')).toBeInTheDocument();
    fireEvent.click(within(providerGroup).getByRole('button', { name: 'Search StashDB' }));

    expect(await within(providerGroup).findByText('Fresh result')).toBeInTheDocument();
    expect(within(providerGroup).queryByText('Old result')).not.toBeInTheDocument();
    expect(vi.mocked(listMetadataMatchCandidates).mock.calls.length).toBeGreaterThanOrEqual(2);
  });

  it('reports a completed interactive lookup with no candidates as no matches', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'job-1' } as never);
    vi.mocked(getOperationalJob).mockResolvedValue({
      status: 'succeeded',
      result: { outcome: 'no_match' },
    } as never);

    renderRefresh();

    const providerGroup = await screen.findByRole('group', { name: 'StashDB' });
    fireEvent.click(within(providerGroup).getByRole('button', { name: 'Search StashDB' }));

    expect(await within(providerGroup).findByText('No matches found.')).toBeInTheDocument();
    expect(within(providerGroup).queryByText(/queued/i)).not.toBeInTheDocument();
  });

  it('shows duration and match basis on a scene search result', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: [],
      studioHints: [],
      fingerprints: [],
    });
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([
      {
        id: 'candidate-1',
        providerId: 'stashdb',
        libraryId: 'library-1',
        entityId: 'scene-1',
        entityKind: 'scene',
        externalId: 'remote-scene',
        displayName: 'Pool Scene',
        status: 'pending',
        available: true,
        reviewedBy: '',
        evidence: {
          releaseDate: '2024-03-01',
          studio: { name: 'Studio' },
          performers: ['Ada'],
          providerDurationMs: 60_000,
          localDurationMs: 62_000,
          matchBasis: 'oshash',
          oshashMatches: 1,
          phashMatches: 2,
          bestPhashDistance: 3,
          durationMatches: 4,
          fingerprintCount: 5,
        },
        observedAt: '2026-08-24T00:00:00Z',
        reviewedAt: null,
        updatedAt: '2026-08-24T00:00:00Z',
      },
    ] as never);

    renderRefresh({ entityId: 'scene-1', entityName: 'Pool Scene', entityKind: 'scene' });
    fireEvent.click(await screen.findByRole('button', { name: 'Find match — StashDB' }));

    const results = await screen.findByRole('listbox', { name: 'Search results' });
    expect(within(results).getByText('2024-03-01')).toBeInTheDocument();
    expect(within(results).getByText('Studio')).toBeInTheDocument();
    expect(within(results).getByText('Ada')).toBeInTheDocument();
    expect(within(results).getByText('1:00')).toBeInTheDocument();
    expect(
      within(results).getByText('1 OSHASH match · 2 pHash matches, closest distance 3')
    ).toBeInTheDocument();
    expect(
      within(results).getByText('Duration matches 4/5 fingerprints (80%)')
    ).toBeInTheDocument();
  });

  it.each([
    { images: [{ id: 'image-1' }], studio: { name: 'Studio A' } },
    {
      plugin: { id: 'app.velvetproject.metadata.javdb' },
      sourceEvidence: { imageCount: 1, studio: { name: 'Studio A' } },
    },
  ])('shows scene candidate covers and shared identities with evidence %j', async (evidence) => {
    vi.mocked(listMetadataProviders).mockResolvedValue([provider('stashdb', 'StashDB')]);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: [],
      studioHints: ['Studio B'],
      folderPaths: ['Studio B/Pool Scene'],
      fingerprints: [],
    });
    const candidate = {
      id: 'candidate-1',
      providerId: 'stashdb',
      libraryId: 'library-1',
      entityId: 'scene-1',
      entityKind: 'scene',
      externalId: 'remote-1',
      displayName: 'Pool Scene',
      status: 'pending',
      available: true,
      reviewedBy: '',
      matchedEntityId: 'scene-2',
      evidence,
      observedAt: '2026-08-24T00:00:00Z',
      reviewedAt: null,
      updatedAt: '2026-08-24T00:00:00Z',
    };
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([
      candidate,
      {
        ...candidate,
        id: 'candidate-2',
        externalId: 'remote-2',
        matchedEntityId: undefined,
        evidence: { studio: { name: 'Studio B' } },
      },
    ] as never);

    renderRefresh({ entityId: 'scene-1', entityName: 'Pool Scene', entityKind: 'scene' });
    fireEvent.click(await screen.findByRole('button', { name: 'Find match — StashDB' }));
    const group = screen.getByRole('group', { name: 'StashDB' });
    expect(screen.getByText(/Studio B\/Pool Scene/)).toBeVisible();
    expect(screen.getByText(/Studio from folder: Studio B/)).toBeVisible();
    const results = await within(group).findByRole('listbox', { name: 'Search results' });
    expect(within(results).getAllByRole('option')).toHaveLength(2);
    expect(
      within(results)
        .getByRole('option', { name: /Studio A/ })
        .querySelector('img')
    ).toHaveAttribute(
      'src',
      '/api/v1/libraries/library-1/metadata/providers/stashdb/matches/candidate-1/image'
    );
    fireEvent.click(within(results).getByRole('option', { name: /Studio A/ }));
    expect(
      within(group).getByText(
        "This provider ID belongs to an existing scene. Matching will add this scene's files to it."
      )
    ).toBeVisible();
    expect(within(group).getByRole('link', { name: 'View linked item' })).toHaveAttribute(
      'href',
      '/scene/scene-2'
    );
    expect(within(group).getByRole('button', { name: 'Match Pool Scene — StashDB' })).toBeEnabled();
    fireEvent.click(within(results).getByRole('option', { name: /Studio B/ }));
    expect(within(group).getByRole('button', { name: 'Match Pool Scene — StashDB' })).toBeEnabled();
  });

  it('recognizes only TMDB person links when searching a performer', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      {
        id: 'movies',
        key: 'movies',
        name: 'TMDB',
        adapter: 'plugin',
        pluginId: 'app.velvetproject.metadata.tmdb',
        enabled: true,
        outboundEnabled: true,
      },
    ] as never);
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([]);
    renderRefresh({
      compactProviders: true,
      externalAliases: [
        { namespace: 'movies:person', externalId: '12345' },
        { namespace: 'movies', externalId: '22222' },
        { namespace: 'movies:company', externalId: '33333' },
      ],
    });
    const group = await screen.findByRole('group', { name: 'TMDB' });
    expect(await within(group).findByText('Matched')).toBeVisible();
    fireEvent.click(within(group).getByRole('button', { name: 'Change match — TMDB' }));
    expect(within(group).getByRole('searchbox', { name: 'Search text — TMDB' })).toHaveValue(
      'Claudia Dee'
    );
    expect(within(group).queryByText(/22222|33333/)).not.toBeInTheDocument();
  });

  it('adds a film version to a linked TMDB movie and refreshes its owner', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      {
        id: 'movies',
        name: 'TMDB',
        key: 'plugin-tmdb',
        pluginId: 'app.velvetproject.metadata.tmdb',
        enabled: true,
        outboundEnabled: true,
      },
    ] as never);
    vi.mocked(getSceneMetadataMatchEvidence).mockResolvedValue({
      titleHints: [],
      studioHints: [],
      folderPaths: [],
      fingerprints: [],
    });
    const movie = {
      id: 'm',
      providerId: 'movies',
      libraryId: 'library-1',
      entityId: 'hd',
      entityKind: 'scene',
      externalId: '123',
      displayName: 'Film',
      status: 'pending',
      available: true,
      matchedEntityId: 'uhd',
      evidence: {},
    };
    vi.mocked(listMetadataMatchCandidates).mockResolvedValue([movie] as never);
    vi.mocked(reviewMetadataMatchCandidate).mockResolvedValue({
      ...movie,
      status: 'matched',
    } as never);
    vi.mocked(runMetadataProvider).mockResolvedValue({ id: 'import' } as never);
    vi.mocked(getOperationalJob)
      .mockResolvedValueOnce({
        status: 'succeeded',
        result: { outcome: 'review_required' },
      } as never)
      .mockResolvedValue({
        status: 'succeeded',
        result: { outcome: 'matched' },
      } as never);
    renderRefresh({ entityId: 'hd', entityName: 'Film 1080p', entityKind: 'scene', isFilm: true });
    await screen.findByText('Review required');
    fireEvent.click(await screen.findByRole('button', { name: 'Find match — TMDB' }));
    const panel = within(screen.getByRole('group', { name: 'TMDB' }));
    const result = await panel.findByRole('option', { name: 'Film' });
    expect(result).toHaveTextContent('Matching will combine these film files');
    fireEvent.click(result);
    expect(panel.getByRole('link', { name: 'View linked item' })).toHaveAttribute(
      'href',
      '/scene/uhd'
    );
    fireEvent.click(panel.getByRole('button', { name: 'Match Film — TMDB' }));
    await waitFor(() =>
      expect(runMetadataProvider).toHaveBeenCalledWith(
        'library-1',
        'movies',
        'uhd',
        expect.any(String),
        expect.any(Object)
      )
    );
  });

  it('does not offer a refresh when no provider can make outbound requests', async () => {
    vi.mocked(listMetadataProviders).mockResolvedValue([
      provider('disabled', 'Disabled service', false),
    ]);

    renderRefresh();

    expect(await screen.findByText('No providers connected yet.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Refresh' })).not.toBeInTheDocument();
  });
});
