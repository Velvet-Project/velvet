import React from 'react';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';
import { SFWSenders, SFWContacts } from '../MailDirectory';

const mockListEntityViews = vi.hoisted(() => vi.fn());

vi.mock('../../../context/SettingsProvider', () => ({
  useSettings: () => ({ vrFilter: 'all' }),
}));

vi.mock('../../../../platform/velvet/catalogViewModels', () => ({
  listEntityViews: (...args: unknown[]) => mockListEntityViews(...args),
}));

vi.mock('../../../../components/sfw/SFWContext', () => ({
  useSFWSearch: () => ({ searchQuery: '' }),
}));

vi.mock('../../../../utils/media', () => ({
  getProxyPath: (value?: string) => value ?? '',
}));

function renderWithQuery(ui: React.ReactElement) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  return render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>);
}

describe('SFW hardening null safety', () => {
  it('renders senders when a studio name is missing', async () => {
    mockListEntityViews.mockResolvedValue({
      nextCursor: null,
      entities: [{ id: 'studio-1', name: '', description: '', scene_count: 2 }],
    });

    renderWithQuery(<SFWSenders />);

    expect(await screen.findByText('noreply@unknown.com')).toBeTruthy();
    expect(screen.getByText('Unknown sender')).toBeTruthy();
  });

  it('renders contacts when a performer name is missing', async () => {
    mockListEntityViews.mockResolvedValue({
      nextCursor: null,
      entities: [{ id: 'performer-1', name: '', description: '', scene_count: 1 }],
    });

    renderWithQuery(<SFWContacts />);

    expect(await screen.findByText('Unknown contact')).toBeTruthy();
    expect(screen.getByText('unknown@contacts.com')).toBeTruthy();
  });
});
