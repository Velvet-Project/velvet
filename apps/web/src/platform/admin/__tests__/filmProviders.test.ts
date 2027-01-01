import { expect, it } from 'vitest';
import type { MetadataProvider } from '../metadataApi';
import { metadataProvidersForEntity } from '../metadataQueries';

it.each([
  { key: 'tmdb' },
  { key: 'movies', pluginId: 'app.velvetproject.metadata.tmdb' },
  { key: 'custom', adapter: 'tmdb' },
])('restricts TMDB scene lookups to classified films for %o', (identity) => {
  const tmdb = { ...identity, enabled: true, outboundEnabled: true } as MetadataProvider;
  expect(metadataProvidersForEntity([tmdb], 'scene', true)).toEqual([tmdb]);
  expect(metadataProvidersForEntity([tmdb], 'scene', false)).toEqual([]);
  expect(metadataProvidersForEntity([tmdb], 'scene')).toEqual([]);
  expect(metadataProvidersForEntity([tmdb], 'studio')).toEqual([]);
  expect(metadataProvidersForEntity([tmdb], 'performer')).toEqual(tmdb.pluginId ? [tmdb] : []);
  expect(metadataProvidersForEntity([{ ...tmdb, outboundEnabled: false }], 'performer')).toEqual(
    []
  );
  expect(metadataProvidersForEntity([{ ...tmdb, enabled: false }], 'performer')).toEqual([]);
  expect(metadataProvidersForEntity([{ ...tmdb, outboundEnabled: false }], 'scene', true)).toEqual(
    []
  );
});
