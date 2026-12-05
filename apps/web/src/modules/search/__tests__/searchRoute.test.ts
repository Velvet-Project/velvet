// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { validateSearchRouteSearch } from '../searchRoute';

describe('validateSearchRouteSearch', () => {
  it('keeps the known params as strings', () => {
    expect(
      validateSearchRouteSearch({ q: 'space opera', tab: 'performer', targetId: 't', library: 'l' })
    ).toEqual({ q: 'space opera', tab: 'performer', targetId: 't', library: 'l' });
  });

  it('drops empty, unknown and non-string params', () => {
    expect(validateSearchRouteSearch({ q: '', tab: { x: 1 }, page: '3', other: 'x' })).toEqual({});
    expect(validateSearchRouteSearch({ q: 42, tab: ['scene', 'tag'] })).toEqual({
      q: '42',
      tab: 'scene',
    });
  });
});
