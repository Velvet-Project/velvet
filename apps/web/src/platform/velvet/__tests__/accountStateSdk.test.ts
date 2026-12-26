import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  listAccountContinue,
  listAccountFavorites,
  putSceneResume,
  putSceneFavorite,
  deleteSceneFavorite,
} from '../accountStateSdk';
import { queryClient } from '../../query/client';

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } });
describe('home rails SDK unavailable-data fallback', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    queryClient.clear();
  });
  it('uses system info to skip unavailable reads and resume writes', async () => {
    const fetchMock = vi.fn(async (request: Request) => {
      expect(new URL(request.url).pathname).toBe('/api/v1/system/info');
      return json({ userData: { available: false } });
    });
    vi.stubGlobal('fetch', fetchMock);
    await expect(listAccountContinue()).rejects.toMatchObject({
      status: 503,
      code: 'user_data_unavailable',
    });
    await expect(listAccountFavorites()).rejects.toMatchObject({
      status: 503,
      code: 'user_data_unavailable',
    });
    await expect(
      putSceneResume('library-1', 'scene-1', { positionMs: 1000, durationMs: 60000 })
    ).resolves.toBe('unavailable');
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
  it.each([200, 503])(
    'does not read or write account data when capability is unknown (HTTP %s)',
    async (status) => {
      const fetchMock = vi.fn(async (request: Request) => {
        expect(new URL(request.url).pathname).toBe('/api/v1/system/info');
        return json(
          status === 200 ? { name: 'Older server' } : { error: { code: 'unavailable' } },
          status
        );
      });
      vi.stubGlobal('fetch', fetchMock);
      await expect(listAccountFavorites()).rejects.toMatchObject({ code: 'user_data_unavailable' });
      await expect(putSceneFavorite('library-1', 'scene-1')).rejects.toMatchObject({
        code: 'user_data_unavailable',
      });
      await expect(deleteSceneFavorite('library-1', 'scene-1')).rejects.toMatchObject({
        code: 'user_data_unavailable',
      });
      await expect(
        putSceneResume('library-1', 'scene-1', { positionMs: 1000, durationMs: 60000 })
      ).resolves.toBe('unavailable');
      expect(fetchMock).toHaveBeenCalledTimes(1);
    }
  );
  it('silently stops resume writes after the specific unavailable-data response', async () => {
    const fetchMock = vi.fn(async (request: Request) =>
      new URL(request.url).pathname === '/api/v1/system/info'
        ? json({ userData: { available: true } })
        : json({ error: { code: 'user_data_unavailable', message: 'Unavailable' } }, 503)
    );
    vi.stubGlobal('fetch', fetchMock);
    await expect(
      putSceneResume('library-1', 'scene-1', { positionMs: 1000, durationMs: 60000 })
    ).resolves.toBe('unavailable');
    await putSceneResume('library-1', 'scene-1', { positionMs: 2000, durationMs: 60000 });
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });
  it('keeps other 503 responses as errors when server storage is available', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) =>
        new URL(request.url).pathname === '/api/v1/system/info'
          ? json({ userData: { available: true } })
          : json({ error: { code: 'service_unavailable', message: 'Unavailable' } }, 503)
      )
    );
    await expect(
      putSceneResume('library-1', 'scene-1', { positionMs: 1000, durationMs: 60000 })
    ).rejects.toMatchObject({ code: 'service_unavailable', status: 503 });
  });
});

describe('a save made while the page is leaving', () => {
  // Chromium ends a leaving page before an import() resolves, even of a loaded module, so the
  // save was never sent. Only a real browser shows it; this keeps the import from coming back.
  it('waits for no import', () => {
    const source = readFileSync(
      resolve(process.cwd(), 'src/platform/velvet/accountStateSdk.ts'),
      'utf8'
    );
    expect(source).not.toMatch(/\bimport\(/);
  });
});
