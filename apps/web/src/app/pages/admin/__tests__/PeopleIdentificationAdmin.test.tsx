import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import PeopleIdentificationAdmin from '../PeopleIdentificationAdmin';

const api = vi.hoisted(() => ({
  getPeopleInstallation: vi.fn(),
  getPeopleIdentificationStatus: vi.fn(),
  listCatalogLibraries: vi.fn(),
  listPeopleClusters: vi.fn(),
  listPeopleClusterMembers: vi.fn(),
  listPeopleEvidence: vi.fn(),
  listPeopleReviews: vi.fn(),
  listRelationshipProposals: vi.fn(),
  listProviderPortraitCandidates: vi.fn(),
  listPeopleOperationalJobs: vi.fn(),
  cancelPeopleOperationalJob: vi.fn(),
  setPeopleIdentificationEnabled: vi.fn(),
  activatePeopleIdentification: vi.fn(),
  updatePeopleIdentificationPolicy: vi.fn(),
  mutatePeopleClusters: vi.fn(),
  reviewRelationshipProposal: vi.fn(),
  invokePeopleTask: vi.fn(),
  restoreProtectedPeopleExport: vi.fn(),
  uninstallPeopleIdentification: vi.fn(),
  protectedPeopleExportURL:
    '/api/v1/extensions/app.velvetproject.people-identification/export?includeSensitiveData=true',
}));

vi.mock('../../../../platform/velvet/canonicalScenesSdk', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../../platform/velvet/canonicalScenesSdk')>()),
  listVelvetLibraries: api.listCatalogLibraries,
}));
vi.mock('../../../../platform/admin/peopleIdentificationApi', () => api);
vi.mock('../../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: { id: 'admin', roles: ['admin'] }, isAuthenticated: true }),
}));
vi.mock('@tanstack/react-router', () => ({
  Link: ({
    children,
    to,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & { to: string }) => (
    <a href={to} {...props}>
      {children}
    </a>
  ),
}));
vi.mock('@lingui/react', () => ({
  useLingui: () => ({ i18n: { locale: 'en' } }),
}));

const renderPage = () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <PeopleIdentificationAdmin />
    </QueryClientProvider>
  );
};

beforeEach(() => {
  vi.clearAllMocks();
  api.getPeopleInstallation.mockResolvedValue({
    id: 'app.velvetproject.people-identification',
    name: 'People Identification',
    version: '0.1.0-experimental.1',
    state: 'enabled',
    digest: 'a'.repeat(64),
    sensitiveData: true,
    permissions: ['catalog:read', 'tasks:run'],
  });
  api.getPeopleIdentificationStatus.mockResolvedValue({
    enabled: true,
    sensitiveData: true,
    autoTag: false,
    profileCount: 2,
    analysisCount: 5,
    clusterCount: 1,
    modelCount: 1,
    storageBytes: 1048576,
    storageExact: true,
    brokers: ['face-inference:run'],
    compatibility: { supported: true, recommended: true, backend: 'postgres' },
    policy: {
      autoTag: false,
      matchThreshold: 0.88,
      separationThreshold: 0.12,
      expansionThreshold: 0.91,
      unknownClusterThreshold: 0.8,
      modelCalibrations: {},
    },
    models: [],
  });
  api.listCatalogLibraries.mockResolvedValue([{ id: 'library-1', name: 'Main library' }]);
  api.listPeopleClusters.mockResolvedValue({
    items: [
      {
        id: 'cluster-1',
        model: { name: 'sface', version: '1', dimension: 128, recipe: 'v1' },
        members: [
          { imageId: 'image-1', detectionId: 'face-1', evidenceDigest: 'b'.repeat(64) },
          { imageId: 'image-2', detectionId: 'face-2', evidenceDigest: 'c'.repeat(64) },
        ],
        name: '',
        status: 'unreviewed',
        memberCount: 2,
      },
    ],
    decisions: [],
    nextCursor: '',
  });
  api.listPeopleEvidence.mockResolvedValue({
    items: [
      {
        id: 'evidence-1',
        imageId: 'image-portrait',
        performerId: 'performer-1',
        reason: 'provider_portrait',
        status: 'review_required',
        evidenceDigest: 'd'.repeat(64),
      },
    ],
    nextCursor: '',
  });
  api.listPeopleReviews.mockResolvedValue({ items: [], nextCursor: '' });
  api.listRelationshipProposals.mockResolvedValue({
    items: [
      {
        id: 'proposal-1',
        extensionId: 'app.velvetproject.people-identification',
        libraryId: 'library-1',
        targetKind: 'image',
        targetId: 'image-1',
        entityId: 'performer-1',
        detectionId: 'face-1',
        evidenceDigest: 'e'.repeat(64),
        confidence: 0.94,
        separation: 0.18,
        status: 'review_required',
      },
    ],
    nextCursor: '',
  });
  api.listProviderPortraitCandidates.mockResolvedValue({
    items: [
      {
        libraryId: 'library-1',
        imageId: 'image-portrait',
        performerId: 'performer-1',
        providerId: 'provider-1',
        providerName: 'Portrait provider',
        evidenceDigest: 'd'.repeat(64),
        imageUrl: '/api/v1/libraries/library-1/images/image-portrait/original',
      },
    ],
    nextCursor: '',
  });
  api.listPeopleOperationalJobs.mockResolvedValue([]);
});

