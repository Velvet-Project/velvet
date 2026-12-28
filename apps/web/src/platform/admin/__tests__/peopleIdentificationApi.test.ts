// Keep the upload in the same realm as the Node Request used by the SDK test.
import { File } from 'node:buffer';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  getPeopleIdentificationStatus,
  listRelationshipProposals,
  listPeopleClusters,
  listPerformerPortraitCandidates,
  listProviderPortraitCandidates,
  listPeopleOperationalJobs,
  restoreProtectedPeopleExport,
  updatePeopleIdentificationPolicy,
} from '../peopleIdentificationApi';
import { VelvetSdkError } from '../../velvet/sdkTransport';

const response = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });

const requestAt = (fetchMock: { mock: { calls: unknown[][] } }, index: number): Request =>
  fetchMock.mock.calls[index][0] as Request;

it('reads Core portrait candidates and maps extension jobs to people jobs', async () => {
  const fetchMock = vi
    .fn()
    .mockResolvedValueOnce(
      response({
        items: [
          {
            libraryId: 'library-1',
            imageId: 'image-1',
            performerId: 'performer-1',
            providerId: 'provider-1',
            providerName: 'Provider',
            evidenceDigest: 'a'.repeat(64),
            imageUrl: '/api/v1/libraries/library-1/images/image-1/original',
          },
        ],
        nextCursor: '',
      })
    )
    .mockResolvedValueOnce(
      response({
        items: [
          {
            id: 'job-1',
            libraryId: 'library-1',
            extensionId: 'app.velvetproject.people-identification',
            status: 'running',
            progress: { current: 2, total: 10, unit: 'images' },
            attempt: 1,
            maxAttempts: 3,
            error: { code: '', message: '' },
          },
        ],
        nextCursor: null,
      })
    );
  vi.stubGlobal('fetch', fetchMock);
  expect((await listProviderPortraitCandidates('library-1')).items[0].providerName).toBe(
    'Provider'
  );
  expect((await listPeopleOperationalJobs('library-1'))[0].progress.current).toBe(2);
});

afterEach(() => vi.unstubAllGlobals());

