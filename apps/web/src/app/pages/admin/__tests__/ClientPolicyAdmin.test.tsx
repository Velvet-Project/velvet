import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import ClientPolicyAdmin from '../ClientPolicyAdmin';
import {
  listClientPolicyScopes,
  previewClientPolicy,
  updateClientPolicyScope,
} from '../../../../platform/admin/clientPolicyApi';

vi.mock('../../../../platform/admin/clientPolicyApi', () => ({
  listClientPolicyScopes: vi.fn(),
  previewClientPolicy: vi.fn(),
  updateClientPolicyScope: vi.fn(),
}));

const scope = {
  environment: 'production' as const,
  kind: 'installation' as const,
  id: 'default',
  policy: { castingAllowed: true },
  revision: 7,
  createdAt: '2026-12-01T00:00:00Z',
  updatedAt: '2026-12-01T00:00:00Z',
};

const renderAdmin = () =>
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ClientPolicyAdmin />
    </QueryClientProvider>
  );

describe('ClientPolicyAdmin transcode limits', () => {
  afterEach(() => vi.clearAllMocks());

  it('defaults both limits to Auto, saves the chosen ones and previews the effective values', async () => {
    vi.mocked(listClientPolicyScopes).mockResolvedValue([scope]);
    vi.mocked(previewClientPolicy).mockResolvedValue({
      version: 'v1',
      environment: 'production',
      revision: 7,
      expiresAt: '2026-12-01T00:05:00Z',
      cacheTtlSeconds: 300,
      appliedScopes: ['built_in:default', 'installation:default'],
      rules: { maxDownloadItems: 100, maxTranscodeHeight: 2160, maxVRTranscodeWidth: -1 },
    } as never);
    vi.mocked(updateClientPolicyScope).mockResolvedValue({ ...scope, revision: 8 });
    renderAdmin();

    const flat = await screen.findByLabelText('Maximum transcode resolution');
    const vr = screen.getByLabelText('Maximum VR transcode width');
    const save = screen.getByRole('button', { name: 'Save policy' });
    await waitFor(() => expect(save).toBeEnabled());
    expect(flat).toHaveValue('-1');
    expect(vr).toHaveValue('-1');

    fireEvent.change(flat, { target: { value: '1080' } });
    fireEvent.change(vr, { target: { value: '0' } });
    fireEvent.click(save);
    await waitFor(() =>
      expect(updateClientPolicyScope).toHaveBeenCalledWith(
        'installation',
        'default',
        { castingAllowed: true, maxTranscodeHeight: 1080, maxVRTranscodeWidth: 0 },
        7
      )
    );
    await waitFor(() =>
      expect(screen.getByText('Transcode resolution').nextElementSibling).toHaveTextContent('2160p')
    );
    expect(screen.getByText('VR transcode width').nextElementSibling).toHaveTextContent('Auto');
  });
});
