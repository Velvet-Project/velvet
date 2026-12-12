import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import ProviderIdDetails from '../ProviderIdDetails';
import type { SavedProviderAlias } from '../../utils/providerAliases';

// Each provider ID shows the image already imported from that record: a fixed-size
// thumbnail through PolicyImage, the initial letter when there is none or images are blocked, and
// a larger view on click.

const aliases: SavedProviderAlias[] = [
  {
    namespace: 'stashdb',
    externalId: 'e81efc71-aaaa-bbbb-cccc-000000000001',
    status: 'current',
    name: 'Tinna',
    url: 'https://stashdb.org/performers/e81efc71-aaaa-bbbb-cccc-000000000001',
    imageUrl: '/api/v1/libraries/library-1/images/image-1/original',
  },
  {
    namespace: 'stashdb',
    externalId: '7144f645-aaaa-bbbb-cccc-000000000002',
    status: 'merged',
    name: 'Tinna',
    mergedIntoExternalId: 'e81efc71-aaaa-bbbb-cccc-000000000001',
    imageUrl: '/api/v1/libraries/library-1/images/image-2/original',
  },
  {
    namespace: 'stashdb',
    externalId: '376b6dd8-aaaa-bbbb-cccc-000000000003',
    status: 'unknown',
    mergedIntoExternalId: 'e81efc71-aaaa-bbbb-cccc-000000000001',
  },
];

const renderDetails = (imagesAllowed: boolean, compact = true) =>
  render(
    <ProviderIdDetails
      providerName="StashDB"
      aliases={aliases}
      compact={compact}
      imagesAllowed={imagesAllowed}
      onReviewMatch={vi.fn()}
    />
  );

// The redirected IDs are retired: one quiet line that opens to list them.
const openRetired = () =>
  fireEvent.click(screen.getByText('Also: 2 retired StashDB IDs, merged on StashDB'));

describe('provider ID thumbnails', () => {
  it('shows a fixed-size thumbnail per ID with an image, named "<name> on <provider>"', () => {
    renderDetails(true);
    openRetired();
    const images = screen.getAllByRole('img', { name: 'Tinna on StashDB' });
    expect(images).toHaveLength(2);
    expect(images.map((image) => image.getAttribute('src'))).toEqual([
      '/api/v1/libraries/library-1/images/image-1/original',
      '/api/v1/libraries/library-1/images/image-2/original',
    ]);
    // Reserved size before it loads: no layout shift. 48 px beside the current record, 32 px on
    // a compact redirected-ID line.
    expect(images.map((image) => image.getAttribute('width'))).toEqual(['48', '32']);
    expect(images.map((image) => image.getAttribute('height'))).toEqual(['48', '32']);
    for (const image of images) expect(image).toHaveAttribute('loading', 'lazy');
  });

  it('shows the initial letter for an ID without an image', () => {
    renderDetails(true);
    openRetired();
    const unnamed = screen.getByTestId(
      'provider-id-thumbnail-376b6dd8-aaaa-bbbb-cccc-000000000003'
    );
    expect(within(unnamed).queryByRole('img')).toBeNull();
    expect(unnamed).toHaveTextContent('3');
  });

  it('loads nothing when the client policy blocks images, and offers no larger view', () => {
    const { container } = renderDetails(false);
    expect(container.querySelector('img[src]')).toBeNull();
    expect(screen.queryByRole('button', { name: /^View larger image/ })).toBeNull();
    expect(
      screen.getByTestId('provider-id-thumbnail-e81efc71-aaaa-bbbb-cccc-000000000001')
    ).toHaveTextContent('T');
  });

  it('opens the image larger on click, in the expanded layout too', () => {
    renderDetails(true, false);
    fireEvent.click(
      screen.getAllByRole('button', { name: 'View larger image: Tinna on StashDB' })[0]
    );
    const dialog = screen.getByRole('dialog', { name: 'Tinna on StashDB' });
    expect(within(dialog).getByRole('img', { name: 'Tinna on StashDB' })).toHaveAttribute(
      'src',
      '/api/v1/libraries/library-1/images/image-1/original'
    );
  });
});

it('uses the saved Babepedia page name when the provider omitted the display name', () => {
  render(
    <ProviderIdDetails
      providerName="Babepedia"
      compact
      aliases={[{ namespace: 'babepedia', externalId: 'Sample_Person', status: 'current' }]}
      imagesAllowed={false}
      onReviewMatch={vi.fn()}
    />
  );
  expect(screen.getByText('Sample Person')).toBeInTheDocument();
});