describe('PeopleIdentificationAdmin', () => {
  it('makes biometric consent and operational state explicit without exposing vectors', async () => {
    renderPage();
    expect(await screen.findByRole('heading', { name: 'People Identification' })).toBeVisible();
    expect(screen.getByText(/biometric-derived data/i)).toBeVisible();
    expect(await screen.findByText('PostgreSQL + pgvector')).toBeVisible();
    expect(screen.queryByText(/\[0\.\d+,/i)).not.toBeInTheDocument();
  });

  it('asks for a library only when there are two', async () => {
    const { unmount } = renderPage();
    await screen.findByRole('button', { name: /confirm proposal/i });
    expect(screen.queryByRole('combobox', { name: 'Library' })).toBeNull();
    unmount();
    api.listCatalogLibraries.mockResolvedValue([
      { id: 'library-1', name: 'Main library' },
      { id: 'library-2', name: 'Archive' },
    ]);
    renderPage();
    expect(await screen.findByRole('combobox', { name: 'Library' })).toHaveValue('library-1');
  });

  it('updates policy and supports reviewed relationship decisions', async () => {
    renderPage();
    const toggle = await screen.findByRole('switch', { name: /automatic tagging/i });
    fireEvent.click(toggle);
    fireEvent.click(screen.getByRole('button', { name: /save policy/i }));
    await waitFor(() => expect(api.updatePeopleIdentificationPolicy).toHaveBeenCalled());

    fireEvent.click(await screen.findByRole('button', { name: /confirm proposal/i }));
    await waitFor(() =>
      expect(api.reviewRelationshipProposal).toHaveBeenCalledWith(
        expect.objectContaining({ id: 'proposal-1' }),
        'confirmed'
      )
    );
  });

  it('uses approved portrait evidence to seed an identity through a bounded task', async () => {
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: /use portrait evidence/i }));
    fireEvent.click(screen.getByRole('button', { name: /seed identity/i }));
    await waitFor(() =>
      expect(api.invokePeopleTask).toHaveBeenCalledWith('seed-identity', {
        libraryId: 'library-1',
        performerId: 'performer-1',
        imageId: 'image-portrait',
        providerEvidenceDigest: 'd'.repeat(64),
      })
    );
  });

  it('resolves an unknown cluster through the review-only background task', async () => {
    renderPage();
    const performer = await screen.findByRole('textbox', { name: /performer id for cluster/i });
    fireEvent.change(performer, { target: { value: 'performer-2' } });
    fireEvent.click(screen.getByRole('button', { name: /propose performer for all faces/i }));
    await waitFor(() =>
      expect(api.invokePeopleTask).toHaveBeenCalledWith('resolve-cluster', {
        libraryId: 'library-1',
        clusterId: 'cluster-1',
        performerId: 'performer-2',
        limit: 100,
      })
    );
  });
});
