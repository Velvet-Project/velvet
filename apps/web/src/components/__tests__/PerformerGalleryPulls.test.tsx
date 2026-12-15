import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, expect, it, vi } from 'vitest';
import PerformerGalleryPulls from '../PerformerGalleryPulls';
import { listMetadataProviders, runMetadataProvider } from '../../platform/admin/metadataApi';
import { waitForMetadataJob } from '../../platform/admin/waitForMetadataJob';
import { queryKeys } from '../../platform/query/keys';

vi.mock('../../platform/admin/metadataApi', async (original) => ({
  ...(await original<object>()),
  listMetadataProviders: vi.fn(),
  runMetadataProvider: vi.fn(),
}));
vi.mock('../../platform/admin/waitForMetadataJob', () => ({ waitForMetadataJob: vi.fn() }));

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(listMetadataProviders).mockResolvedValue([
    {
      id: 'babe',
      adapter: 'plugin',
      pluginId: 'app.velvetproject.metadata.babepedia',
      key: 'babepedia',
      name: 'Babepedia',
      enabled: true,
      outboundEnabled: true,
      allowedFields: ['performer_image_set'],
    },
    {
      id: 'boob',
      adapter: 'plugin',
      pluginId: 'app.velvetproject.metadata.boobpedia',
      key: 'boobpedia',
      name: 'Boobpedia',
      enabled: true,
      outboundEnabled: true,
      allowedFields: ['performer_image_set'],
    },
    {
      id: 'stash',
      adapter: 'stash_box',
      key: 'stashdb',
      name: 'StashDB',
      enabled: true,
      outboundEnabled: true,
      allowedFields: ['performer_image_set'],
    },
    {
      id: 'markers',
      key: 'timestamp',
      name: 'Markers',
      enabled: true,
      outboundEnabled: true,
      allowedFields: ['markers'],
    },
  ] as never);
  vi.mocked(runMetadataProvider).mockImplementation(
    async (_library, providerId) => ({ id: providerId }) as never
  );
  vi.mocked(waitForMetadataJob).mockImplementation(
    async (_library, id) =>
      ({
        status: 'succeeded',
        result: { outcome: 'matched', importedImageCount: 3, galleryImportFailed: id === 'boob' },
      }) as never
  );
});

const setup = () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const key = queryKeys.entityGalleries('library-1', 'performer-1');
  client.setQueryData(key, { items: [] });
  render(
    <QueryClientProvider client={client}>
      <PerformerGalleryPulls
        libraryId="library-1"
        performerId="performer-1"
        externalAliases={[
          { namespace: 'babepedia', externalId: 'Matched_Babe' },
          { namespace: 'boobpedia', externalId: 'Matched_Boob' },
        ]}
      />
    </QueryClientProvider>
  );
  return { client, key };
};

it('pulls one matched provider without changing automatic policy and refreshes the gallery cache', async () => {
  const { client, key } = setup();
  fireEvent.click(
    await screen.findByRole('button', { name: 'Force pull galleries from Babepedia' })
  );
  await waitFor(() =>
    expect(runMetadataProvider).toHaveBeenCalledWith(
      'library-1',
      'babe',
      'performer-1',
      expect.any(String),
      { pullGalleries: true }
    )
  );
  expect(runMetadataProvider).toHaveBeenCalledTimes(1);
  await screen.findByText('Gallery pull complete.');
  expect(client.getQueryState(key)?.isInvalidated).toBe(true);
  expect(screen.getByRole('button', { name: 'Force pull galleries from StashDB' })).toBeDisabled();
  expect(screen.queryByText('Markers')).not.toBeInTheDocument();
});

it('pulls all matched sources independently and reports partial results per provider', async () => {
  setup();
  await screen.findByRole('button', { name: 'Force pull galleries from Babepedia' });
  fireEvent.click(await screen.findByRole('button', { name: 'Force pull all galleries' }));
  await screen.findByText('Some images could not be pulled. Check Activity and try again.');
  expect(runMetadataProvider).toHaveBeenCalledTimes(2);
  expect(
    within(screen.getByRole('region', { name: 'Babepedia galleries' })).getByRole('status')
  ).toHaveTextContent('Gallery pull complete.');
  expect(
    within(screen.getByRole('region', { name: 'Boobpedia galleries' })).getByRole('alert')
  ).toBeVisible();
});

it.each([
  [{ outcome: 'matched', claimCount: 0, importedImageCount: 0 }, 'No images yet'],
  [{ outcome: 'no_match' }, 'No match found'],
  [{ outcome: 'review_required' }, 'Review required'],
])('distinguishes empty portraits from a missing match (%s)', async (result, message) => {
  vi.mocked(waitForMetadataJob).mockResolvedValueOnce({ status: 'succeeded', result } as never);
  setup();
  fireEvent.click(
    await screen.findByRole('button', { name: 'Force pull galleries from Babepedia' })
  );
  await screen.findByText(message);
  expect(screen.queryByText('Gallery pull complete.')).not.toBeInTheDocument();
});