describe('people identification API boundary', () => {
  it('loads every imported portrait for one performer across cursor pages', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        response({
          items: [
            {
              libraryId: 'library-1',
              imageId: 'image-1',
              performerId: 'performer-1',
              providerId: 'stashdb',
              providerName: 'StashDB',
              evidenceDigest: 'a'.repeat(64),
              imageUrl: '/api/v1/libraries/library-1/images/image-1/original',
            },
          ],
          nextCursor: 'image-1',
        })
      )
      .mockResolvedValueOnce(
        response({
          items: [
            {
              libraryId: 'library-1',
              imageId: 'image-2',
              performerId: 'performer-1',
              providerId: 'babepedia',
              providerName: 'Babepedia',
              evidenceDigest: 'b'.repeat(64),
              imageUrl: '/api/v1/libraries/library-1/images/image-2/original',
            },
          ],
          nextCursor: '',
        })
      );
    vi.stubGlobal('fetch', fetchMock);

    const portraits = await listPerformerPortraitCandidates('library-1', 'performer-1');

    expect(portraits.map((portrait) => portrait.providerName)).toEqual(['StashDB', 'Babepedia']);
    expect(requestAt(fetchMock, 0).url).toContain('performerId=performer-1');
    expect(requestAt(fetchMock, 1).url).toContain('cursor=image-1');
  });

  it('parses the bounded admin status and editable policy', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        response({
          payload: {
            enabled: true,
            sensitiveData: true,
            autoTag: false,
            profileCount: 2,
            analysisCount: 5,
            clusterCount: 1,
            modelCount: 1,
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
          },
        })
      )
    );
    const status = await getPeopleIdentificationStatus();
    expect(status.policy.matchThreshold).toBe(0.88);
    expect(status.compatibility.backend).toBe('postgres');
  });

  it('stops paging portrait candidates when the server repeats a cursor', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => response({ items: [], nextCursor: 'same' }))
    );
    await expect(listPerformerPortraitCandidates('library-1', 'performer-1')).rejects.toThrow(
      'repeated a portrait candidate cursor'
    );
  });

  it('rejects malformed plugin-owned cluster records', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => response({ payload: { items: [null], decisions: [], nextCursor: '' } }))
    );
    await expect(listPeopleClusters()).rejects.toThrow('invalid');
  });

  it('sends the complete policy through the declared resource contract', async () => {
    const fetchMock = vi.fn(async () => response({ payload: { updated: true } }));
    vi.stubGlobal('fetch', fetchMock);
    await updatePeopleIdentificationPolicy({
      autoTag: true,
      matchThreshold: 0.9,
      separationThreshold: 0.1,
      expansionThreshold: 0.92,
      unknownClusterThreshold: 0.8,
      modelCalibrations: {},
    });
    const sent = requestAt(fetchMock, 0);
    expect(sent.method).toBe('PUT');
    expect(new URL(sent.url).pathname).toBe(
      '/api/v1/extensions/app.velvetproject.people-identification/resources/admin'
    );
    expect(sent.headers.get('Velvet-Device-Class')).toBe('web');
    expect(await sent.json()).toEqual({
      payload: {
        operation: 'update-policy',
        policy: {
          autoTag: true,
          matchThreshold: 0.9,
          separationThreshold: 0.1,
          expansionThreshold: 0.92,
          unknownClusterThreshold: 0.8,
          modelCalibrations: {},
        },
      },
    });
  });

  it('accepts bootstrap model state and both pending proposal statuses', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        response({
          payload: {
            enabled: true,
            sensitiveData: true,
            autoTag: true,
            profileCount: 1,
            analysisCount: 1,
            clusterCount: 0,
            modelCount: 1,
            brokers: ['face-inference:run'],
            compatibility: { supported: true, recommended: true, backend: 'postgres' },
            policy: {
              autoTag: true,
              matchThreshold: 0.88,
              separationThreshold: 0.12,
              expansionThreshold: 0.91,
              unknownClusterThreshold: 0.8,
              modelCalibrations: {},
            },
            models: [
              {
                identity: { name: 'sface', version: 'v1', dimension: 128, recipe: 'r1' },
                status: 'active',
                buildId: '',
                expectedReferenceCount: 0,
                stagedReferenceCount: 0,
              },
            ],
          },
        })
      )
      .mockResolvedValueOnce(
        response({
          items: [
            {
              id: 'proposal-1',
              extensionId: 'app.velvetproject.people-identification',
              libraryId: 'library-1',
              targetKind: 'image',
              targetId: 'image-1',
              entityId: 'performer-1',
              detectionId: 'face-1',
              evidenceDigest: 'a'.repeat(64),
              confidence: 0.8,
              separation: 1.5,
              status: 'auto_apply_requested',
            },
          ],
          nextCursor: '',
        })
      );
    vi.stubGlobal('fetch', fetchMock);
    expect((await getPeopleIdentificationStatus()).models[0].buildId).toBe('');
    expect((await listRelationshipProposals('library-1')).items[0].status).toBe(
      'auto_apply_requested'
    );
    expect(requestAt(fetchMock, 1).url).toContain('status=review_required');
  });

  it('surfaces the server error envelope as a typed SDK error', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        response(
          { error: { code: 'extension_not_found', message: 'Extension is not installed.' } },
          404
        )
      )
    );
    const failure = await getPeopleIdentificationStatus().catch((error: unknown) => error);
    expect(failure).toBeInstanceOf(VelvetSdkError);
    expect(failure).toMatchObject({
      message: 'Extension is not installed.',
      code: 'extension_not_found',
      status: 404,
    });
  });

  it('restores the protected export as a zip through the declared contract', async () => {
    const fetchMock = vi.fn(async () => new Response(null, { status: 204 }));
    vi.stubGlobal('fetch', fetchMock);
    await restoreProtectedPeopleExport(
      new File(['zip'], 'people.zip', { type: 'application/zip' })
    );
    const sent = requestAt(fetchMock, 0);
    expect(sent.method).toBe('POST');
    expect(sent.url).toContain(
      '/api/v1/extensions/app.velvetproject.people-identification/restore?includeSensitiveData=true'
    );
    expect(sent.headers.get('Content-Type')).toBe('application/zip');
    expect(await sent.text()).toBe('zip');
  });
});
