import React from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { expect, it, vi } from 'vitest';

import CanonicalEntityPicker from '../components/CanonicalEntityPicker';

vi.mock('../../../platform/admin/catalogEntitiesApi', () => ({
  listCatalogEntityDirectorySummary: async () => ({ items: [{ id: 'found', name: 'Found' }] }),
}));

it('keeps the text and offers no result once nothing more can be selected', async () => {
  const onSelect = vi.fn();
  const client = new QueryClient();
  const picker = (disabled: boolean) => (
    <QueryClientProvider client={client}>
      <CanonicalEntityPicker
        label="Hide performer"
        libraryId="library-1"
        kind="performer"
        selectedIds={[]}
        onSelect={onSelect}
        disabled={disabled}
      />
    </QueryClientProvider>
  );
  const { rerender } = render(picker(false));
  await userEvent.type(screen.getByLabelText('Hide performer'), 'fo');
  expect(await screen.findByRole('button', { name: 'Found' })).toBeVisible();

  rerender(picker(true));
  expect(screen.queryByRole('button', { name: 'Found' })).toBeNull();
  expect(screen.getByLabelText('Hide performer')).toHaveValue('fo');
});
