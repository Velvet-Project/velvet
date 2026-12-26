// A page over plain HTTP from another device: no crypto.randomUUID, crypto.subtle or clipboard.
import { createHash } from 'node:crypto';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { sha256Hex, subjectDigest } from '../../modules/user-data/accountBuckets';
import { createNormalizedPlaybackEvent } from '../../modules/playback/playbackLifecycle';
import { newClipId } from '../../platform/velvet/clipsSdk';
import { newSavedSearchId } from '../../platform/velvet/savedSearchesSdk';
import { copyText } from '../copyText';
import { createPlaybackTrustRuntime } from '../playbackTrust';
import { randomUUID } from '../randomUUID';

const secureCrypto = globalThis.crypto;

beforeEach(() => {
  vi.stubGlobal('crypto', {
    getRandomValues: secureCrypto.getRandomValues.bind(secureCrypto),
  });
  vi.stubGlobal('navigator', { userAgent: navigator.userAgent });
});
afterEach(() => vi.unstubAllGlobals());

describe('on a plain HTTP page', () => {
  it('makes distinct version 4 UUIDs from the secure random source', () => {
    const ids = Array.from({ length: 1000 }, randomUUID);
    for (const id of ids)
      expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
    expect(new Set(ids).size).toBe(ids.length);
  });

  it('never falls back to a weaker source', () => {
    vi.stubGlobal('crypto', undefined);
    expect(() => randomUUID()).toThrow();
  });

  it('names an account by the same digest as crypto.subtle', async () => {
    // Block edges of SHA-256, an account subject as Web builds it, and text beyond ASCII.
    const subjects = ['', 'abc', 'oidc\0https://issuer.example\0alice', 'Zoë 視聴者 🎬'].concat(
      [55, 56, 63, 64, 65, 119, 120, 1000].map((length) => 'a'.repeat(length))
    );
    const plain = await Promise.all(subjects.map(sha256Hex));
    vi.stubGlobal('crypto', secureCrypto);
    expect(await Promise.all(subjects.map(sha256Hex))).toEqual(plain);
    expect(plain).toEqual(subjects.map((s) => createHash('sha256').update(s).digest('hex')));
    // FIPS 180-2, appendix B.1.
    expect(plain[1]).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  });

  it('starts a player, records playback and names new clips, searches and account storage', async () => {
    const reporters = { loadPlaybackActivity: vi.fn() } as never;
    expect(() => createPlaybackTrustRuntime({ reporters })).not.toThrow();
    expect(createNormalizedPlaybackEvent('playing', 'scene-1', 1, 60).eventId).toHaveLength(36);
    expect(newClipId()).not.toBe(newSavedSearchId());
    // Storage keeps the name it has over HTTPS: the first 16 bytes of the digest.
    expect(await subjectDigest('abc')).toBe('ba7816bf8f01cfea414140de5dae2223');
  });

  it('copies without the clipboard API, and says when the browser refuses', async () => {
    const setData = vi.fn();
    // The copy command asks the page for the text through a copy event.
    const execCommand = vi.fn(() =>
      document.dispatchEvent(Object.assign(new Event('copy'), { clipboardData: { setData } }))
    );
    Object.defineProperty(document, 'execCommand', { value: execCommand, configurable: true });
    await copyText('scene-id');
    expect(setData).toHaveBeenCalledExactlyOnceWith('text/plain', 'scene-id');

    execCommand.mockReturnValue(false);
    await expect(copyText('scene-id')).rejects.toThrow();
    // A later copy by the person is theirs again.
    document.dispatchEvent(Object.assign(new Event('copy'), { clipboardData: { setData } }));
    expect(setData).toHaveBeenCalledTimes(1);
  });
});
